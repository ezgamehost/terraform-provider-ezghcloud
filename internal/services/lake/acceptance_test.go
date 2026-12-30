package lake_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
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

const (
	org         = "org_111111111111"
	project     = "prj_222222222222"
	orgUUID     = "019c4d97-0c33-71de-8f8a-d0df31a555aa"
	projectUUID = "019c4d97-0c33-71de-8f8a-d0df31a555bb"
	bucketID    = "tbk_333333333333"
	customerID  = "bkt_444444444444"
	namespaceID = "lns_555555555555"
	tableID     = "ltb_666666666666"
	root        = "/v1/organizations/" + org + "/projects/" + project
	bucket      = root + "/table-buckets/" + bucketID
	namespace   = root + "/namespaces/" + namespaceID
	table       = root + "/tables/" + tableID
)

var factories = map[string]func() (tfprotov6.ProviderServer, error){"ezghcloud": providerserver.NewProtocol6WithError(provider.New("test")())}

type object = map[string]any

// The public API accepts slugs in the request path, returns slugs for catalog
// objects and UUIDs in operations. No call to Object Storage belongs here.
type fixture struct {
	sync.Mutex
	objects              map[string]object
	mutations            []string
	count                int
	refusePolicyOnce     bool
	formatVersion        int
	upgradeOnMaintenance bool
	writePolicy          object
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	p := r.URL.EscapedPath()
	write := func(status int, data any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if data != nil {
			_ = json.NewEncoder(w).Encode(data)
		}
	}
	bad := func() {
		write(400, object{"error": object{"code": "invalid_request", "message": "Wrong request shape"}})
	}
	var body object
	if r.Method != "GET" {
		if r.Header.Get("Idempotency-Key") == "" {
			bad()
			return
		}
		if r.Method != "DELETE" && json.NewDecoder(r.Body).Decode(&body) != nil {
			bad()
			return
		}
		f.mutations = append(f.mutations, r.Method+" "+strings.TrimPrefix(p, root))
	}
	create := func(id string) object {
		o := object{"id": id, "slug": id, "resourceName": "ezgh:us-west-1:" + org + ":" + project + ":" + id, "name": body["name"], "region": "us-west-1", "status": "active", "organizationId": org, "projectId": project}
		f.objects[p+"/"+id] = o
		return o
	}
	accepted := func(o object, kind, event string) {
		f.count++
		id := fmt.Sprintf("019c4d97-0c33-71de-8f8a-%012d", f.count)
		location := "/v1/organizations/" + orgUUID + "/operations/" + id
		op := object{"id": id, "organizationId": orgUUID, "projectId": projectUUID, "status": "queued", "type": event, "target": object{"id": "019c4d97-0c33-71de-8f8a-00cdeedf4077", "type": kind, "resourceName": o["resourceName"]}}
		w.Header().Set("Location", location)
		w.Header().Set("Retry-After", "0")
		write(202, op)
		op["status"] = "succeeded"
		f.objects[location] = op
	}
	switch r.Method + " " + p {
	case "POST " + root + "/table-buckets":
		if body["region"] != "us-west-1" || (body["storageMode"] == "customer") != (body["bucketId"] == customerID) {
			bad()
			return
		}
		o := create(bucketID)
		o["storageMode"], o["bucketId"] = body["storageMode"], body["bucketId"]
		if body["storageMode"] == "customer" {
			o["bucketName"] = "events-file-bucket"
		}
		accepted(o, "TableBucket", "CreateTableBucket")
	case "POST " + root + "/namespaces":
		if f.objects[bucket] == nil || body["tableBucketId"] != bucketID {
			bad()
			return
		}
		o := create(namespaceID)
		o["tableBucketId"] = bucketID
		write(201, o)
	case "POST " + root + "/tables":
		want := 5
		if body["formatVersion"] != float64(f.formatVersion) {
			bad()
			return
		}
		if f.writePolicy != nil {
			want++
		}
		if f.objects[namespace] == nil || body["namespaceId"] != namespaceID || len(body) != want || (f.writePolicy != nil && !reflect.DeepEqual(body["writePolicy"], f.writePolicy)) {
			bad()
			return
		}
		cols, ok := body["columns"].([]any)
		partitions := []any{object{"column": "ts", "transform": "day"}}
		if body["name"] == "unpartitioned" {
			partitions = []any{}
		}
		if body["name"] == "nested" {
			partitions = []any{object{"column": "id", "transform": "bucket[16]"}}
		}
		if !ok || len(cols) != 2 || !reflect.DeepEqual(body["partitionBy"], partitions) {
			bad()
			return
		}
		for i, c := range cols {
			if c.(object)["fieldId"] != nil {
				bad()
				return
			}
			c.(object)["fieldId"] = i + 1
			if body["name"] == "nested" && i == 1 {
				c.(object)["fieldId"] = 8
			}
		}
		o := create(tableID)
		if f.writePolicy != nil {
			key := f.writePolicy["key"]
			if key == nil {
				key = []any{}
			}
			o["writePolicy"] = object{"mode": f.writePolicy["mode"], "dayColumn": f.writePolicy["dayColumn"], "key": key}
			o["writerStatus"], o["writerPipelineId"], o["writerGeneration"] = "unmaintained", nil, 1
		}
		o["columns"], o["partitionBy"], o["schemaId"] = cols, body["partitionBy"], 0
		o["formatVersion"] = f.formatVersion
		o["namespaceId"], o["namespaceName"], o["tableBucketId"] = namespaceID, "app", bucketID
		o["tableUuid"], o["storageMode"] = "019c4d97-0c33-71de-8f8a-aadd299a22fb", f.objects[bucket]["storageMode"]
		o["metadataRevision"], o["snapshotId"] = 1, nil
		f.objects[table+"/maintenance"] = object{"targetFileSizeMiB": 128, "historyHours": 24}
		accepted(o, "Table", "CreateTable")
	case "GET " + table + "/schema":
		o := f.objects[table]
		w.Header().Set("ETag", `"current-schema"`)
		write(200, object{"columns": o["columns"], "schemaId": o["schemaId"], "partitionBy": o["partitionBy"]})
	case "PUT " + table + "/schema":
		o := f.objects[table]
		cols, ok := body["columns"].([]any)
		second := 2
		if o["name"] == "nested" {
			second = 8
		}
		if !ok || len(cols) != 3 || r.Header.Get("If-Match") != `"current-schema"` || len(body) != 1 || cols[0].(object)["fieldId"] != float64(1) || cols[1].(object)["fieldId"] != float64(second) || cols[2].(object)["fieldId"] != nil || cols[2].(object)["required"] != false {
			bad()
			return
		}
		cols[2].(object)["fieldId"] = second + 1
		o["columns"], o["schemaId"] = cols, 1
		accepted(o, "Table", "UpdateTableSchema")
	case "PUT " + table + "/maintenance":
		if f.refusePolicyOnce {
			f.refusePolicyOnce = false
			write(409, object{"error": object{"code": "resource_busy", "message": "Table is busy"}})
			return
		}
		if r.Header.Get("If-Match") != `"current-policy"` || len(body) != 2 || body["historyHours"] == nil || body["targetFileSizeMiB"] == nil {
			bad()
			return
		}
		f.objects[p] = body
		if f.upgradeOnMaintenance {
			f.objects[table]["formatVersion"] = 3
			f.upgradeOnMaintenance = false
		}
		write(200, body)
	case "DELETE " + table, "POST " + table + "/detach":
		o := f.objects[table]
		if o == nil || (o["storageMode"] == "managed") != (r.Method == "DELETE") {
			bad()
			return
		}
		delete(f.objects, table)
		delete(f.objects, table+"/maintenance")
		event := "DeleteTable"
		if r.Method == "POST" {
			event = "DetachTable"
		}
		accepted(o, "Table", event)
	case "DELETE " + namespace:
		if f.objects[table] != nil {
			bad()
			return
		}
		delete(f.objects, p)
		write(204, nil)
	case "DELETE " + bucket:
		if f.objects[namespace] != nil {
			bad()
			return
		}
		accepted(f.objects[p], "TableBucket", "DeleteTableBucket")
		delete(f.objects, p)
	case "GET " + root:
		write(200, object{"id": projectUUID, "slug": project})
	default:
		if r.Method != "GET" {
			bad()
			return
		}
		if p == table+"/maintenance" {
			w.Header().Set("ETag", `"current-policy"`)
		}
		if o := f.objects[p]; o != nil {
			write(200, o)
			return
		}
		write(404, object{"error": object{"code": "not_found", "message": "Resource not found"}})
	}
}

const resources = `
resource "ezghcloud_lake_table_bucket" "events" {
  project_id = "prj_222222222222"
  name = "events"
}
resource "ezghcloud_lake_namespace" "app" {
  project_id = "prj_222222222222"
  table_bucket_id = ezghcloud_lake_table_bucket.events.id
  name = "app"
}
resource "ezghcloud_lake_table" "orders" {
  project_id = "prj_222222222222"
  namespace_id = ezghcloud_lake_namespace.app.id
  name = "orders"
  columns = [
    { name = "ts", type = "timestamptz", required = true },
    { name = "id", type = "long" },
  ]
  partition_by_day = "ts"
  history_hours = 72
}
data "ezghcloud_lake_table_bucket" "events" {
  project_id = "prj_222222222222"
  id = ezghcloud_lake_table_bucket.events.id
}
data "ezghcloud_lake_namespace" "app" {
  project_id = "prj_222222222222"
  id = ezghcloud_lake_namespace.app.id
}
data "ezghcloud_lake_table" "orders" {
  project_id = "prj_222222222222"
  id = ezghcloud_lake_table.orders.id
  depends_on = [ezghcloud_lake_table.orders]
}
`

// Every test configures the provider from the same environment; t.Setenv would rule out t.Parallel.
func TestMain(m *testing.M) {
	_ = os.Setenv("EZGHCLOUD_API_TOKEN", "fixture")
	_ = os.Setenv("EZGHCLOUD_ORGANIZATION_ID", org)
	os.Exit(m.Run())
}

func setup(t *testing.T) (*fixture, string) {
	t.Helper()
	f := &fixture{objects: make(map[string]object), formatVersion: 3}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, fmt.Sprintf(`provider "ezghcloud" {
  endpoints = {lake = %[1]q, orgs = %[1]q}
}
`, s.URL) + resources
}

const (
	bucketResource    = "ezghcloud_lake_table_bucket.events"
	namespaceResource = "ezghcloud_lake_namespace.app"
	tableResource     = "ezghcloud_lake_table.orders"
)

func TestAccLakePartitionCollisionBeforeReplace(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	cfg = strings.Replace(cfg, `name = "id"`, `name = "ts_month"`, 1)
	bad := strings.Replace(cfg, `partition_by_day = "ts"`, `partition_by = { column = "ts", transform = "month" }`, 1)
	collision := regexp.MustCompile("conflicts with the generated partition name")
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: bad, PlanOnly: true, ExpectError: collision},
		{Config: cfg},
		{Config: bad, PlanOnly: true, ExpectError: collision},
		{Config: cfg, PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			if strings.Contains(strings.Join(f.mutations, "\n"), "DELETE ") {
				t.Fatal("invalid replacement deleted the old table")
			}
		}, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
}

func TestAccLakeNestedLifecycle(t *testing.T) {
	t.Parallel()
	_, cfg := setup(t)
	cfg = strings.NewReplacer(
		`name = "orders"`, `name = "nested"`,
		`name = "ts", type = "timestamptz"`, `name = "details", type = "struct<items:list<struct<sku:string>>,prices:map<string,decimal(12,2)>>"`,
		`name = "id", type = "long"`, `name = "id", type = "long", required = true`,
		`partition_by_day = "ts"`, `partition_by = { column = "id", transform = "bucket[16]" }`,
	).Replace(cfg)
	added := strings.Replace(cfg, "  ]", `    { name = "labels", type = "map<string,string>" },
  ]`, 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "partition_by.transform", "bucket[16]"),
			resource.TestCheckResourceAttr(tableResource, "field_ids.id", "8"),
			resource.TestCheckResourceAttr("data."+tableResource, "partition_by.column", "id"),
			resource.TestCheckResourceAttr("data."+tableResource, "format_version", "3"))},
		{Config: added, Check: resource.TestCheckResourceAttr(tableResource, "field_ids.labels", "9")},
		{Config: added, ResourceName: tableResource, ImportState: true, ImportStateId: org + "/" + project + "/" + tableID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: added, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
}

func TestAccLakeTableFormatVersion(t *testing.T) {
	t.Parallel()
	f, base := setup(t)
	f.formatVersion = 2
	withVersion := func(version string) string {
		return strings.Replace(base, "history_hours = 72", "history_hours = 72\n  format_version = "+version, 1)
	}
	v2, v3 := withVersion("2"), withVersion("3")
	rename := func(config string) string {
		return strings.Replace(config, `name = "orders"`, `name = "new_orders"`, 1)
	}
	unknown := withVersion("terraform_data.format.output") + `
resource "terraform_data" "format" { input = 2 }
`
	checkVersion := func(version string) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "format_version", version),
			resource.TestCheckResourceAttr("data."+tableResource, "format_version", version))
	}
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: withVersion("1"), PlanOnly: true, ExpectError: regexp.MustCompile("2 or 3")},
		{Config: withVersion("4"), PlanOnly: true, ExpectError: regexp.MustCompile("2 or 3")},
		// An expression unknown during planning may still request v2 at apply.
		{Config: unknown, Check: checkVersion("2")},
		{Config: v2, Check: checkVersion("2")},
		{Config: base, ResourceName: tableResource, ImportState: true, ImportStateId: org + "/" + project + "/" + tableID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: base, ConfigPlanChecks: empty, Check: checkVersion("2")},
		{Config: v3, PlanOnly: true, ExpectError: regexp.MustCompile("upgrade-format-version")},
		// Upgrade outside Terraform after preflight, during an unrelated
		// change. The completed write must still match its known plan.
		{Config: strings.Replace(base, "history_hours = 72", "history_hours = 84", 1), PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			f.upgradeOnMaintenance = true
		}, Check: resource.TestCheckResourceAttr(tableResource, "history_hours", "84")},
		{Config: strings.Replace(base, "history_hours = 72", "history_hours = 84", 1), ConfigPlanChecks: empty, Check: checkVersion("3")},
		{Config: v2, PlanOnly: true, ExpectError: regexp.MustCompile("(?i)downgrade")},
		{Config: rename(v2), PlanOnly: true, ExpectError: regexp.MustCompile("(?i)downgrade")},
		{Config: rename(unknown), PlanOnly: true, ExpectError: regexp.MustCompile("(?i)unknown Iceberg format")},
		{Config: strings.Replace(v3, "history_hours = 72", "history_hours = 84", 1), ConfigPlanChecks: empty},
		{Config: base, ResourceName: tableResource, ImportState: true, ImportStateId: org + "/" + project + "/" + tableID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: strings.Replace(base, "history_hours = 72", "history_hours = 96", 1), Check: checkVersion("3")},
	}})
	f.Lock()
	defer f.Unlock()
	want := []string{"POST /table-buckets", "POST /namespaces", "POST /tables", "PUT /tables/" + tableID + "/maintenance", "PUT /tables/" + tableID + "/maintenance", "PUT /tables/" + tableID + "/maintenance", "DELETE /tables/" + tableID, "DELETE /namespaces/" + namespaceID, "DELETE /table-buckets/" + bucketID}
	if !reflect.DeepEqual(f.mutations, want) {
		t.Fatalf("unexpected Lake changes: %v", f.mutations)
	}
}

func TestAccLakeLifecycle(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	v2 := strings.Replace(cfg, "  ]", `    { name = "amount", type = "decimal(12,2)" },
  ]
  target_file_size_mib = 64`, 1)
	imp := func(name, id string) resource.TestStep {
		return resource.TestStep{Config: v2, ResourceName: name, ImportState: true, ImportStateId: org + "/" + project + "/" + id, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}}
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectKnownValue(tableResource, tfjsonpath.New("format_version"), knownvalue.Int64Exact(3)),
			}}, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(bucketResource, "storage_mode", "managed"),
				resource.TestCheckResourceAttr("data."+bucketResource, "name", "events"),
				resource.TestCheckResourceAttr("data."+namespaceResource, "table_bucket_id", bucketID),
				resource.TestCheckResourceAttr("data."+tableResource, "namespace_id", namespaceID),
				resource.TestCheckResourceAttr(tableResource, "format_version", "3"),
				resource.TestCheckResourceAttr("data."+tableResource, "format_version", "3"),
				resource.TestCheckResourceAttr(tableResource, "target_file_size_mib", "128"),
				resource.TestCheckResourceAttr(tableResource, "history_hours", "72"),
				resource.TestCheckResourceAttr(tableResource, "columns.1.required", "false"),
				resource.TestCheckResourceAttr(tableResource, "field_ids.ts", "1"),
				resource.TestCheckResourceAttr(tableResource, "partition_by_day", "ts"))},
			{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			{Config: v2, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(tableResource, "id", tableID),
				resource.TestCheckResourceAttr(tableResource, "schema_id", "1"),
				resource.TestCheckResourceAttr(tableResource, "columns.2.name", "amount"),
				resource.TestCheckResourceAttr("data."+tableResource, "field_ids.amount", "3"),
				resource.TestCheckResourceAttr(tableResource, "target_file_size_mib", "64"))},
			imp(bucketResource, bucketID), imp(namespaceResource, namespaceID), imp(tableResource, tableID),
			{Config: v2, PreConfig: func() {
				f.Lock()
				defer f.Unlock()
				f.objects[table+"/maintenance"]["historyHours"] = 144
				f.objects[table]["snapshotId"] = "9223372036854775806"
				f.objects[table]["metadataRevision"] = 2
			}, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data."+tableResource, "snapshot_id", "9223372036854775806"),
				resource.TestCheckResourceAttr(tableResource, "history_hours", "72"))},
			{Config: cfg, PlanOnly: true, ExpectError: regexp.MustCompile("(?i)existing columns")},
			{Config: v2, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
		CheckDestroy: func(*terraform.State) error {
			f.Lock()
			defer f.Unlock()
			want := []string{"POST /table-buckets", "POST /namespaces", "POST /tables", "PUT /tables/" + tableID + "/maintenance", "PUT /tables/" + tableID + "/schema", "PUT /tables/" + tableID + "/maintenance", "PUT /tables/" + tableID + "/maintenance", "DELETE /tables/" + tableID, "DELETE /namespaces/" + namespaceID, "DELETE /table-buckets/" + bucketID}
			if !reflect.DeepEqual(f.mutations, want) {
				return fmt.Errorf("unexpected Lake changes: %v", f.mutations)
			}
			return nil
		}})
}

func TestAccLakeCreatedTableSurvivesMaintenanceFailure(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	f.refusePolicyOnce = true
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: cfg, ExpectNonEmptyPlan: true, Check: resource.TestCheckResourceAttr(tableResource, "id", tableID)},
			{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(tableResource, plancheck.ResourceActionUpdate),
			}}, Check: resource.TestCheckResourceAttr(tableResource, "history_hours", "72")},
			{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
	f.Lock()
	defer f.Unlock()
	if strings.Count(strings.Join(f.mutations, "\n"), "POST /tables") != 1 {
		t.Fatalf("recreated a completed table: %v", f.mutations)
	}
}

func TestAccLakeCustomerDetach(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	cfg = strings.Replace(cfg, `name = "events"`, `name = "events"
  storage_mode = "customer"
  bucket_id = "bkt_444444444444"`, 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(bucketResource, "bucket_name", "events-file-bucket"),
			resource.TestCheckResourceAttr(tableResource, "storage_mode", "customer"))},
		{Config: cfg, PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			f.objects[bucket]["status"] = "blocked"
		}, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		{Config: cfg, PreConfig: func() { f.Lock(); defer f.Unlock(); f.objects[bucket]["status"] = "active" }},
	}, CheckDestroy: func(*terraform.State) error {
		f.Lock()
		defer f.Unlock()
		if !strings.HasSuffix(strings.Join(f.mutations, "\n"), "POST /tables/"+tableID+"/detach\nDELETE /namespaces/"+namespaceID+"\nDELETE /table-buckets/"+bucketID) {
			return fmt.Errorf("unexpected customer destroy: %v", f.mutations)
		}
		return nil
	}})
}

func TestAccLakeUnpartitionedReplacement(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	f.formatVersion = 2
	legacy := strings.Replace(cfg, "history_hours = 72", "history_hours = 72\n  format_version = 2", 1)
	unpartitioned := strings.Replace(strings.Replace(cfg, `name = "orders"`, `name = "unpartitioned"`, 1), `  partition_by_day = "ts"`, "", 1)
	omit := strings.Replace(unpartitioned, "  history_hours = 72", "", 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: legacy, Check: resource.TestCheckResourceAttr(tableResource, "format_version", "2")},
		{Config: unpartitioned, PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			f.formatVersion = 3
		}, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(tableResource, plancheck.ResourceActionDestroyBeforeCreate),
			plancheck.ExpectKnownValue(tableResource, tfjsonpath.New("format_version"), knownvalue.Int64Exact(3)),
		}}, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckNoResourceAttr(tableResource, "partition_by_day"),
			resource.TestCheckResourceAttr(tableResource, "format_version", "3"))},
		{Config: omit, Check: resource.TestCheckResourceAttr(tableResource, "history_hours", "72")},
	}})
}

func TestAccLakeValidation(t *testing.T) {
	t.Parallel()
	f, cfg := setup(t)
	steps := []resource.TestStep{}
	for _, bad := range []struct{ from, to, why string }{
		{project, projectUUID, "Use a project ID"},
		{`name = "events"`, `name = "events"
  storage_mode = "customer"`, "Set bucket_id for customer storage"},
		{`name = "events"`, `name = "events"
  bucket_id = "bkt_333333333333"`, "Omit bucket_id for managed storage"},
		{`name = "app"`, `name = "temp"`, "reserved by SQL"},
		{`partition_by_day = "ts"`, `partition_by_day = "id"`, "required timestamptz"},
		{`history_hours = 72`, `history_hours = 23`, "24 to 720 hours"},
		{`partition_by_day = "ts"`, `partition_by_day = "ts"
  partition_by = { column = "ts", transform = "month" }`, "Conflicting partition settings"},
		{`partition_by_day = "ts"`, `partition_by = { column = "ts", transform = "day" }`, "Use partition_by_day"},
		{`partition_by_day = "ts"`, `partition_by = { column = "ts", transform = "bucket[1]" }`, "required int, long or string"},
	} {
		steps = append(steps, resource.TestStep{Config: strings.Replace(cfg, bad.from, bad.to, 1), PlanOnly: true, ExpectError: regexp.MustCompile(bad.why)})
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: steps})
	if len(f.mutations) != 0 {
		t.Fatalf("invalid plans caused writes %v", f.mutations)
	}
}
