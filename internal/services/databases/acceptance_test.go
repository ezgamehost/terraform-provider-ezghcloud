package databases_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

var factories = map[string]func() (tfprotov6.ProviderServer, error){"ezghcloud": providerserver.NewProtocol6WithError(provider.New("test")())}

// fixture is databases-api over memory: every operation succeeds at once.
type fixture struct {
	mu        sync.Mutex
	objects   map[string]map[string]any
	deletes   []string // the finalBackup query of each database delete
	patches   int
	calls     []string // logical database and user calls: METHOD path-after-the-database
	failPatch bool     // the next user PATCH answers 500
	*httptest.Server
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{objects: map[string]map[string]any{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve(t)))
	t.Cleanup(f.Close)
	return f
}
func merge(dst map[string]any, key string, src any) {
	if m, ok := src.(map[string]any); ok {
		if into, ok := dst[key].(map[string]any); ok {
			for k, v := range m {
				into[k] = v
			}
			return
		}
	}
	dst[key] = src
}
func (f *fixture) serve(t *testing.T) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		accepted := func(op, name string) {
			w.Header().Set("Location", "/v1/organizations/org_test/operations/"+op)
			w.WriteHeader(202)
			send(map[string]any{"id": op, "status": "pending", "target": map[string]any{"id": "0193", "resourceName": "ezgh:databases:us-west-1:org_test:prj_test/" + name}})
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		last := parts[len(parts)-1]
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case len(parts) >= 8 && (parts[7] == "users" || parts[7] == "logical-databases"):
			f.child(w, r.Method, parts, body, send, accepted)
		case parts[len(parts)-2] == "operations":
			send(map[string]any{"id": last, "status": "succeeded"})
		case len(parts) == 5 && parts[3] == "projects":
			send(map[string]any{"id": "project"})
		case len(parts) >= 6 && parts[5] == "read-replicas":
			f.replica(t, w, r, last, body, send, accepted)
		case r.Method == "POST" && last == "databases":
			if body["poolingEnabled"] == false {
				t.Error("an explicit false on create must work with an older service")
			}
			obj := map[string]any{"slug": "dbi_123456789abc", "resourceName": "ezgh:databases:us-west-1:org_test:prj_test/dbi_123456789abc", "vpc": "vpc_123456789abc", "adminSecret": "sec_123456789abc", "status": "available",
				"endpoint": map[string]any{"hostname": "db-123456789abc.us-west-1.ezghcompute.com", "port": 5432}, "description": nil, "allowedSourceCidrs": []any{"10.0.0.0/16"},
				"storage": map[string]any{"volumeType": "gp1", "iops": 3000, "throughputMBps": 125}, "backup": map[string]any{"retentionDays": 7, "windowUtc": "03:00-03:30"}, "maintenance": map[string]any{"windowUtc": "sun:04:00-sun:04:30"}}
			for k, v := range body {
				if k == "branch" {
					b := v.(map[string]any)
					if _, ok := body["source"]; ok || b["mode"] != "masked" || b["database"] != "dbi_abcdefabcdef" || b["expiresInSeconds"] != float64(7200) || b["time"] != "2026-11-02T10:00:00Z" {
						t.Error("unexpected branch create options")
					}
					masks, ok := b["masks"].([]any)
					if !ok || len(masks) != 1 || masks[0].(map[string]any)["logicalDatabase"] != "shop" || masks[0].(map[string]any)["schema"] != "public" || masks[0].(map[string]any)["method"] != "redact" {
						t.Error("missing mask target")
					}
					obj["engine"], obj["engineVersion"] = "postgresql", "18"
					obj["branch"] = map[string]any{"database": b["database"], "mode": b["mode"], "time": "2026-11-02T10:00:00.000Z", "expiresAt": "2026-11-02T12:00:00.000Z"}
					continue
				}
				if k == "source" { // the source fixes the engine
					obj["engine"], obj["engineVersion"] = "postgresql", "18"
					continue
				}
				merge(obj, k, v)
			}
			obj["subnet"] = body["subnet"]
			if body["description"] == "" {
				obj["description"] = nil
			}
			params, _ := obj["parameters"].(map[string]any)
			if params == nil {
				params = map[string]any{}
			}
			params["shared_buffers"] = "128MB" // a default the API adds
			obj["parameters"] = params
			poolFixture(obj)
			f.objects["dbi_123456789abc"] = obj
			accepted("create-db", "dbi_123456789abc")
		case r.Method == "POST" && last == "backups":
			if f.objects[parts[len(parts)-2]] == nil {
				w.WriteHeader(404)
				return
			}
			f.objects["dbb_123456789abc"] = map[string]any{"slug": "dbb_123456789abc", "resourceName": "ezgh:databases:us-west-1:org_test:prj_test/dbb_123456789abc", "database": parts[len(parts)-2], "kind": "manual", "engine": "postgresql", "engineVersion": "18", "sizeBytes": "1048576", "status": "available", "createdAt": "2026-11-02T10:00:00.000Z", "expiresAt": nil}
			accepted("create-backup", "dbb_123456789abc")
		case f.objects[last] != nil && r.Method == "GET":
			send(f.objects[last])
		case f.objects[last] != nil && r.Method == "PATCH":
			f.patches++
			obj := f.objects[last]
			for k, v := range body {
				merge(obj, k, v)
			}
			if body["description"] == "" {
				obj["description"] = nil // the API shows an empty description as null
			}
			if _, ok := body["branch"]; ok {
				t.Error("branch was sent during update")
			}
			poolFixture(obj)
			if body["name"] == "preview-updated" {
				// Endpoint availability may change independently during apply.
				obj["readerEndpoint"], obj["pooledEndpoint"] = nil, nil
			}
			accepted("modify", last)
		case f.objects[last] != nil && r.Method == "DELETE":
			if strings.HasPrefix(last, "dbb_") {
				f.objects[last]["status"] = "deleting"
				send(f.objects[last])
				delete(f.objects, last)
				return
			}
			f.deletes = append(f.deletes, r.URL.Query().Get("finalBackup"))
			delete(f.objects, last)
			accepted("delete", last)
		default:
			w.WriteHeader(404)
			send(map[string]any{"error": map[string]any{"code": "not_found", "message": "missing"}})
		}
	}
}

// child serves logical databases and users, keyed by "users/<name>" and "logical-databases/<name>",
// with databases-api's rules: a create of a managed name that's missing makes it again, any other
// name it holds is already_exists; a rotate needs its logical database available; every operation
// that succeeds clears failure.
func (f *fixture) child(w http.ResponseWriter, method string, parts []string, body map[string]any, send func(any), accepted func(string, string)) {
	f.calls = append(f.calls, method+" "+strings.Join(parts[7:], "/"))
	collection, name := parts[7], ""
	if len(parts) > 8 {
		name = parts[8]
	} else if n, ok := body["name"].(string); ok {
		name = n
	}
	key := collection + "/" + name
	obj := f.objects[key]
	switch {
	case method == "POST" && len(parts) == 8:
		if obj != nil && obj["status"] != "missing" {
			w.WriteHeader(409)
			send(map[string]any{"error": map[string]any{"code": "already_exists", "message": "The database already has a " + strings.TrimSuffix(strings.ReplaceAll(collection, "-", " "), "s") + " with this name"}})
			return
		}
		obj = map[string]any{"database": parts[6], "name": name, "managed": true, "status": "available", "failure": nil, "observedAt": "2026-11-03T10:00:00.000Z", "createdAt": "2026-11-03T10:00:00.000Z"}
		if collection == "users" {
			obj["preset"], obj["logicalDatabase"], obj["secret"] = body["preset"], body["logicalDatabase"], "sec_222222222222"
			if body["authentication"] == "iam" {
				obj["authentication"], obj["secret"] = "iam", nil
			}
			obj["queryBudget"], obj["poolSettings"] = body["queryBudget"], body["poolSettings"]
		}
		f.objects[key] = obj
		accepted("create-"+name, parts[6]+"/"+key)
	case obj == nil:
		w.WriteHeader(404)
		send(map[string]any{"error": map[string]any{"code": "not_found", "message": "missing"}})
	case method == "GET":
		send(obj)
	case method == "PATCH" && f.failPatch:
		f.failPatch = false
		w.WriteHeader(500)
		send(map[string]any{"error": map[string]any{"code": "internal", "message": "PATCH failed"}})
	case method == "PATCH":
		if preset, ok := body["preset"]; ok {
			obj["preset"], obj["failure"], obj["status"] = preset, nil, "available"
		}
		for _, key := range []string{"queryBudget", "poolSettings"} {
			if v, ok := body[key]; ok {
				obj[key] = v
			}
		}
		accepted("modify-"+name, parts[6]+"/"+key)
	case method == "POST" && parts[len(parts)-1] == "rotate-password":
		if obj["authentication"] == "iam" {
			w.WriteHeader(409)
			send(map[string]any{"error": map[string]any{"code": "iam_password_disabled", "message": "IAM has no password"}})
			return
		}
		if ld, _ := f.objects["logical-databases/"+obj["logicalDatabase"].(string)]; ld != nil && ld["status"] != "available" {
			w.WriteHeader(409)
			send(map[string]any{"error": map[string]any{"code": "logical_database_not_available", "message": "The logical database " + obj["logicalDatabase"].(string) + " is " + ld["status"].(string)}})
			return
		}
		obj["status"], obj["secret"], obj["failure"] = "available", "sec_333333333333", nil // as when the customer had deleted the Secret
		accepted("rotate-"+name, parts[6]+"/"+key)
	case method == "DELETE":
		delete(f.objects, key)
		accepted("delete-"+name, parts[6]+"/"+key)
	}
}
func (f *fixture) provider() string {
	return fmt.Sprintf(`
provider "ezghcloud" {
 api_token = "fixture"
 organization_id = "org_test"
 endpoints = { orgs = %[1]q, databases = %[1]q }
}
`, f.URL)
}

func TestAccDatabaseLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	config := func(instanceType string, size int, version string, workMem ...string) string {
		mem := "8MB"
		if len(workMem) > 0 {
			mem = workMem[0]
		}
		return f.provider() + fmt.Sprintf(`
resource "ezghcloud_database" "orders" {
 project_id = "prj_test"
 name = "orders"
 description = ""
 engine = "postgresql"
 engine_version = %[3]q
 pooling_enabled = false
 instance_type = %[1]q
 storage_size_gib = %[2]d
 subnet_id = "sbn_123456789abc"
 parameters = { work_mem = %[4]q }
}
data "ezghcloud_database" "orders" {
 project_id = "prj_test"
 id = ezghcloud_database.orders.id
}
`, instanceType, size, version, mem)
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			if len(f.deletes) != 1 || f.deletes[0] != "true" {
				return fmt.Errorf("final backups asked for: %v", f.deletes)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{Config: config("gs-1.large", 20, "18"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "id", "dbi_123456789abc"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "admin_secret_id", "sec_123456789abc"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "endpoint_port", "5432"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "storage_iops", "3000"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "parameters.%", "1"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "final_backup_on_destroy", "true"),
				resource.TestCheckResourceAttr("data.ezghcloud_database.orders", "parameters.shared_buffers", "128MB"),
				resource.TestCheckResourceAttr("data.ezghcloud_database.orders", "vpc_id", "vpc_123456789abc"))},
			{Config: config("gs-1.xlarge", 40, "18"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "instance_type", "gs-1.xlarge"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "storage_size_gib", "40"),
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "id", "dbi_123456789abc"))},
			// A parameter Terraform never managed survives a change to one it does.
			{Config: config("gs-1.xlarge", 40, "18", "16MB"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database.orders", "parameters.work_mem", "16MB"),
				resource.TestCheckResourceAttr("data.ezghcloud_database.orders", "parameters.shared_buffers", "128MB"))},
			{Config: config("gs-1.xlarge", 40, "17"), ExpectError: regexp.MustCompile(`blue/green deployment`)},
			// storage_size_gib is a floor: a lower value is a warning and plans no change.
			{Config: config("gs-1.xlarge", 20, "18", "16MB"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("ezghcloud_database.orders", plancheck.ResourceActionNoop)}},
				Check: resource.TestCheckResourceAttr("ezghcloud_database.orders", "storage_size_gib", "40")},
			// Nothing replaces a database: these are refused at plan, never a -/+.
			{Config: strings.Replace(config("gs-1.xlarge", 40, "18", "16MB"), "sbn_123456789abc", "sbn_999999999999", 1), ExpectError: regexp.MustCompile(`subnet_id can't change`)},
			{Config: strings.Replace(config("gs-1.xlarge", 40, "18", "16MB"), `engine = "postgresql"`, `engine = "postgres"`, 1), ExpectError: regexp.MustCompile(`engine can't change`)},
			// A blue/green switchover keeps the dbi_ and endpoint and moves the version: set it, nothing is replaced.
			{PreConfig: func() { f.mu.Lock(); f.objects["dbi_123456789abc"]["engineVersion"] = "19"; f.mu.Unlock() },
				Config: config("gs-1.xlarge", 40, "19", "16MB"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("ezghcloud_database.orders", plancheck.ResourceActionNoop)}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ezghcloud_database.orders", "id", "dbi_123456789abc"),
					resource.TestCheckResourceAttr("ezghcloud_database.orders", "engine_version", "19"),
					resource.TestCheckResourceAttr("ezghcloud_database.orders", "endpoint_hostname", "db-123456789abc.us-west-1.ezghcompute.com"))},
			{ResourceName: "ezghcloud_database.orders", ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id", "parameters", "description"}},
		}})
}

// The restore source is set once: removing or changing it updates state only, never the database.
func TestAccDatabaseRestoreSourceSetOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	config := func(source string) string {
		return f.provider() + fmt.Sprintf(`
resource "ezghcloud_database" "restored" {
 project_id = "prj_test"
 name = "restored"
 instance_type = "gs-1.large"
 storage_size_gib = 20
 subnet_id = "sbn_123456789abc"
 final_backup_on_destroy = false
 %s
}
`, source)
	}
	update := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("ezghcloud_database.restored", plancheck.ResourceActionUpdate)}}
	kept := resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr("ezghcloud_database.restored", "id", "dbi_123456789abc"),
		func(*terraform.State) error {
			if f.patches != 0 || len(f.deletes) != 0 {
				return fmt.Errorf("source change reached the API: %d patches, deletes %v", f.patches, f.deletes)
			}
			return nil
		})
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: config(`source_backup_id = "dbb_123456789abc"`), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database.restored", "source_backup_id", "dbb_123456789abc"),
				resource.TestCheckResourceAttr("ezghcloud_database.restored", "engine_version", "18"))},
			{Config: config(`source_backup_id = "dbb_999999999999"`), ConfigPlanChecks: update, Check: kept},
			{Config: config(""), ConfigPlanChecks: update, Check: resource.ComposeAggregateTestCheckFunc(kept,
				resource.TestCheckNoResourceAttr("ezghcloud_database.restored", "source_backup_id"))},
		}})
}

func TestAccDatabaseBackupLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	config := f.provider() + `
resource "ezghcloud_database" "orders" {
 project_id = "prj_test"
 name = "orders"
 engine = "postgresql"
 engine_version = "18"
 instance_type = "gs-1.large"
 storage_size_gib = 20
 subnet_id = "sbn_123456789abc"
 final_backup_on_destroy = false
}
resource "ezghcloud_database_backup" "before" {
 project_id = "prj_test"
 database_id = ezghcloud_database.orders.id
}
data "ezghcloud_database_backup" "before" {
 project_id = "prj_test"
 id = ezghcloud_database_backup.before.id
}
`
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			if len(f.deletes) != 1 || f.deletes[0] != "false" || len(f.objects) != 0 {
				return fmt.Errorf("left %v, final backups %v", f.objects, f.deletes)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{Config: config, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database_backup.before", "id", "dbb_123456789abc"),
				resource.TestCheckResourceAttr("ezghcloud_database_backup.before", "kind", "manual"),
				resource.TestCheckNoResourceAttr("ezghcloud_database_backup.before", "expires_at"),
				resource.TestCheckResourceAttr("data.ezghcloud_database_backup.before", "database_id", "dbi_123456789abc"),
				resource.TestCheckResourceAttr("data.ezghcloud_database_backup.before", "size_bytes", "1048576"))},
			// A backup outlives its database: neither a new database_id nor the database's replacement deletes it.
			{Config: strings.Replace(config, "ezghcloud_database.orders.id", `"dbi_999999999999"`, 1), ExpectError: regexp.MustCompile(`database_id can't change`)},
			{Config: config, Taint: []string{"ezghcloud_database.orders"}, ExpectError: regexp.MustCompile(`database_id can't change`)},
			{ResourceName: "ezghcloud_database_backup.before", ImportState: true, ImportStateId: "org_test/prj_test/dbb_123456789abc", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		}})
}

func TestAccDatabaseUserLifecycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	config := func(preset string) string {
		return f.provider() + fmt.Sprintf(`
resource "ezghcloud_database_logical_database" "shop" {
 project_id = "prj_test"
 database_id = "dbi_123456789abc"
 name = "shop"
}
resource "ezghcloud_database_user" "app" {
 project_id = "prj_test"
 database_id = "dbi_123456789abc"
 name = "app"
 logical_database = ezghcloud_database_logical_database.shop.name
 preset = %q
}
`, preset)
	}
	set := func(key, field string, v any) func() {
		return func() { f.mu.Lock(); f.objects[key][field] = v; f.mu.Unlock() }
	}
	calls := func(want ...string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			var got []string
			for _, c := range f.calls {
				if !strings.HasPrefix(c, "GET ") {
					got = append(got, c)
				}
			}
			f.calls = nil
			if strings.Join(got, ",") != strings.Join(want, ",") {
				return fmt.Errorf("calls %v, want %v", got, want)
			}
			return nil
		}
	}
	action := func(a plancheck.ResourceActionType, addresses ...string) resource.ConfigPlanChecks {
		var checks []plancheck.PlanCheck
		for _, address := range addresses {
			checks = append(checks, plancheck.ExpectResourceAction(address, a))
		}
		return resource.ConfigPlanChecks{PreApply: checks}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			if f.objects["users/app"] != nil || f.objects["logical-databases/shop"] != nil {
				return fmt.Errorf("left %v", f.objects)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{Config: config("readWrite"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "id", "dbi_123456789abc/app"),
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "secret_id", "sec_222222222222"),
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "status", "available"),
				resource.TestCheckResourceAttr("ezghcloud_database_logical_database.shop", "status", "available"),
				calls("POST logical-databases", "POST users"))},
			// A preset change is one PATCH in place, never a replacement.
			{Config: config("readOnly"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("ezghcloud_database_user.app", plancheck.ResourceActionUpdate),
				plancheck.ExpectKnownValue("ezghcloud_database_user.app", tfjsonpath.New("secret_id"), knownvalue.StringExact("sec_222222222222"))}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ezghcloud_database_user.app", "preset", "readOnly"),
					calls("PATCH users/app"))},
			// Dropped in SQL: missing plans an in-place update, which rotates the user and creates the logical database again.
			{PreConfig: func() { set("users/app", "status", "missing")(); set("logical-databases/shop", "status", "missing")() },
				Config: config("readOnly"), ConfigPlanChecks: action(plancheck.ResourceActionUpdate, "ezghcloud_database_user.app", "ezghcloud_database_logical_database.shop"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ezghcloud_database_user.app", "status", "available"),
					resource.TestCheckResourceAttr("ezghcloud_database_user.app", "secret_id", "sec_333333333333"),
					resource.TestCheckResourceAttr("ezghcloud_database_logical_database.shop", "status", "available"),
					calls("POST logical-databases", "POST users/app/rotate-password"))},
			// A rotate that brought it back is saved before a PATCH that fails, so the retry only PATCHes.
			{PreConfig: func() {
				set("users/app", "status", "missing")()
				f.mu.Lock()
				f.failPatch, f.calls = true, nil
				f.mu.Unlock()
			},
				Config: config("readWrite"), ExpectError: regexp.MustCompile(`PATCH failed`)},
			{Config: config("readWrite"), Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "preset", "readWrite"),
				calls("POST users/app/rotate-password", "PATCH users/app", "PATCH users/app"))},
			{Config: config("readOnly"), Check: calls("PATCH users/app")},
			// A drop the engine refused: the user stays available, with no Secret and the reason. Refresh
			// shows it, and the plan rotates it in place for a new Secret.
			{PreConfig: func() {
				set("users/app", "failure", map[string]any{"code": "user_is_definer", "message": "The user is a view's or routine's definer"})()
				set("users/app", "secret", nil)()
			}, RefreshState: true, ExpectNonEmptyPlan: true, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "failure_code", "user_is_definer"),
				resource.TestCheckResourceAttr("ezghcloud_database_user.app", "failure_message", "The user is a view's or routine's definer"),
				resource.TestCheckNoResourceAttr("ezghcloud_database_user.app", "secret_id"),
				resource.TestCheckNoResourceAttr("ezghcloud_database_logical_database.shop", "failure_code"))},
			{PreConfig: func() { f.mu.Lock(); f.calls = nil; f.mu.Unlock() }, Config: config("readOnly"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("ezghcloud_database_user.app", plancheck.ResourceActionUpdate),
				plancheck.ExpectUnknownValue("ezghcloud_database_user.app", tfjsonpath.New("secret_id")),
				plancheck.ExpectKnownValue("ezghcloud_database_user.app", tfjsonpath.New("failure_code"), knownvalue.Null())}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ezghcloud_database_user.app", "secret_id", "sec_333333333333"),
					resource.TestCheckNoResourceAttr("ezghcloud_database_user.app", "failure_code"),
					calls("POST users/app/rotate-password"))},
			// Any update plans the failure null, and the operation clears it.
			{PreConfig: func() { set("users/app", "failure", map[string]any{"code": "x", "message": "y"})() },
				Config: config("readWrite"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectKnownValue("ezghcloud_database_user.app", tfjsonpath.New("failure_code"), knownvalue.Null())}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("ezghcloud_database_user.app", "failure_code"),
					calls("PATCH users/app"))},
			// A failed user is replaced: the API deletes the failed row, and the create runs again.
			{PreConfig: func() {
				set("users/app", "status", "failed")()
				set("users/app", "failure", map[string]any{"code": "already_exists", "message": "The database already has a user with this name"})()
			}, Config: config("readWrite"), ConfigPlanChecks: action(plancheck.ResourceActionDestroyBeforeCreate, "ezghcloud_database_user.app"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("ezghcloud_database_user.app", "status", "available"),
					calls("DELETE users/app", "POST users"))},
			// A rotate needs its logical database available: the API's refusal is shown as it is.
			{PreConfig: func() { set("users/app", "status", "missing")(); set("logical-databases/shop", "status", "creating")() },
				Config: config("readWrite"), ExpectError: regexp.MustCompile(`The logical database shop is creating`)},
			{PreConfig: func() {
				set("logical-databases/shop", "status", "available")()
				f.mu.Lock()
				f.calls = nil
				f.mu.Unlock()
			},
				Config: config("readWrite"), Check: calls("POST users/app/rotate-password")},
			// A name the database already holds is refused with the API's message, and nothing is saved.
			{Config: config("readWrite") + `
resource "ezghcloud_database_logical_database" "again" {
 project_id = "prj_test"
 database_id = "dbi_123456789abc"
 name = "shop"
}
`, ExpectError: regexp.MustCompile(`The database already has a logical database with this name`)},
			// A 404 removes it from state, so the plan creates it.
			{PreConfig: func() { f.mu.Lock(); delete(f.objects, "users/app"); f.calls = nil; f.mu.Unlock() },
				Config: config("readOnly"), ConfigPlanChecks: action(plancheck.ResourceActionCreate, "ezghcloud_database_user.app"), Check: calls("POST users")},
			{ResourceName: "ezghcloud_database_user.app", ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc/app", ImportStateVerify: true},
			{ResourceName: "ezghcloud_database_logical_database.shop", ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc/shop", ImportStateVerify: true},
			{PreConfig: func() {
				f.mu.Lock()
				f.objects["users/handmade"] = map[string]any{"database": "dbi_123456789abc", "name": "handmade", "managed": false, "preset": nil, "logicalDatabase": nil, "secret": nil, "status": nil, "observedAt": "2026-11-03T10:00:00.000Z", "createdAt": nil}
				f.mu.Unlock()
			}, ResourceName: "ezghcloud_database_user.app", ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc/handmade", ExpectError: regexp.MustCompile(`Only users created through EZGH can be imported`)},
			{Config: config("admin"), ExpectError: regexp.MustCompile(`readOnly, readWrite or owner`)},
		}})
}

func poolFixture(obj map[string]any) {
	if _, ok := obj["poolingEnabled"]; !ok {
		return
	} // older response
	obj["pooledEndpoint"] = nil
	if obj["poolingEnabled"] == true {
		obj["pooledEndpoint"] = map[string]any{"hostname": "pool.example.test", "port": 6432}
	}
	obj["readerEndpoint"] = map[string]any{"hostname": "read.example.test", "port": 5432}
}

func TestAccDatabaseBranchAndPool(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	config := func(pool bool) string {
		return f.provider() + fmt.Sprintf(`
resource "ezghcloud_database" "copy" {
 project_id = "prj_test"
 name = "preview"
 instance_type = "gs-1.large"
 storage_size_gib = 20
 subnet_id = "sbn_123456789abc"
 branch_database_id = "dbi_abcdefabcdef"
 branch_mode = "masked"
 branch_time = "2026-11-02T10:00:00Z"
 branch_masks = { "shop.public.people.email" = "redact" }
 branch_expires_in_seconds = 7200
 final_backup_on_destroy = false
 pooling_enabled = %t
}
data "ezghcloud_database" "copy" {
 project_id = "prj_test"
 id = ezghcloud_database.copy.id
}
`, pool)
	}
	const name = "ezghcloud_database.copy"
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config(true), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(name, "branch_mode", "masked"),
			resource.TestCheckResourceAttr(name, "branch_source_time", "2026-11-02T10:00:00.000Z"),
			resource.TestCheckResourceAttr(name, "branch_expires_at", "2026-11-02T12:00:00.000Z"),
			resource.TestCheckResourceAttr("data."+name, "branch_database_id", "dbi_abcdefabcdef"),
			resource.TestCheckResourceAttr("data."+name, "reader_endpoint_hostname", "read.example.test"),
			resource.TestCheckResourceAttr(name, "pooled_endpoint_port", "6432"))},
		{ResourceName: name, ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc", ImportStateVerify: true,
			ImportStateVerifyIgnore: []string{"operation_id", "branch_masks", "branch_time", "branch_expires_in_seconds", "final_backup_on_destroy"}},
		{Config: strings.Replace(config(true), " pooling_enabled = true", "", 1),
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			Check:            resource.TestCheckResourceAttr(name, "pooling_enabled", "true")},
		{Config: strings.Replace(config(true), "preview", "preview-updated", 1),
			Check: resource.ComposeAggregateTestCheckFunc(resource.TestCheckNoResourceAttr(name, "reader_endpoint_hostname"), resource.TestCheckNoResourceAttr(name, "pooled_endpoint_port"))},
		{Config: config(false), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)}},
			Check: resource.ComposeAggregateTestCheckFunc(resource.TestCheckResourceAttr(name, "pooling_enabled", "false"), resource.TestCheckNoResourceAttr(name, "pooled_endpoint_port"))},
		{Config: strings.Replace(config(false), "7200", "9600", 1), ExpectError: regexp.MustCompile("Branch settings are immutable")},
		{Config: strings.Replace(config(false), "redact", "null", 1), ExpectError: regexp.MustCompile("Branch settings are immutable")},
		{Config: strings.Replace(config(false), "dbi_abcdefabcdef", "dbi_aaaaaaaaaaaa", 1), ExpectError: regexp.MustCompile("Branch settings are immutable")},
		{Config: strings.Replace(config(false), " pooling_enabled", " deletion_protection = true\n pooling_enabled", 1), ExpectError: regexp.MustCompile("Branch has an expiration")},
	}})
}

func (f *fixture) replica(t *testing.T, w http.ResponseWriter, r *http.Request, last string, body map[string]any, send func(any), accepted func(string, string)) {
	const id = "dbr_123456789abc"
	obj := f.objects[id]
	if last == "read-replicas" && r.Method == "POST" {
		if body["database"] != "dbi_abcdefabcdef" || body["maxLagBytes"] != "16777216" || body["dedicated"] != false || body["instanceType"] != "gs-1.large" || body["region"] != nil {
			t.Errorf("invalid replica creation body %v", body)
		}
		obj = map[string]any{
			"slug": id, "resourceName": "ezgh:databases:us-west-1:org_test:prj_test/" + id, "region": "us-west-1", "status": "available",
			"storage": map[string]any{"volumeType": "gp1", "sizeGiB": 30, "iops": 3000, "throughputMBps": 125},
			"engine":  "postgresql", "engineVersion": "18", "lastReportedAt": "2026-12-16T15:00:00.000Z", "lagBytes": "42",
			"endpoint":  map[string]any{"hostname": "report.example.test", "port": 5432},
			"createdAt": "2026-12-16T12:30:00.000Z", "updatedAt": "2026-12-16T12:30:00.000Z",
		}
		for k, v := range body {
			obj[k] = v
		}
		f.objects[id] = obj
		accepted("create-replica", id)
		return
	}
	if obj == nil || last != id {
		w.WriteHeader(404)
		send(map[string]any{"error": map[string]any{"code": "not_found", "message": "missing"}})
		return
	}
	switch r.Method {
	case "PATCH":
		if obj["status"] == "failed" {
			if len(body) != 1 || body["name"] != obj["name"] {
				t.Errorf("expected in-place retry of the existing replica, got %v", body)
			}
			obj["status"], obj["reason"], obj["lagBytes"] = "available", nil, "50"
			obj["endpoint"] = map[string]any{"hostname": "report.example.test", "port": 5432}
			accepted("retry-replica", id)
			return
		}
		if len(body) != 4 || body["dedicated"] != true || body["maxLagBytes"] != "40000" || body["instanceType"] != "gs-1.xlarge" || body["tags"] == nil {
			t.Errorf("expected mutable fields only, got %v", body)
		}
		for k, v := range body {
			obj[k] = v
		}
		obj["endpoint"], obj["lagBytes"], obj["status"], obj["reason"] = nil, nil, "degraded", "lagging"
		accepted("modify-replica", id)
	case "GET":
		send(obj)
	case "DELETE":
		delete(f.objects, id)
		accepted("delete-replica", id)
	default:
		t.Errorf("unexpected replica request %s", r.Method)
		w.WriteHeader(405)
	}
}

func TestAccDatabaseReadReplica(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const name = "ezghcloud_database_read_replica.report"
	config := f.provider() + `
resource "ezghcloud_database_read_replica" "report" {
 project_id = "prj_test"
 database_id = "dbi_abcdefabcdef"
 name = "report"
 instance_type = "gs-1.large"
}
data "ezghcloud_database_read_replica" "report" {
 project_id = "prj_test"
 id = ezghcloud_database_read_replica.report.id
}
`
	update := strings.Replace(config, `instance_type = "gs-1.large"`, `instance_type = "gs-1.xlarge"
 dedicated = true
 tags = { team = "analytics" }
 max_lag_bytes = 40000`, 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(_ *terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.objects) != 0 {
				return fmt.Errorf("replica still exists")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{Config: config, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(name, "id", "dbr_123456789abc"),
				resource.TestCheckResourceAttr(name, "dedicated", "false"),
				resource.TestCheckResourceAttr(name, "region", "us-west-1"),
				resource.TestCheckResourceAttr(name, "max_lag_bytes", "16777216"),
				resource.TestCheckResourceAttr(name, "lag_bytes", "42"),
				resource.TestCheckResourceAttr("data."+name, "endpoint_hostname", "report.example.test"),
				resource.TestCheckResourceAttr("data."+name, "storage_size_gib", "30"))},
			{ResourceName: name, ImportState: true, ImportStateId: "org_test/prj_test/dbr_123456789abc", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
			{Config: config, PreConfig: func() {
				// An operation can fail after a timed-out create returned its ID.
				f.mu.Lock()
				defer f.mu.Unlock()
				obj := f.objects["dbr_123456789abc"]
				obj["status"], obj["endpoint"], obj["reason"], obj["lagBytes"] = "failed", nil, "could not stream", nil
			}, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "available"),
					resource.TestCheckResourceAttr(name, "id", "dbr_123456789abc"),
					resource.TestCheckResourceAttr(name, "lag_bytes", "50"),
					resource.TestCheckResourceAttr(name, "endpoint_hostname", "report.example.test"))},
			{Config: update, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)}},
				Check: resource.ComposeAggregateTestCheckFunc(resource.TestCheckResourceAttr(name, "status", "degraded"), resource.TestCheckResourceAttr(name, "tags.team", "analytics"),
					resource.TestCheckNoResourceAttr(name, "endpoint_hostname"), resource.TestCheckNoResourceAttr("data."+name, "lag_bytes"))},
			{Config: strings.Replace(update, "40000", "1073741825", 1), ExpectError: regexp.MustCompile("Invalid replication lag")},
			{Config: strings.Replace(update, "dbi_abcdefabcdef", "dbi_555555555555", 1), ExpectError: regexp.MustCompile("database_id can't change")},
			{Config: strings.Replace(update, "dedicated = true", "region = \"us-east-1\"", 1), ExpectError: regexp.MustCompile("region can't change")},
		}})
}

func TestAccDatabaseUserPolicies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const addr = "ezghcloud_database_user.app"
	config := func(extra string) string {
		return f.provider() + `
resource "ezghcloud_database_user" "app" {
 project_id = "prj_test"
 database_id = "dbi_123456789abc"
 name = "app"
 logical_database = "shop"
 preset = "readOnly"
 ` + extra + `
}
`
	}
	const pw = `
 query_budget_mode = "observe"
 statement_timeout_ms = 1200
 max_connections = 8
 pool_size = 4
 max_pool_clients = 22`
	const iam = `
 authentication = "iam"
 query_budget_mode = "enforce"
 max_connections = 2`
	change := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config("query_budget_mode = \"observe\""), ExpectError: regexp.MustCompile("Missing query budget limit")},
		{Config: config("max_connections = 0"), ExpectError: regexp.MustCompile("Invalid connection limit")},
		{Config: config("pool_size = 21"), ExpectError: regexp.MustCompile("Invalid pool size")},
		{Config: config(iam + "\n pool_size=1"), ExpectError: regexp.MustCompile("Pool settings require password authentication")},
		{Config: config(pw), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(addr, "pool_size", "4"),
			resource.TestCheckResourceAttr(addr, "max_pool_clients", "22"),
			resource.TestCheckResourceAttr(addr, "query_budget_mode", "observe"),
			resource.TestCheckResourceAttr(addr, "authentication", "password"),
			resource.TestCheckResourceAttr(addr, "statement_timeout_ms", "1200"))},
		{ResourceName: addr, ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc/app", ImportStateVerify: true},
		{PreConfig: func() {
			f.mu.Lock()
			f.objects["users/app"]["failure"] = map[string]any{"code": "rotation_failed", "message": "Rotation failed"}
			f.mu.Unlock()
		}, Config: config("pool_size = 2"), ConfigPlanChecks: change, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(addr, "failure_code", "rotation_failed"),
			resource.TestCheckResourceAttr(addr, "pool_size", "2"), resource.TestCheckNoResourceAttr(addr, "query_budget_mode"), resource.TestCheckNoResourceAttr(addr, "max_pool_clients"))},
		{Config: config(""), ConfigPlanChecks: change, Check: resource.TestCheckNoResourceAttr(addr, "pool_size")},
		{Config: config(iam), ExpectError: regexp.MustCompile("Authentication is immutable")},
		{Config: config(""), Destroy: true},
		{Config: config(iam), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(addr, "authentication", "iam"), resource.TestCheckNoResourceAttr(addr, "secret_id"), resource.TestCheckResourceAttr(addr, "max_connections", "2"))},
		{ResourceName: addr, ImportState: true, ImportStateId: "org_test/prj_test/dbi_123456789abc/app", ImportStateVerify: true},
		{PreConfig: func() { f.mu.Lock(); f.objects["users/app"]["status"] = "missing"; f.mu.Unlock() }, Config: config(iam), ConfigPlanChecks: change,
			Check: resource.ComposeAggregateTestCheckFunc(resource.TestCheckResourceAttr(addr, "status", "available"), resource.TestCheckNoResourceAttr(addr, "secret_id"))},
		{Config: config("authentication = \"iam\""), ConfigPlanChecks: change, Check: resource.TestCheckNoResourceAttr(addr, "query_budget_mode")},
	}})
}
