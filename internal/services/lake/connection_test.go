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

const (
	connectionResource = "ezghcloud_lake_pipeline_connection.drops"
	connectionConfig   = `
resource "ezghcloud_lake_pipeline_connection" "drops" {
  project_id = "prj_222222222222"
  name = "order-drops"
  producer = "objects"
  resource_id = "bkt_444444444444"
  selector = "orders/inbox/"
  start = "existingAndFuture"
  format = "jsonLines"
  required_fields = {order_id = "long", amount = "decimal(18,2)"}
}

data "ezghcloud_lake_pipeline_connection" "drops" {
  project_id = "prj_222222222222"
  id = ezghcloud_lake_pipeline_connection.drops.id
}
`
)

func connectionRoute(api *previewAPI, want object) func(http.ResponseWriter, *http.Request, []byte) bool {
	var live object
	return func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		switch r.Method + " " + r.URL.Path {
		case "POST " + root + "/pipeline-connections":
			var body object
			if json.Unmarshal(raw, &body) != nil || !reflect.DeepEqual(body, want) || live != nil {
				return false
			}
			live = publicItem(connectionID, body["name"].(string), "active")
			live["producer"], live["resourceId"] = body["producer"], body["resourceId"]
			live["subscriptionCount"], live["reservedBytes"], live["backlogBytes"] = 0, "18446744073709551617", "0"
			live["oldestAt"], live["blockingCode"] = nil, nil
			api.accept(w, connectionID, "pipelineConnection", "CreatePipelineConnection")
		case "GET " + connectionPath:
			if live == nil {
				writeAPI(w, 404, object{"error": object{"code": "not_found", "message": "gone"}})
				return true
			}
			writeAPI(w, 200, live)
		case "POST " + connectionPath + "/renew":
			if string(raw) != "{}" || live == nil {
				return false
			}
			api.accept(w, connectionID, "pipelineConnection", "RenewPipelineConnection")
		case "DELETE " + connectionPath:
			if live == nil {
				return false
			}
			live = nil
			api.accept(w, connectionID, "pipelineConnection", "DeletePipelineConnection")
		default:
			return false
		}
		return true
	}
}

func dropsRequest() object {
	return object{"name": "order-drops", "producer": "objects", "resourceId": customerID,
		"selector": "orders/inbox/", "start": "existingAndFuture", "format": "jsonLines", "requiredFields": object{"order_id": "long", "amount": "decimal(18,2)"}}
}

func TestAccLakePipelineConnection(t *testing.T) {
	t.Parallel()
	f := new(previewAPI)
	f.route = connectionRoute(f, dropsRequest())
	cfg := previewServer(t, f) + connectionConfig
	renew := strings.Replace(cfg, `name = "order-drops"`, "name = \"order-drops\"\n  renewal_generation = 1", 1)
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: strings.Replace(cfg, `format = "jsonLines"`, `options = {password = "denied"}`, 1), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid pipeline connection")},
		{Config: strings.Replace(cfg, customerID, projectUUID, 1), PlanOnly: true, ExpectError: regexp.MustCompile("bkt_")},
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(connectionResource, "id", connectionID),
			resource.TestCheckResourceAttr(connectionResource, "selector", "orders/inbox/"),
			resource.TestCheckResourceAttr("data."+connectionResource, "reserved_bytes", "18446744073709551617"),
			resource.TestCheckResourceAttr("data."+connectionResource, "producer", "objects"))},
		{Config: cfg, ConfigPlanChecks: empty},
		{Config: cfg, ResourceName: connectionResource, ImportState: true, ImportStateId: org + "/" + project + "/" + connectionID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"selector", "start", "format", "required_fields", "operation_id"}},
		{Config: strings.Replace(cfg, "orders/inbox/", "orders/wider/", 1), PlanOnly: true, ExpectError: regexp.MustCompile("immutable")},
		{Config: renew, Check: resource.TestCheckResourceAttr(connectionResource, "renewal_generation", "1")},
		{Config: renew, ConfigPlanChecks: empty},
		{Config: cfg, PlanOnly: true, ExpectError: regexp.MustCompile("renewal_generation")},
	}})
	f.Lock()
	defer f.Unlock()
	want := []string{"POST " + root + "/pipeline-connections", "POST " + connectionPath + "/renew", "DELETE " + connectionPath}
	if !reflect.DeepEqual(f.changes, want) {
		t.Fatalf("unexpected changes: %v", f.changes)
	}
}

func TestAccLakePipelineSources(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, producer, id, selector, start, format, options string
		want                                                 object
	}{
		{"csv", "objects", customerID, "orders/inbox/", "futureOnly", "csv", `{delimiter = ",", header="true", null=""}`, object{"delimiter": ",", "header": "true", "null": ""}},
		{"database", "databases", "dbi_555555555555", "shop.public.customers", "snapshotAndChanges", "", `{user="reporter",key="order_id"}`, object{"user": "reporter", "key": "order_id"}},
		{"kafka", "hostedqueues", "hqc_666666666666", "order-events", "earliestRetained", "json", `{newPartitions="earliestRetained",tombstones="block"}`, object{"newPartitions": "earliestRetained", "tombstones": "block"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := new(previewAPI)
			want := dropsRequest()
			want["producer"], want["resourceId"], want["selector"], want["start"], want["options"] = tc.producer, tc.id, tc.selector, tc.start, tc.want
			options := "options = " + tc.options
			if tc.format != "" {
				options += "\n  format = \"" + tc.format + "\""
				want["format"] = tc.format
			} else {
				delete(want, "format")
			}
			cfg := strings.NewReplacer("objects", tc.producer, customerID, tc.id, "orders/inbox/", tc.selector, "existingAndFuture", tc.start, `format = "jsonLines"`, options).Replace(connectionConfig)
			f.route = connectionRoute(f, want)
			cfg = previewServer(t, f) + cfg
			resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
				{Config: strings.Replace(cfg, tc.options, `{accessToken="refuse"}`, 1), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid pipeline connection")},
				{Config: cfg, Check: resource.TestCheckResourceAttr(connectionResource, "resource_id", tc.id)},
			}})
		})
	}
}

func TestOpenTofuLakeConnectionImport(t *testing.T) {
	cli := newTofu(t)
	api := new(previewAPI)
	api.route = connectionRoute(api, dropsRequest())
	cfg := previewServer(t, api) + connectionConfig
	cli.write(t, cfg)
	cli.run(t, "apply", "-auto-approve", "-input=false")
	cli.run(t, "state", "rm", connectionResource)
	// A connection GET never returns the source scope. Import by public
	// identity and prove it will not be renewed, replaced or re-created.
	metadataOnly := cfg[:strings.Index(cfg, "  selector =")] + cfg[strings.Index(cfg, "}\n\ndata "):]
	cli.write(t, metadataOnly)
	cli.run(t, "import", "-input=false", connectionResource, org+"/"+project+"/"+connectionID)
	cli.run(t, "plan", "-detailed-exitcode", "-input=false")
	if strings.Contains(cli.run(t, "state", "pull"), "orders/inbox/") {
		t.Fatal("explicit private selector recovered during import")
	}
	cli.run(t, "destroy", "-auto-approve", "-input=false")
	api.Lock()
	defer api.Unlock()
	if !reflect.DeepEqual(api.changes, []string{"POST " + root + "/pipeline-connections", "DELETE " + connectionPath}) {
		t.Fatalf("import changed the source: %v", api.changes)
	}
}

func TestAccLakeConnectionScopeDrift(t *testing.T) {
	t.Parallel()
	api := new(previewAPI)
	original := connectionRoute(api, dropsRequest())
	changed := false
	api.route = func(w http.ResponseWriter, r *http.Request, raw []byte) bool {
		if changed && r.Method == "GET" && r.URL.Path == connectionPath {
			live := publicItem(connectionID, "order-drops", "active")
			live["producer"], live["resourceId"] = "objects", "bkt_another12345"
			live["subscriptionCount"], live["reservedBytes"], live["backlogBytes"] = 0, "0", "0"
			writeAPI(w, 200, live)
			return true
		}
		return original(w, r, raw)
	}
	cfg := previewServer(t, api) + connectionConfig
	setChanged := func(b bool) func() { return func() { api.Lock(); defer api.Unlock(); changed = b } }
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: cfg, Check: resource.TestCheckResourceAttr("data."+connectionResource, "created_at", created)},
		{Config: cfg, PreConfig: setChanged(true), PlanOnly: true, ExpectError: regexp.MustCompile("identity changed")},
		{Config: cfg, PreConfig: setChanged(false), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
}

func TestOpenTofuLakeRenewalFences(t *testing.T) {
	cli := newTofu(t)
	f := new(previewAPI)
	defaultRoute := connectionRoute(f, dropsRequest())
	changed, fail := false, false
	f.route = func(w http.ResponseWriter, r *http.Request, b []byte) bool {
		if r.Method == "GET" && r.URL.Path == connectionPath && changed {
			v := publicItem(connectionID, "order-drops", "active")
			v["updatedAt"] = "2026-12-18T12:30:00.000Z"
			v["producer"], v["resourceId"] = "objects", customerID
			v["subscriptionCount"], v["reservedBytes"], v["backlogBytes"] = 0, "0", "0"
			v["oldestAt"], v["blockingCode"] = nil, nil
			writeAPI(w, 200, v)
			return true
		}
		ok := defaultRoute(w, r, b)
		if ok && fail && r.Method == "POST" && r.URL.Path == connectionPath+"/renew" {
			op := f.ops[w.Header().Get("Location")]
			op["status"], op["error"] = "failed", object{"code": "source_changed", "message": "sensitive SQL"}
		}
		return ok
	}
	base := previewServer(t, f) + connectionConfig
	cli.write(t, base)
	cli.run(t, "apply", "-auto-approve")
	cli.write(t, strings.Replace(base, "  start =", "  renewal_generation = 1\n  start =", 1))
	cli.run(t, "plan", "-out=renew.tfplan")
	f.Lock()
	changed = true
	f.Unlock()
	cli.refuses(t, "connection changed", "apply", "-no-color", "renew.tfplan")
	f.Lock()
	fail = true
	f.Unlock()
	cli.refuses(t, "source_changed", "apply", "-no-color", "-auto-approve")
	if s := cli.run(t, "state", "show", "-no-color", connectionResource); !regexp.MustCompile(`renewal_generation\s*=\s*0`).MatchString(s) {
		t.Fatal("failed operation consumed the requested grant renewal")
	}
	f.Lock()
	fail = false
	f.Unlock()
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	cli.run(t, "plan", "-destroy", "-out=delete.tfplan")
	f.Lock()
	changed = false
	f.Unlock()
	cli.refuses(t, "connection changed", "apply", "-no-color", "delete.tfplan")
	cli.run(t, "destroy", "-auto-approve")
	f.Lock()
	defer f.Unlock()
	want := []string{"POST " + root + "/pipeline-connections", "POST " + connectionPath + "/renew", "POST " + connectionPath + "/renew", "DELETE " + connectionPath}
	if !reflect.DeepEqual(f.changes, want) {
		t.Fatalf("unexpected changes %v", f.changes)
	}
}
