package lake_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

func TestAccLakePipelineListFilters(t *testing.T) {
	t.Parallel()
	const lookup = "data.ezghcloud_lake_pipelines.sales"
	f, base := newDraft(t)
	_, raw := example(t, "daily-sales")
	f.Lock()
	f.saveDefinition(raw)
	f.extra = func(w http.ResponseWriter, r *http.Request, b []byte) bool {
		if r.Method != "GET" || r.URL.Path != root+"/pipelines" {
			return false
		}
		switch r.URL.RawQuery {
		case "":
			first := maps.Clone(f.live)
			first["engines"] = []string{"workflow"}
			first["sources"] = []string{"objectDrops"}
			writeAPI(w, 200, object{"pipelines": []object{first}, "nextCursor": "more+rows"})
		case "cursor=more%2Brows":
			second := maps.Clone(f.live)
			id := "lpl_777777777777"
			second["id"], second["slug"], second["resourceName"] = id, id, "ezgh:us-west-1:"+org+":"+project+":"+id
			second["activeVersion"], second["activeDigest"] = int64(9007199254740993), f.live["draftDigest"]
			second["status"], second["trigger"], second["runAsBotId"] = "active", "schedule", bot
			second["lastPublishedAt"], second["oldestPendingAt"] = created, created
			writeAPI(w, 200, object{"pipelines": []object{second}, "nextCursor": nil})
		default:
			return false
		}
		return true
	}
	f.Unlock()
	cfg := base + `
data "ezghcloud_lake_pipelines" "sales" {
  project_id = "prj_222222222222"
  engine = "warehouseSql"
  source = "lakeTable"
}
`
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(lookup, "pipelines.#", "1"),
			resource.TestCheckResourceAttr(lookup, "pipelines.0.id", "lpl_777777777777"),
			resource.TestCheckResourceAttr(lookup, "pipelines.0.active_version", "9007199254740993"),
			resource.TestCheckResourceAttr(lookup, "pipelines.0.last_published_at", created),
			resource.TestCheckResourceAttr(lookup, "pipelines.0.oldest_pending_at", created),
			resource.TestCheckNoResourceAttr(lookup, "pipelines.0.definition"),
		)},
		{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		{Config: strings.Replace(cfg, "lakeTable", "objectDrops", 1), Check: resource.TestCheckResourceAttr(lookup, "pipelines.#", "0")},
		{Config: strings.Replace(cfg, "warehouseSql", "workflow", 1), Check: resource.TestCheckResourceAttr(lookup, "pipelines.#", "1")},
	}})
	f.Lock()
	defer f.Unlock()
	if f.reads != 0 || len(f.changes) != 0 {
		t.Error("list fetched private records or mutated Lake")
	}
}
