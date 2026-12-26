package lake_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

const (
	planLookup    = "data.ezghcloud_lake_pipeline_plan.sales"
	versionLookup = "data.ezghcloud_lake_pipeline_version.sales"
	activation    = "ezghcloud_lake_pipeline_activation.sales"
	bot           = "bot_4k2m9x0a7qpe"
	planConfig    = `
data "ezghcloud_lake_pipeline_plan" "sales" {
  project_id = "prj_222222222222"
  pipeline_id = "lpl_p1p2p3p4p5p6"
}
`
	activateConfig = `
resource "ezghcloud_lake_pipeline_activation" "sales" {
  project_id = "prj_222222222222"
  pipeline_id = "lpl_p1p2p3p4p5p6"
  plan_digest = %q
}
`
	versionConfig = `
data "ezghcloud_lake_pipeline_version" "sales" {
  project_id = "prj_222222222222"
  pipeline_id = ezghcloud_lake_pipeline_activation.sales.pipeline_id
  version = ezghcloud_lake_pipeline_activation.sales.version
}
`
)

type reviewFixture struct {
	*draftFixture
	plan        object
	versions    []object
	activations int
	reject      bool
}

func newReview(t *testing.T) (*reviewFixture, string) {
	d, base := newDraft(t)
	_, raw := example(t, "daily-sales")
	f := &reviewFixture{draftFixture: d}
	f.Lock()
	defer f.Unlock()
	if !f.saveDefinition(raw) {
		t.Fatal("bad example")
	}
	consent := []object{{"action": "bots.pass", "resourceName": "ezgh::" + org + "::" + bot}}
	f.plan = object{
		"pipelineId": pipelineID, "runAsBotId": bot, "planDigest": hash([]byte("plan1")), "definitionDigest": f.live["draftDigest"],
		"ready": true, "compatible": true, "checkpoint": nil, "order": []string{"orders", "publish"}, "permissions": consent,
		"addedPermissions": consent, "removedPermissions": []object{}, "transfers": []string{"warehouse"},
		"issues":    []object{{"code": "estimate_unknown", "message": "sensitive SQL", "nodeId": nil}},
		"scanBytes": "9999999999999999999", "stagedBytes": nil, "from": nil, "until": nil,
		"limits":          object{"maxScanBytes": "4294967296", "maxStagedBytes": "1073741824", "timeoutSeconds": 3600},
		"bootstrap":       object{"maxScanBytes": "17179869184", "maxStagedBytes": "17179869184", "timeoutSeconds": 86400},
		"estimatedSlices": 3, "destinations": []string{"ltb_123456789abc"}, "overlap": false,
		"bounds": []object{{"nodeId": "orders", "resourceId": "ltb_a1b2c3d4e5f6", "fromPosition": "0", "untilPosition": "2", "knownBytes": nil, "retentionSeconds": "86400"}},
	}
	f.extra = f.reviewRoute
	return f, base
}

func (f *reviewFixture) publish(digest string) {
	v := len(f.versions) + 1
	f.versions = append(f.versions, object{"pipelineId": pipelineID, "version": v, "definitionDigest": f.live["draftDigest"], "planDigest": digest, "runAsBotId": bot, "trigger": "schedule", "status": "active", "createdAt": created})
	f.live["activeVersion"], f.live["activeDigest"], f.live["status"] = v, f.live["draftDigest"], "active"
	f.live["trigger"], f.live["runAsBotId"] = "schedule", bot
	if !f.plan["compatible"].(bool) {
		f.live["status"], f.live["blockingCode"] = "blocked", "rebootstrap_required"
	}
}

func (f *reviewFixture) reviewRoute(w http.ResponseWriter, r *http.Request, body []byte) bool {
	switch r.Method + " " + r.URL.Path {
	case "POST " + pipelinePath + "/plan":
		if string(body) != "{}" || r.URL.RawQuery != "" {
			return false
		}
		writeAPI(w, 200, f.plan)
	case "POST " + pipelinePath + "/activate":
		var input object
		if json.Unmarshal(body, &input) != nil || len(input) != 1 || input["planDigest"] != f.plan["planDigest"] || f.plan["ready"] != true {
			return false
		}
		f.activations++
		if f.reject {
			writeAPI(w, 403, object{"error": object{"code": "access_denied", "message": "permission: bots.pass. sensitive SQL"}})
			return true
		}
		f.publish(input["planDigest"].(string))
		f.accept(w, pipelineID, "pipeline", "ActivatePipeline")
	default:
		for i, v := range f.versions {
			if r.Method == "GET" && r.URL.Path == fmt.Sprintf("%s/versions/%d", pipelinePath, i+1) {
				writeAPI(w, 200, v)
				return true
			}
		}
		return false
	}
	return true
}

func TestAccLakePipelineReview(t *testing.T) {
	t.Parallel()
	f, base := newReview(t)
	plan := base + planConfig
	first := plan + fmt.Sprintf(activateConfig, hash([]byte("plan1"))) + versionConfig
	next := plan + fmt.Sprintf(activateConfig, hash([]byte("plan2"))) + versionConfig
	change := func(fn func()) func() { return func() { f.Lock(); defer f.Unlock(); fn() } }
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: plan, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(planLookup, "ready", "true"),
			resource.TestCheckResourceAttr(planLookup, "plan_digest", hash([]byte("plan1"))),
			resource.TestCheckResourceAttr(planLookup, "scan_bytes", "9999999999999999999"),
			resource.TestCheckResourceAttr(planLookup, "permissions.0.action", "bots.pass"),
			resource.TestCheckResourceAttr(planLookup, "added_permissions.0.action", "bots.pass"),
			resource.TestCheckResourceAttr(planLookup, "removed_permissions.#", "0"),
			resource.TestCheckResourceAttr(planLookup, "limits.timeout_seconds", "3600"),
			resource.TestCheckResourceAttr(planLookup, "bootstrap.max_scan_bytes", "17179869184"),
			resource.TestCheckResourceAttr(planLookup, "issues.0.code", "estimate_unknown"),
			resource.TestCheckNoResourceAttr(planLookup, "issues.0.message"),
			resource.TestCheckResourceAttr(planLookup, "bounds.0.retention_seconds", "86400"),
			resource.TestCheckResourceAttr(planLookup, "overlap", "false"),
			resource.TestCheckResourceAttr(planLookup, "destinations.0", "ltb_123456789abc"),
		)},
		{Config: base + fmt.Sprintf(activateConfig, "bad"), PlanOnly: true, ExpectError: regexp.MustCompile("reviewed plan digest")},
		{Config: first, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(activation, "version", "1"),
			resource.TestCheckResourceAttr(activation, "active", "true"),
			resource.TestCheckResourceAttr(activation, "run_as_bot_id", bot),
			resource.TestCheckResourceAttrSet(activation, "operation_id"),
			resource.TestCheckResourceAttrPair(activation, "definition_digest", versionLookup, "definition_digest"),
			resource.TestCheckResourceAttr(versionLookup, "trigger", "schedule"),
			resource.TestCheckResourceAttr(versionLookup, "plan_digest", hash([]byte("plan1"))),
		)},
		{Config: first, ConfigPlanChecks: empty},
		{ResourceName: activation, ImportState: true, ImportStateId: org + "/" + project + "/" + pipelineID + "/1", ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: first, ConfigPlanChecks: empty, PreConfig: change(func() {
			for _, k := range []string{"bounds", "overlap", "destinations", "addedPermissions", "removedPermissions"} {
				delete(f.plan, k)
			}
		})},
		{Config: next, PreConfig: change(func() { f.plan["planDigest"], f.plan["compatible"] = hash([]byte("plan2")), false }), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(activation, "version", "2"),
			resource.TestCheckResourceAttr(activation, "status", "blocked"),
			resource.TestCheckResourceAttr(activation, "active", "true"),
		)},
		{Config: next, ConfigPlanChecks: empty},
		{Config: next, PreConfig: change(func() { f.publish(hash([]byte("external"))) }), Check: resource.TestCheckResourceAttr(activation, "active", "false")},
		{Config: next, ConfigPlanChecks: empty},
	}})
	f.Lock()
	defer f.Unlock()
	if f.activations != 2 || f.reads != 0 || len(f.versions) != 3 {
		t.Fatalf("unexpected activations %d or private reads %d", f.activations, f.reads)
	}
}

func TestOpenTofuLakeActivationFences(t *testing.T) {
	cli := newTofu(t)
	f, base := newReview(t)
	change := func(fn func()) { f.Lock(); defer f.Unlock(); fn() }
	config := func(digest string) { cli.write(t, base+fmt.Sprintf(activateConfig, digest)) }
	first, second := hash([]byte("plan1")), hash([]byte("plan2"))
	cli.write(t, base+strings.Replace(activateConfig, "%q", "sha256(timestamp())", 1))
	cli.refuses(t, "reviewed plan digest", "plan", "-no-color")
	config(first)
	cli.run(t, "plan", "-out=review.tfplan")
	change(func() { f.plan["planDigest"] = second })
	cli.refuses(t, "reviewed plan changed", "apply", "-no-color", "review.tfplan")
	config(second)
	change(func() { f.plan["bounds"].([]object)[0]["untilPosition"] = "sensitive SQL" })
	cli.refuses(t, "invalid pipeline plan boundaries", "apply", "-no-color", "-auto-approve")
	change(func() { f.plan["bounds"].([]object)[0]["untilPosition"] = "2"; f.plan["ready"] = false })
	cli.refuses(t, "not ready", "apply", "-no-color", "-auto-approve")
	change(func() { f.plan["ready"], f.reject = true, true })
	cli.refuses(t, "bots.pass", "apply", "-no-color", "-auto-approve")
	change(func() { f.reject = false })
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "state", "rm", activation)
	cli.refuses(t, "Import", "apply", "-no-color", "-auto-approve")
	cli.run(t, "import", activation, org+"/"+project+"/"+pipelineID+"/1")
	cli.run(t, "plan", "-detailed-exitcode")
	cli.write(t, base+strings.Replace(fmt.Sprintf(activateConfig, second), pipelineID, "lpl_777777777777", 1))
	cli.refuses(t, "Cannot retarget", "plan", "-no-color")
	config(first)
	change(func() { f.plan["planDigest"] = first })
	cli.run(t, "plan", "-out=review2.tfplan")
	change(func() { f.publish(hash([]byte("external"))) })
	cli.refuses(t, "active version changed", "apply", "-no-color", "review2.tfplan")
	cli.write(t, base+fmt.Sprintf(activateConfig, second)+planConfig)
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	if s := cli.run(t, "state", "pull"); strings.Contains(s, "sensitive SQL") {
		t.Fatal("private plan issue leaked")
	}
	cli.run(t, "destroy", "-auto-approve")
	f.Lock()
	defer f.Unlock()
	if f.activations != 2 || f.reads != 0 || f.live["activeVersion"] != 2 {
		t.Fatalf("changed live version: %v", f.changes)
	}
}

func TestOpenTofuLakeFailedSelection(t *testing.T) {
	cli := newTofu(t)
	f, base := newReview(t)
	// Lake may already have selected the reviewed version and fenced old
	// grants when the operation reaches a terminal failure.
	f.Lock()
	f.extra = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if !f.reviewRoute(w, r, body) {
			return false
		}
		if r.Method == "POST" && r.URL.Path == pipelinePath+"/activate" {
			f.live["status"], f.versions[0]["status"] = "failed", "failed"
			for _, op := range f.ops {
				op["status"] = "failed"
				op["error"] = object{"code": "activation_incomplete", "message": "sensitive SQL"}
			}
		}
		return true
	}
	f.Unlock()
	approved := hash([]byte("plan1"))
	cli.write(t, base+fmt.Sprintf(activateConfig, approved))
	cli.refuses(t, "activation_incomplete", "apply", "-no-color", "-auto-approve")
	state := cli.run(t, "state", "pull")
	var receipt struct {
		Resources []struct {
			Instances []struct{ Attributes object }
		}
	}
	if json.Unmarshal([]byte(state), &receipt) != nil || len(receipt.Resources) != 1 || len(receipt.Resources[0].Instances) != 1 {
		t.Fatal("missing receipt for the selected version")
	}
	got := receipt.Resources[0].Instances[0].Attributes
	if got["plan_digest"] != approved || got["active"] != true || got["status"] != "failed" || got["version"] != float64(1) {
		t.Fatalf("unexpected failed selection: active=%v status=%v version=%v", got["active"], got["status"], got["version"])
	}
	if strings.Contains(state, "sensitive SQL") {
		t.Fatal("operation detail entered state")
	}
	cli.run(t, "destroy", "-auto-approve")
	f.Lock()
	defer f.Unlock()
	if f.activations != 1 || f.reads != 0 || f.live["activeVersion"] != 1 {
		t.Fatal("unexpected activation retry, deactivation or content read")
	}
}
