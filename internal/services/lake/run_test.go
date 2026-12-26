package lake_test

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

func TestAccLakePipelineRunMetadata(t *testing.T) {
	t.Parallel()
	const id = "lpr_r1u2n3r4u5n6"
	const route = pipelinePath + "/runs/" + id
	const ref = "data.ezghcloud_lake_pipeline_run.sales"
	api := new(previewAPI)
	legacy, bad := false, false
	api.route = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != "GET" {
			return false
		}
		switch r.URL.Path {
		case route:
			writeAPI(w, 200, object{
				"id": id, "pipelineId": pipelineID, "version": 2, "definitionDigest": hash([]byte("plan2")), "kind": "manual", "status": "waiting",
				"parentRunId": nil, "backfillId": nil, "createdAt": created, "startedAt": created, "completedAt": nil, "deadline": created,
				"blockingCode": "approval_required", "scannedBytes": "9223372036854775808", "stagedBytes": "4", "capturedBytes": "0",
				"inputs": []object{{"tableId": tableID, "revision": 6, "snapshotId": nil}}, "outputs": []object{},
			})
		case route + "/steps":
			s := object{"nodeId": "enrich", "kind": "warehouseSql", "status": "succeeded", "attempt": 1, "startedAt": created, "completedAt": created, "code": nil, "rows": "2", "bytes": "4"}
			next := any("other+page")
			switch r.URL.Query().Get("cursor") {
			case "":
				if !legacy {
					s["warehouseId"], s["warehouseQueryId"] = "whs_123456789abc", "query-1"
					s["fromPosition"], s["untilPosition"] = "5", "6"
					if bad {
						s["fromPosition"] = "raw-credential-do-not-include"
					}
				}
			case "other+page":
				s = object{"nodeId": "approve", "kind": "workflow", "status": "waiting", "attempt": 1, "startedAt": created, "completedAt": nil, "code": "approval_required", "rows": nil, "bytes": nil}
				if !legacy {
					s["workflowAppId"], s["workflowRunId"], s["recoveryAction"] = "wfa_123456789abc", "run-2", "inspect"
				}
				next = nil
			default:
				return false
			}
			writeAPI(w, 200, object{"steps": []object{s}, "nextCursor": next})
		case route + "/checks":
			writeAPI(w, 200, object{"checks": []object{{"nodeId": "fresh", "rule": "rowCount", "severity": "error", "status": "passed", "checked": "2", "rejected": "0"}}, "nextCursor": nil})
		default:
			return false
		}
		return true
	}
	base := previewServer(t, api)
	cfg := base + `
data "ezghcloud_lake_pipeline_run" "sales" {
  project_id = "prj_222222222222"
  pipeline_id = "lpl_p1p2p3p4p5p6"
  id = "lpr_r1u2n3r4u5n6"
}
`
	change := func(older, invalid bool) func() {
		return func() { api.Lock(); defer api.Unlock(); legacy, bad = older, invalid }
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(ref, "status", "waiting"),
			resource.TestCheckResourceAttr(ref, "scanned_bytes", "9223372036854775808"),
			resource.TestCheckResourceAttr(ref, "inputs.0.revision", "6"),
			resource.TestCheckNoResourceAttr(ref, "inputs.0.snapshot_id"),
			resource.TestCheckResourceAttr(ref, "outputs.#", "0"),
			resource.TestCheckResourceAttr(ref, "steps.#", "2"),
			resource.TestCheckResourceAttr(ref, "steps.0.warehouse_query_id", "query-1"),
			resource.TestCheckResourceAttr(ref, "steps.0.from_position", "5"),
			resource.TestCheckResourceAttr(ref, "steps.0.until_position", "6"),
			resource.TestCheckResourceAttr(ref, "steps.1.workflow_run_id", "run-2"),
			resource.TestCheckResourceAttr(ref, "steps.1.recovery_action", "inspect"),
			resource.TestCheckResourceAttr(ref, "checks.0.rejected", "0"),
		)},
		{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		{Config: cfg, PreConfig: change(false, true), PlanOnly: true, ExpectError: regexp.MustCompile("invalid step metadata")},
		{Config: cfg, PreConfig: change(true, false), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckNoResourceAttr(ref, "steps.0.warehouse_query_id"),
			resource.TestCheckNoResourceAttr(ref, "steps.1.workflow_run_id"),
			resource.TestCheckNoResourceAttr(ref, "steps.1.recovery_action"),
		)},
	}})
}
