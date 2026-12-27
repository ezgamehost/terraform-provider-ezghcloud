package backups_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/provider"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/services/backups"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

var factories = map[string]func() (tfprotov6.ProviderServer, error){"ezghcloud": providerserver.NewProtocol6WithError(provider.New("test")())}

const (
	prefix  = "/v1/organizations/org_test/projects/prj_test/"
	vaultID = "bkv_vvvvvvvvvvvv"
	planID  = "bkp_pppppppppppp"
	vault   = prefix + "vaults/" + vaultID
	plan    = prefix + "plans/" + planID
)

// fakeAPI is the Backups API as the provider sees it, with one vault and one plan at most. locked is a
// vault holding a recovery point nobody can delete yet. failOp fails the next operation;
// unreachable refuses the next vault; busy is the operation the next DELETE of the vault names.
type fakeAPI struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	bodies  map[string][]map[string]any
	deletes int
	locked  bool
	failOp  bool

	unreachable bool
	noEconomy   bool
	busy        string
	query       string // the last DELETE of the vault's
	expires     bool   // a plan's change or deletion needs expireRecoveryPoints
	lose        bool   // every PATCH is carried out, and its answer lost
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.EscapedPath()
	if r.Method == "DELETE" && p == vault {
		f.query = r.URL.RawQuery
	}
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	if r.Method == "PATCH" || r.Method == "POST" {
		f.bodies[r.Method+" "+p] = append(f.bodies[r.Method+" "+p], maps.Clone(body))
	}
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status int, code, message string) {
		answer(status, map[string]any{"error": map[string]any{"code": code, "message": message}})
	}
	accept := func() {
		w.Header().Set("Location", "/v1/organizations/org_test/operations/op-1")
		answer(202, map[string]any{"id": "op-1", "status": "running", "target": map[string]any{"resourceName": "ezgh:us-west-1:org_test:prj_test:" + vaultID}})
	}
	change := func() {
		for k, v := range body {
			if k != "s3" {
				f.objects[p][k] = v
				continue
			}
			f.objects[p]["s3"].(map[string]any)["accessKeyId"] = v.(map[string]any)["accessKeyId"]
		}
	}
	switch {
	case p == "/v1/organizations/org_test/projects/prj_test":
		answer(200, map[string]any{"id": "prj_test"})
	case strings.Contains(p, "/operations/"):
		if f.failOp {
			f.failOp = false
			answer(200, map[string]any{"status": "failed", "error": map[string]any{"code": "internal_error", "message": "Something broke."}})
			return
		}
		answer(200, map[string]any{"status": "succeeded"})
	case r.Method == "POST" && p == prefix+"vaults" && f.unreachable:
		f.unreachable = false
		refuse(409, "vault_unreachable", "The bucket refused the key.")
	case r.Method == "POST" && p == prefix+"vaults" && f.noEconomy && body["storageTier"] == "economy":
		refuse(409, "storage_tier_unavailable", "Economy storage isn't available for new vaults here")
	case r.Method == "DELETE" && p == vault && f.busy != "":
		answer(409, map[string]any{"error": map[string]any{"code": "operation_in_progress", "message": "The vault is still being created.", "operationId": f.busy}})
		f.busy = ""
	case r.Method == "POST" && p == prefix+"vaults":
		v := map[string]any{"slug": vaultID, "resourceName": "ezgh:us-west-1:org_test:prj_test:" + vaultID, "name": body["name"], "tags": body["tags"], "kind": body["kind"], "status": "available", "s3": nil, "protection": nil}
		// Leave it absent for legacy managed creates. Newer responses return the tier, or null for S3.
		if tier, ok := body["storageTier"]; ok || body["kind"] == "s3" {
			v["storageTier"] = tier
		}
		if s, ok := body["s3"].(map[string]any); ok {
			s = maps.Clone(s)
			delete(s, "secretAccessKey")
			v["s3"] = s
		}
		if days := body["minimumRetentionDays"]; days != nil {
			v["protection"] = map[string]any{"minimumRetentionDays": days, "status": "active"}
		}
		f.objects[vault] = v
		accept()
	case r.Method == "POST" && p == vault+"/protect":
		f.objects[vault]["protection"] = map[string]any{"minimumRetentionDays": body["minimumRetentionDays"], "status": "active"}
		answer(200, f.objects[vault])
	case r.Method == "POST" && p == prefix+"plans":
		body["slug"], body["resourceName"], body["status"] = planID, "ezgh:us-west-1:org_test:prj_test:"+planID, "active"
		body["refusedChildren"] = []any{map[string]string{"id": "vol_c", "type": "blockstore.volume", "parentId": "kcl_a", "code": "not_found", "message": "You may not back it up."}}
		f.objects[plan] = body
		answer(201, body)
	case f.objects[p] == nil:
		refuse(404, "not_found", "Not found")
	case r.Method == "GET":
		answer(200, f.objects[p])
	case p == plan && f.expires && body["expireRecoveryPoints"] != true && r.URL.RawQuery != "expireRecoveryPoints=true":
		answer(409, map[string]any{"error": map[string]any{"code": "recovery_points_expire", "message": "This makes 12 recovery points expire sooner, the first on 2027-01-03. Confirm to go on.", "recoveryPoints": 12, "firstExpiresAt": "2027-01-01T00:00:00.000Z"}})
	case r.Method == "PATCH":
		change()
		if f.lose {
			panic(http.ErrAbortHandler)
		}
		answer(200, f.objects[p])
	case r.Method == "DELETE" && p == vault && f.locked:
		f.deletes++
		refuse(409, "vault_protected", "The vault holds recovery points nobody can delete until 2027-01-01.")
	case r.Method == "DELETE":
		f.deletes++
		delete(f.objects, p)
		if p == vault {
			accept()
			return
		}
		w.WriteHeader(204)
	}
}

func start(t *testing.T) (*fakeAPI, string) {
	t.Helper()
	t.Setenv("EZGHCLOUD_API_TOKEN", "t")
	t.Setenv("EZGHCLOUD_ORGANIZATION_ID", "org_test")
	t.Setenv("EZGHCLOUD_PREVIEW_BACKUPS", "1")
	f := &fakeAPI{objects: map[string]map[string]any{}, bodies: map[string][]map[string]any{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, fmt.Sprintf("provider \"ezghcloud\" {\n  endpoints = { backups = %[1]q, orgs = %[1]q }\n}\n", s.URL)
}

// last checks the last body sent to a route, and how many were.
func (f *fakeAPI) last(route string, n int, want string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		got := f.bodies[route]
		if len(got) != n {
			return fmt.Errorf("%s: %d calls, want %d: %v", route, len(got), n, got)
		}
		var w map[string]any
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			return err
		}
		if !reflect.DeepEqual(got[n-1], w) {
			return fmt.Errorf("%s sent %v, want %v", route, got[n-1], w)
		}
		return nil
	}
}

func protected(days string) string {
	return `resource "ezghcloud_backups_vault" "main" {
  project_id = "prj_test"
  name       = "main"
  ` + days + `
}
`
}

func TestBackupsServedOnlyInPreview(t *testing.T) {
	t.Setenv("EZGHCLOUD_PREVIEW_BACKUPS", "")
	if len(backups.Resources()) != 0 {
		t.Fatal("Backups resources are served without EZGHCLOUD_PREVIEW_BACKUPS=1")
	}
}

// With -refresh=false, a rename can be the first operation on state from before storage_tier.
// The plan must let the subsequent GET discover the tier, even when it is Economy.
func TestVaultLegacyStateWithoutRefresh(t *testing.T) {
	t.Setenv("EZGHCLOUD_PREVIEW_BACKUPS", "1")
	server, err := factories["ezghcloud"]()
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := server.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	const typ = "ezghcloud_backups_vault"
	view := func(name string) *tfprotov6.DynamicValue {
		return &tfprotov6.DynamicValue{JSON: []byte(fmt.Sprintf(`{"id":"%s","project_id":"prj_test","name":%q,"tags":{}}`, vaultID, name))}
	}
	plan, err := server.PlanResourceChange(t.Context(), &tfprotov6.PlanResourceChangeRequest{
		TypeName: typ, PriorState: view("main"), ProposedNewState: view("renamed"),
		Config: &tfprotov6.DynamicValue{JSON: []byte(`{"project_id":"prj_test","name":"renamed"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Diagnostics) > 0 || len(plan.RequiresReplace) > 0 {
		t.Fatalf("unexpected diagnostics or replacement: %v, %v", plan.Diagnostics, plan.RequiresReplace)
	}
	value, err := plan.PlannedState.Unmarshal(schemas.ResourceSchemas[typ].ValueType())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]tftypes.Value
	if err := value.As(&fields); err != nil || fields["storage_tier"].IsKnown() {
		t.Fatalf("expected the storage tier to be known after apply, got %s, error %v", fields["storage_tier"], err)
	}
}

// A protected vault's minimum retention goes up in place, never down or away, and a destroy the API
// refuses leaves the vault in state.
func TestAccProtectedVault(t *testing.T) {
	f, pb := start(t)
	const r = "ezghcloud_backups_vault.main"
	refused := regexp.MustCompile(`(?s)can't be shortened or removed.*at least 60\s+days`)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: pb + protected(""), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(r, "id", vaultID), resource.TestCheckNoResourceAttr(r, "minimum_retention_days"), resource.TestCheckNoResourceAttr(r, "s3"),
			resource.TestCheckResourceAttr(r, "storage_tier", "standard"),
			f.last("POST "+prefix+"vaults", 1, `{"name":"main","kind":"ezgh","tags":{}}`))},
		{Config: pb + protected(`storage_tier = "standard"`), PlanOnly: true},
		{PreConfig: func() { f.objects[vault]["storageTier"] = "standard" }, Config: pb + protected(""), PlanOnly: true},
		{Config: pb + protected("minimum_retention_days = 30"), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, plancheck.ResourceActionUpdate)}},
			Check: f.last("POST "+vault+"/protect", 1, `{"minimumRetentionDays":30}`)},
		{Config: pb + protected("minimum_retention_days = 60"), Check: f.last("POST "+vault+"/protect", 2, `{"minimumRetentionDays":60}`)},
		{Config: pb + protected("minimum_retention_days = 59"), PlanOnly: true, ExpectError: refused},
		{Config: pb + protected(""), PlanOnly: true, ExpectError: refused},
		{Config: pb + protected("minimum_retention_days = 60"), ResourceName: r, ImportState: true, ImportStateVerify: true, ImportStateId: "org_test/prj_test/" + vaultID, ImportStateVerifyIgnore: []string{"operation_id"}},
		{PreConfig: func() { f.locked = true }, Config: pb + protected("minimum_retention_days = 60"), Destroy: true, ExpectError: regexp.MustCompile(`(?s)is protected and wasn't destroyed.*nobody can\s+delete until 2027-01-01`)},
		// Still in state: the same configuration has nothing to do.
		{PreConfig: func() { f.locked = false }, Config: pb + protected("minimum_retention_days = 60"), PlanOnly: true},
	}, CheckDestroy: func(*terraform.State) error {
		if f.deletes != 2 || f.objects[vault] != nil || len(f.bodies["POST "+prefix+"vaults"]) != 1 {
			return fmt.Errorf("%d deletes, vault %v, creates %v", f.deletes, f.objects[vault], f.bodies["POST "+prefix+"vaults"])
		}
		return nil
	}})
}

func TestAccVaultStorageTier(t *testing.T) {
	f, pb := start(t)
	const r = "ezghcloud_backups_vault.main"
	standard := pb + protected("storage_tier = \"standard\"\n  minimum_retention_days = 30")
	economy := pb + protected(`storage_tier = "economy"`)
	omitted := pb + protected("")
	renamed := strings.Replace(omitted, `= "main"`, `= "renamed"`, 1)
	unknown := pb + protected(`storage_tier = terraform_data.tier.output`) + `resource "terraform_data" "tier" { input = "standard" }`
	unknownBucket := pb + protected(`storage_tier = "standard"
  s3 = terraform_data.bucket.output`) + `resource "terraform_data" "bucket" {
  input = { endpoint = "https://s3.example.com", region = "us-east-1", bucket = "acme", access_key_id = "AKIA1", secret_access_key = "hunter1" }
}`
	action := func(a plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, a)}}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: pb + protected(`storage_tier = ""`), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid storage_tier")},
		{Config: pb + protected(`storage_tier = "hdd"`), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid storage_tier")},
		{Config: standard, Check: f.last("POST "+prefix+"vaults", 1, `{"name":"main","kind":"ezgh","tags":{},"storageTier":"standard","minimumRetentionDays":30}`)},
		{Config: unknown, PlanOnly: true, ExpectError: regexp.MustCompile("Unknown storage tier")},
		{Config: unknownBucket, PlanOnly: true, ExpectError: regexp.MustCompile("Unknown vault destination")},
		// A different tier creates a new vault with its own protection window.
		{Config: economy, ConfigPlanChecks: action(plancheck.ResourceActionReplace), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(r, "storage_tier", "economy"),
			f.last("POST "+prefix+"vaults", 2, `{"name":"main","kind":"ezgh","tags":{},"storageTier":"economy"}`))},
		{Config: omitted, ConfigPlanChecks: action(plancheck.ResourceActionNoop)},
		{Config: renamed, ConfigPlanChecks: action(plancheck.ResourceActionUpdate), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(r, "storage_tier", "economy"), f.last("PATCH "+vault, 1, `{"name":"renamed"}`))},
		{Config: renamed, ResourceName: r, ImportState: true, ImportStateVerify: true, ImportStateId: "org_test/prj_test/" + vaultID, ImportStateVerifyIgnore: []string{"operation_id"}},
		// A stale server must never turn an Economy refresh into a plan to replace the vault.
		{PreConfig: func() { delete(f.objects[vault], "storageTier") }, Config: renamed, PlanOnly: true, ExpectError: regexp.MustCompile("(?i)storage tier")},
		{PreConfig: func() { f.objects[vault]["storageTier"] = "economy" }, Config: renamed, PlanOnly: true},
		{Config: strings.Replace(pb+bucket("offsite", "acme", "AKIA1", "hunter1", "1"), `"offsite" {`, `"main" {`, 1),
			ConfigPlanChecks: action(plancheck.ResourceActionReplace), Check: resource.TestCheckNoResourceAttr(r, "storage_tier")},
	}})
}

func TestAccEconomyUnavailable(t *testing.T) {
	f, pb := start(t)
	f.noEconomy = true
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: pb + protected(`storage_tier = "economy"`), ExpectError: regexp.MustCompile("storage_tier_unavailable")},
	}})
	if f.objects[vault] != nil || len(f.bodies["POST "+prefix+"vaults"]) != 1 {
		t.Fatal("unavailable Economy must fail without falling back to Standard")
	}
}

func bucket(name, bucket, key, secret, version string) string {
	return fmt.Sprintf(`resource "ezghcloud_backups_vault" "offsite" {
  project_id = "prj_test"
  name       = %q
  s3 = {
    endpoint                  = "https://s3.example.com"
    region                    = "us-east-1"
    bucket                    = %q
    access_key_id             = %q
    secret_access_key         = %q
    secret_access_key_version = %s
  }
}
`, name, bucket, key, secret, version)
}

// An s3 vault's secret key is sent when it's created and when its access key or version changes, and
// is in neither the plan nor the state.
func TestAccS3Vault(t *testing.T) {
	f, pb := start(t)
	const r = "ezghcloud_backups_vault.offsite"
	noSecret := func(s *terraform.State) error {
		if text := s.String(); strings.Contains(text, "hunter") || !strings.Contains(text, "AKIA") {
			return fmt.Errorf("state: %s", text)
		}
		return nil
	}
	action := func(a plancheck.ResourceActionType) resource.ConfigPlanChecks {
		return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, a)}}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: pb + strings.Replace(bucket("offsite", "acme", "AKIA1", "hunter1", "1"), "s3 = {", "minimum_retention_days = 3\n  s3 = {", 1), PlanOnly: true, ExpectError: regexp.MustCompile("Only a vault in EZGH Object Storage can be protected")},
		{Config: pb + strings.Replace(bucket("offsite", "acme", "AKIA1", "hunter1", "1"), "s3 = {", "storage_tier = \"standard\"\n  s3 = {", 1), PlanOnly: true, ExpectError: regexp.MustCompile("storage_tier.*s3")},
		{Config: pb + strings.Replace(bucket("offsite", "acme", "AKIA1", "hunter1", "1"), "s3 = {", "storage_tier = \"economy\"\n  s3 = {", 1), PlanOnly: true, ExpectError: regexp.MustCompile("storage_tier.*s3")},
		{Config: pb + bucket("offsite", "acme", "AKIA1", "hunter1", "1"), Check: resource.ComposeAggregateTestCheckFunc(noSecret, resource.TestCheckNoResourceAttr(r, "s3.secret_access_key"),
			resource.TestCheckNoResourceAttr(r, "storage_tier"),
			f.last("POST "+prefix+"vaults", 1, `{"name":"offsite","kind":"s3","tags":{},"s3":{"endpoint":"https://s3.example.com","region":"us-east-1","bucket":"acme","accessKeyId":"AKIA1","secretAccessKey":"hunter1"}}`))},
		{Config: pb + bucket("renamed", "acme", "AKIA1", "hunter1", "1"), ConfigPlanChecks: action(plancheck.ResourceActionUpdate), Check: f.last("PATCH "+vault, 1, `{"name":"renamed"}`)},
		{Config: pb + bucket("renamed", "acme", "AKIA1", "hunter2", "2"), ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(noSecret, f.last("PATCH "+vault, 2, `{"s3":{"accessKeyId":"AKIA1","secretAccessKey":"hunter2"}}`))},
		{Config: pb + bucket("renamed", "acme", "AKIA3", "hunter3", "2"), ConfigPlanChecks: action(plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(noSecret, f.last("PATCH "+vault, 3, `{"s3":{"accessKeyId":"AKIA3","secretAccessKey":"hunter3"}}`))},
		{Config: pb + bucket("renamed", "acme", "AKIA3", "hunter3", "2"), ResourceName: r, ImportState: true, ImportStateVerify: true, ImportStateId: "org_test/prj_test/" + vaultID,
			ImportStateVerifyIgnore: []string{"operation_id", "s3.secret_access_key_version"}},
		{Config: pb + bucket("renamed", "other", "AKIA3", "hunter3", "2"), ConfigPlanChecks: action(plancheck.ResourceActionReplace)},
		{Config: pb + strings.Replace(protected(""), `"main" {`, `"offsite" {`, 1), ConfigPlanChecks: action(plancheck.ResourceActionReplace)},
	}})
}

// keep_data is for a vault in the customer's bucket, changes nothing there, and is sent when it's destroyed.
func TestAccVaultKeepData(t *testing.T) {
	f, pb := start(t)
	keeping := strings.Replace(bucket("offsite", "acme", "AKIA1", "hunter1", "1"), "s3 = {", "keep_data = true\n  s3 = {", 1)
	sent := func(want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if f.query != want || len(f.bodies["PATCH "+vault]) != 0 {
				return fmt.Errorf("DELETE ?%s, want ?%s; patches %v", f.query, want, f.bodies["PATCH "+vault])
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, CheckDestroy: sent("keepData=true"), Steps: []resource.TestStep{
		{Config: pb + strings.Replace(protected(""), `= "main"`, "= \"main\"\n  keep_data = true", 1), PlanOnly: true, ExpectError: regexp.MustCompile("Only a vault in your own bucket can keep its data")},
		{Config: pb + bucket("offsite", "acme", "AKIA1", "hunter1", "1")},
		{Config: pb + keeping, Check: sent("")},
	}})
}

// A bucket that can't be reached creates nothing and says why. A vault that fails later stays known to
// Terraform, and destroying it waits for the operation the API says it's busy with.
func TestAccVaultCreateFails(t *testing.T) {
	f, pb := start(t)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{PreConfig: func() { f.unreachable = true }, Config: pb + bucket("offsite", "acme", "AKIA1", "hunter1", "1"), ExpectError: regexp.MustCompile("The bucket refused the key")},
		{PreConfig: func() { f.failOp = true }, Config: pb + bucket("offsite", "acme", "AKIA1", "hunter1", "1"), ExpectError: regexp.MustCompile("Something broke")},
		{PreConfig: func() { f.busy = "op-1" }, Config: pb + bucket("offsite", "acme", "AKIA1", "hunter1", "1"), Check: func(*terraform.State) error {
			if f.deletes != 1 || f.busy != "" {
				return fmt.Errorf("the failed vault was deleted %d times, want 1; busy with %q", f.deletes, f.busy)
			}
			return nil
		}},
	}})
}

// A change that was carried out succeeds even when no answer ever came.
func TestAccChangesWithoutAnAnswer(t *testing.T) {
	f, pb := start(t)
	config := func(name, days string) string {
		return pb + strings.Replace(protected(""), `= "main"`, `= "`+name+`"`, 1) + planConfig(vaultID, "resource_ids = [\"vol_a\"]\nschedule = { cron = \"0 3 * * *\" }\nretention = { days = "+days+" }")
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config("main", "7")},
		{PreConfig: func() { f.lose = true }, Config: config("renamed", "14"), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("ezghcloud_backups_vault.main", "name", "renamed"), resource.TestCheckResourceAttr("ezghcloud_backups_plan.nightly", "retention.days", "14"))},
	}})
}

// A change that makes recovery points expire sooner, and a destroy, need expire_recovery_points.
func TestAccPlanExpiresRecoveryPoints(t *testing.T) {
	f, pb := start(t)
	config := func(days, more string) string {
		return pb + planConfig(vaultID, "resource_ids = [\"vol_a\"]\nschedule = { cron = \"0 3 * * *\" }\nretention = { days = "+days+" }\n"+more)
	}
	refused := regexp.MustCompile(`(?s)This makes 12 recovery\s+points\s+expire\s+sooner.*expire_recovery_points\s+=\s+true`)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: config("7", "")},
		{PreConfig: func() { f.expires = true }, Config: config("3", ""), ExpectError: refused},
		{Config: config("7", ""), Destroy: true, ExpectError: refused},
		{Config: config("3", "expire_recovery_points = true"), Check: f.last("PATCH "+plan, 2, `{"retention":{"days":3,"weeks":0,"months":0,"years":0},"expireRecoveryPoints":true}`)},
	}})
}

func planConfig(vaultRef, more string) string {
	return `resource "ezghcloud_backups_plan" "nightly" {
  project_id = "prj_test"
  name       = "nightly"
  vault_id   = "` + vaultRef + `"
` + more + `
}
`
}

func TestAccPlan(t *testing.T) {
	f, pb := start(t)
	const r = "ezghcloud_backups_plan.nightly"
	const named = `resource_ids = ["vol_b", "vol_a"]
  schedule  = { cron = "0 3 * * *" }
  retention = { days = 14 }`
	const all = `resource_types = ["blockstore.volume"]
  resource_tags = { env = "prod" }
  schedule  = { cron = "0 3 * * *", time_zone = "Europe/Paris" }
  retention = { days = 7, months = 12 }
  continuous_window_days = 7
  restore_test = { cron = "0 5 * * 0" }`
	const off = `resource_types = ["blockstore.volume"]
  schedule  = { cron = "0 3 * * *", time_zone = "Europe/Paris" }
  retention = { days = 7, months = 12 }`
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: pb + planConfig(vaultID, "resource_ids = [\"vol_a\"]\nresource_types = [\"blockstore.volume\"]\nschedule = { cron = \"0 3 * * *\" }\nretention = { days = 1 }"), PlanOnly: true, ExpectError: regexp.MustCompile("not both")},
		{Config: pb + planConfig(vaultID, "schedule = { cron = \"0 3 * * *\" }\nretention = { days = 1 }"), PlanOnly: true, ExpectError: regexp.MustCompile("Nothing to back up")},
		{Config: pb + planConfig(vaultID, named), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(r, "id", planID), resource.TestCheckResourceAttr(r, "schedule.time_zone", "UTC"), resource.TestCheckResourceAttr(r, "status", "active"),
			f.last("POST "+prefix+"plans", 1, `{"name":"nightly","tags":{},"vaultId":"`+vaultID+`","selection":{"resources":["vol_a","vol_b"]},"schedule":{"cron":"0 3 * * *","timeZone":"UTC"},"retention":{"days":14,"weeks":0,"months":0,"years":0},"continuous":null,"restoreTest":null}`))},
		{Config: pb + planConfig(vaultID, all), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, plancheck.ResourceActionUpdate)}},
			Check: f.last("PATCH "+plan, 1, `{"selection":{"all":{"types":["blockstore.volume"],"tags":{"env":"prod"}}},"schedule":{"cron":"0 3 * * *","timeZone":"Europe/Paris"},"retention":{"days":7,"weeks":0,"months":12,"years":0},"continuous":{"windowDays":7},"restoreTest":{"cron":"0 5 * * 0","timeZone":"UTC"}}`)},
		{Config: pb + planConfig(vaultID, all), ResourceName: r, ImportState: true, ImportStateVerify: true, ImportStateId: "org_test/prj_test/" + planID},
		// Removing the optional settings turns them off.
		{Config: pb + planConfig(vaultID, off), Check: f.last("PATCH "+plan, 2, `{"selection":{"all":{"types":["blockstore.volume"],"tags":{}}},"continuous":null,"restoreTest":null}`)},
		{Config: pb + planConfig("bkv_wwwwwwwwwwww", off), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, plancheck.ResourceActionReplace)}}},
		// One deleted outside Terraform is created again.
		{PreConfig: func() { delete(f.objects, plan) }, Config: pb + planConfig("bkv_wwwwwwwwwwww", off), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(r, plancheck.ResourceActionCreate)}}},
	}})
}
