package lake_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// Exercise both services through the same preview-enabled provider. A
// profile may reference a Secret, but the provider never contacts Secrets,
// opens a SQL connection, changes a Warehouse user or updates a pipeline.
const (
	whID            = "whs_b2c3d4e5f6g7"
	profileID       = "wep_c3d4e5f6g7h8"
	profileUUID     = "019c4d97-0c33-71de-8f8a-00cdeedf4077"
	profilesPath    = root + "/warehouses/" + whID + "/execution-profiles"
	profilePath     = profilesPath + "/" + profileID
	profileResource = "ezghcloud_warehouse_execution_profile.sales"
	profileImport   = org + "/" + project + "/" + whID + "/" + profileID
	profileConfig   = `
resource "ezghcloud_warehouse_execution_profile" "sales" {
  project_id = "prj_222222222222"
  warehouse_id = "whs_b2c3d4e5f6g7"
  name = "daily_sales"
  user = "analyst"
  secret_id = "sec_123456789abc"
  secret_version = 1
  secret_field = "password"
  connections = [{name = "shop", tables = ["orders", "customers"]}]
  objects = [{database = "analytics", table = "regions"}]
  transfer_consent = true
  staging_enabled = true
}
`
	profileLookup = `
data "ezghcloud_warehouse_execution_profile" "sales" {
  project_id = "prj_222222222222"
  warehouse_id = "whs_b2c3d4e5f6g7"
  id = ezghcloud_warehouse_execution_profile.sales.id
  depends_on = [ezghcloud_warehouse_execution_profile.sales]
}
`
)

type profileFixture struct {
	previewAPI
	live                  object
	want                  object
	inUse, refuse, hidden bool
	failOperation         bool
}

func newProfile(t *testing.T) (*profileFixture, string) {
	f := &profileFixture{want: object{
		"name": "daily_sales", "user": "analyst", "secretId": "sec_123456789abc", "secretVersion": float64(1), "secretField": "password",
		"connections":     []any{object{"name": "shop", "tables": []any{"customers", "orders"}}},
		"objects":         []any{object{"database": "analytics", "table": "regions"}},
		"transferConsent": true, "stagingEnabled": true,
	}}
	f.route = f.handleProfile
	return f, previewServer(t, &f.previewAPI)
}

func (f *profileFixture) handleProfile(w http.ResponseWriter, r *http.Request, raw []byte) bool {
	var body object
	if r.Method == "POST" && json.Unmarshal(raw, &body) != nil {
		return false
	}
	switch r.Method + " " + r.URL.Path {
	case "POST " + profilesPath:
		if f.live != nil || !reflect.DeepEqual(body, f.want) {
			return false
		}
		f.live = publicItem(profileID, "daily_sales", "available")
		f.live["warehouseId"], f.live["id"], f.live["projectId"], f.live["organizationId"] = whID, profileUUID, projectUUID, orgUUID
		f.live["revision"], f.live["failure"] = 1, nil
		for k, v := range body {
			f.live[k] = v
		}
		f.accept(w, profileID, "executionProfile", "CreateExecutionProfile")
	case "GET " + profilePath:
		if f.live == nil || f.hidden {
			writeAPI(w, 404, object{"error": object{"code": "not_found", "message": "gone"}})
			return true
		}
		writeAPI(w, 200, f.live)
	case "GET " + root + "/warehouses/" + whID:
		writeAPI(w, 200, publicItem(whID, "reporting", "available"))
	case "GET " + profilesPath:
		if f.hidden {
			writeAPI(w, 404, object{"error": object{"code": "not_found", "message": "disabled"}})
			return true
		}
		writeAPI(w, 200, object{"executionProfiles": []object{}, "nextCursor": nil})
	case "POST " + profilePath + "/rotate":
		if f.live == nil || !reflect.DeepEqual(body, object{"secretId": "sec_123456789abc", "secretVersion": float64(2), "secretField": "password"}) {
			return false
		}
		if f.refuse {
			writeAPI(w, 409, object{"error": object{"code": "credential_mismatch", "message": "sensitive SQL"}})
			return true
		}
		if f.failOperation {
			f.accept(w, profileID, "executionProfile", "RotateExecutionProfile")
			op := f.ops[w.Header().Get("Location")]
			op["status"] = "failed"
			op["error"] = object{"code": "dependency_changed", "message": "sensitive SQL"}
			return true
		}
		for k, v := range body {
			f.live[k] = v
		}
		f.live["revision"] = f.live["revision"].(int) + 1
		f.live["failure"] = nil
		f.accept(w, profileID, "executionProfile", "RotateExecutionProfile")
	case "DELETE " + profilePath:
		if f.live == nil {
			return false
		}
		if f.inUse {
			writeAPI(w, 409, object{"error": object{"code": "profile_in_use", "message": "sensitive SQL"}})
			return true
		}
		f.live = nil
		f.accept(w, profileID, "executionProfile", "DeleteExecutionProfile")
	default:
		return false
	}
	return true
}

func TestAccWarehouseExecutionProfile(t *testing.T) {
	f, base := newProfile(t)
	first := base + profileConfig + profileLookup
	next := strings.Replace(first, "secret_version = 1", "secret_version = 2", 1)
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	steps := []resource.TestStep{}
	for _, bad := range [][2]string{
		{"daily_sales", "ezgh_reserved"}, {"analyst", "ezgh_admin"}, {"customers", "*"}, {"analytics", "system"},
		{"sec_123456789abc", profileUUID}, {"secret_version = 1", "secret_version = 2147483648"},
		{"password", "user*"}, {"transfer_consent = true", "transfer_consent = false"},
		{`tables = ["orders", "customers"]`, "tables = []"},
		{`name = "shop"`, `name = "shop"` + `, tables = ["customers"]}, {name = "shop"`},
	} {
		steps = append(steps, resource.TestStep{Config: strings.Replace(first, bad[0], bad[1], 1), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid execution profile")})
	}
	steps = append(steps,
		resource.TestStep{Config: first, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(profileResource, "id", profileID),
			resource.TestCheckResourceAttr(profileResource, "status", "available"),
			resource.TestCheckResourceAttr(profileResource, "revision", "1"),
			resource.TestCheckResourceAttrSet(profileResource, "operation_id"),
			resource.TestCheckResourceAttr("data."+profileResource, "revision", "1"),
			resource.TestCheckNoResourceAttr("data."+profileResource, "secret_id"),
			resource.TestCheckNoResourceAttr("data."+profileResource, "user"),
		)},
		resource.TestStep{Config: strings.Replace(first, `"orders", "customers"`, `"customers", "orders"`, 1), ConfigPlanChecks: empty},
		resource.TestStep{Config: strings.Replace(first, "customers", "other", 1), PlanOnly: true, ExpectError: regexp.MustCompile("scope is immutable")},
		resource.TestStep{Config: strings.Replace(first, "analyst", "writer", 1), PlanOnly: true, ExpectError: regexp.MustCompile("scope is immutable")},
		resource.TestStep{Config: next, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(profileResource, "revision", "2"),
			resource.TestCheckResourceAttr("data."+profileResource, "revision", "2"),
			resource.TestCheckResourceAttr(profileResource, "secret_version", "2"),
		)},
		resource.TestStep{Config: next, ConfigPlanChecks: empty},
		resource.TestStep{ResourceName: profileResource, ImportState: true, ImportStateId: profileImport, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		resource.TestStep{Config: next, ConfigPlanChecks: empty},
	)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: steps})
	f.Lock()
	defer f.Unlock()
	if f.live != nil || !reflect.DeepEqual(f.changes, []string{"POST " + profilesPath, "POST " + profilePath + "/rotate", "DELETE " + profilePath}) {
		t.Fatalf("unexpected profile lifecycle %v", f.changes)
	}
}

func TestOpenTofuWarehouseProfileFences(t *testing.T) {
	cli := newTofu(t)
	f, base := newProfile(t)
	config := base + profileConfig
	changed := strings.Replace(config, "secret_version = 1", "secret_version = 2", 1)
	change := func(fn func()) { f.Lock(); defer f.Unlock(); fn() }
	cli.write(t, config)
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	cli.run(t, "state", "rm", profileResource)
	cli.run(t, "import", profileResource, profileImport)
	cli.run(t, "plan", "-detailed-exitcode")
	cli.write(t, changed)
	cli.run(t, "plan", "-out=rotate.tfplan")
	change(func() { f.live["revision"] = 2 })
	cli.refuses(t, "profile changed", "apply", "-no-color", "rotate.tfplan")
	change(func() { f.refuse = true })
	cli.refuses(t, "credential_mismatch", "apply", "-no-color", "-auto-approve")
	change(func() { f.refuse = false })
	cli.run(t, "apply", "-auto-approve")
	change(func() { f.hidden = true })
	cli.refuses(t, "cannot confirm", "plan", "-no-color")
	change(func() {
		f.hidden = false
		f.live["failure"] = object{"code": "dependency_changed", "message": "sensitive SQL"}
	})
	cli.run(t, "apply", "-refresh-only", "-auto-approve")
	if strings.Contains(cli.run(t, "state", "pull"), "sensitive SQL") {
		t.Fatal("saved a private error message")
	}
	change(func() { f.inUse = true })
	cli.refuses(t, "profile_in_use", "destroy", "-auto-approve", "-no-color")
	change(func() { f.inUse = false })
	cli.run(t, "destroy", "-auto-approve")
	f.Lock()
	defer f.Unlock()
	if f.live != nil || !reflect.DeepEqual(f.changes, []string{"POST " + profilesPath, "POST " + profilePath + "/rotate", "POST " + profilePath + "/rotate", "DELETE " + profilePath, "DELETE " + profilePath}) {
		t.Fatalf("unexpected attempts %v", f.changes)
	}
}

func TestOpenTofuWarehouseProfileRecovery(t *testing.T) {
	cli := newTofu(t)
	f, base := newProfile(t)
	change := func(fn func()) { f.Lock(); defer f.Unlock(); fn() }
	change(func() {
		f.want["connections"], f.want["objects"] = []any{}, []any{}
	})
	first := base + regexp.MustCompile("(?m)^  (connections|objects) = .*\n").ReplaceAllString(profileConfig, "")
	cli.write(t, first)
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	next := strings.Replace(first, "secret_version = 1", "secret_version = 2", 1)
	cli.write(t, next)
	change(func() { f.failOperation = true })
	cli.refuses(t, "dependency_changed", "apply", "-auto-approve", "-no-color")
	s := cli.run(t, "state", "pull")
	var saved struct {
		Resources []struct{ Instances []struct{ Attributes object } }
	}
	if strings.Contains(s, "sensitive SQL") || json.Unmarshal([]byte(s), &saved) != nil || len(saved.Resources) != 1 || len(saved.Resources[0].Instances) != 1 {
		t.Fatal("expected one profile and no private errors in state")
	}
	row := saved.Resources[0].Instances[0].Attributes
	if row["id"] != profileID || row["secret_version"] != float64(1) {
		t.Fatalf("lost the verified profile reference, version = %v", row["secret_version"])
	}
	change(func() { f.failOperation = false; f.live["id"] = projectUUID })
	cli.refuses(t, "unexpected execution profile", "plan", "-no-color")
	change(func() { f.live["id"] = profileUUID })
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	// A confirmed disappearance is different from a disabled collection.
	change(func() { f.live = nil })
	cli.run(t, "apply", "-refresh-only", "-auto-approve")
	if s := cli.run(t, "state", "pull"); strings.Contains(s, profileID) {
		t.Fatal("confirmed missing profile was retained")
	}
	f.Lock()
	defer f.Unlock()
	if !reflect.DeepEqual(f.changes, []string{"POST " + profilesPath, "POST " + profilePath + "/rotate", "POST " + profilePath + "/rotate"}) {
		t.Fatalf("unexpected recovery attempts %v", f.changes)
	}
}
