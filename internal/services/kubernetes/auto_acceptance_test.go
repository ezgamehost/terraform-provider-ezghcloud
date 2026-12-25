package kubernetes_test

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// API fixture for Auto Mode. Only policy writes advance the ETag. Instance
// count and observed minor can move independently between plans.
type autoFixture struct {
	workerLimit int
	generation  int
	deferred    any
	created     bool
	released    bool
}

func (a *autoFixture) serve(w http.ResponseWriter, r *http.Request, body map[string]any, send func(int, any), accepted func(string), slug string) {
	tag := fmt.Sprintf(`"policy-%d"`, a.generation)
	if r.Method == "PUT" {
		if r.Header.Get("If-Match") != tag || len(body) != 2 || body["workerLimit"] == nil {
			send(412, map[string]any{"error": map[string]any{"code": "stale_policy", "message": "check the version"}})
			return
		}
		var present bool
		a.deferred, present = body["deferMinorUntil"]
		if !present {
			send(400, nil)
			return
		}
		a.workerLimit = int(body["workerLimit"].(float64))
		a.generation++
		accepted(slug)
		return
	}
	if r.Method != "GET" {
		send(405, nil)
		return
	}
	w.Header().Set("ETag", tag)
	if a.released {
		send(200, map[string]any{"status": "standard", "generation": 0, "observedGeneration": 0, "pools": []any{}, "conditions": []any{}})
		return
	}
	large := max(1, (a.workerLimit-1)/4)
	send(200, map[string]any{"status": "ready", "generation": a.generation, "observedGeneration": a.generation, "nodeBot": "bot_nodes0000001", "workerLimit": a.workerLimit, "deferMinorUntil": a.deferred,
		"pools": []any{
			map[string]any{"name": "general", "nodeGroup": "kng_aaaaaaaaaaaa", "asg": "asg_aaaaaaaaaaaa", "instanceType": "gs-1.large", "minSize": 2, "maxSize": a.workerLimit - large - 1, "desired": 2, "current": 2, "ready": 2},
			map[string]any{"name": "large", "nodeGroup": "kng_bbbbbbbbbbbb", "asg": "asg_bbbbbbbbbbbb", "instanceType": "gs-1.xlarge", "minSize": 0, "maxSize": large, "desired": 0, "current": 0, "ready": 0},
		}, "conditions": []any{}})
}

func TestAccKubernetesAutoMode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := "ezghcloud_kubernetes_cluster.shop"
	slug := "kcl_000000000001"
	config := func(version, block string) string {
		return f.provider() + fmt.Sprintf(`
resource "ezghcloud_kubernetes_cluster" "shop" {
 project_id = "prj_test"
 name = "shop"
 version = %q
 subnet_id = "sbn_123456789abc"
 bot_id = "bot_cluster00001"
 %s
}
`, version, block)
	}
	first := config("1.38", `auto_mode { node_bot = "bot_nodes0000001" }`)
	second := config("1.38", `auto_mode {
 node_bot = "bot_nodes0000001"
 worker_limit = 9
 defer_minor_until = "2099-05-01T04:00:00Z"
 }`)
	expired := strings.Replace(strings.Replace(second, "2099-05-01", "2000-05-01", 1), "worker_limit = 9", "worker_limit = 8", 1)
	standard := config("1.39", "")
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: first, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "public_access_cidrs.#", "0"),
			resource.TestCheckResourceAttr(c, "auto_mode_enabled", "true"),
			resource.TestCheckResourceAttr(c, "auto_mode.worker_limit", "5"),
			resource.TestCheckResourceAttr(c, "auto_mode.generation", "1"),
			resource.TestCheckResourceAttr(c, "auto_mode.pools.general.node_group_id", "kng_aaaaaaaaaaaa"),
			resource.TestCheckResourceAttr(c, "auto_mode.pools.large.max_size", "1"),
			resource.TestCheckResourceAttr(c, "auto_mode.current_version", "1.38"),
			resource.TestCheckResourceAttr(c, "auto_mode.status", "ready"),
		)},
		{ResourceName: c, ImportState: true, ImportStateId: "org_test/prj_test/" + slug, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id", "bootstrap_creator_access"}},
		{Config: second, ConfigPlanChecks: action(c, plancheck.ResourceActionUpdate), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "auto_mode.worker_limit", "9"),
			resource.TestCheckResourceAttr(c, "auto_mode.pools.large.max_size", "2"),
			resource.TestCheckResourceAttr(c, "auto_mode.generation", "2"),
			resource.TestCheckResourceAttr(c, "auto_mode.defer_minor_until", "2099-05-01T04:00:00Z"),
		)},
		{PreConfig: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.objects[slug]["version"] = "1.39"
			f.objects[slug]["patchVersion"] = "1.39.2"
		}, Config: second, ConfigPlanChecks: action(c, plancheck.ResourceActionNoop)},
		{Config: strings.Replace(second, "worker_limit = 9", "worker_limit = 4", 1), ExpectError: regexp.MustCompile("Invalid worker limit")},
		{Config: strings.Replace(second, "bot_nodes0000001", "bot_nodes0000002", 1), ExpectError: regexp.MustCompile("node_bot can't change")},
		{Config: standard, ExpectError: regexp.MustCompile("Release Auto Mode first")},
		{Config: expired, ConfigPlanChecks: action(c, plancheck.ResourceActionUpdate), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "auto_mode.defer_minor_until", "2000-05-01T04:00:00Z"),
			resource.TestCheckNoResourceAttr(c, "auto_mode.applied_defer_minor_until"),
			func(*terraform.State) error {
				f.mu.Lock()
				defer f.mu.Unlock()
				if f.auto.deferred != nil || f.auto.workerLimit != 8 {
					return fmt.Errorf("expired deferral sent on scale: %#v", f.auto)
				}
				return nil
			},
		)},
		{Config: expired, ConfigPlanChecks: action(c, plancheck.ResourceActionNoop)},
		{Config: first, ConfigPlanChecks: action(c, plancheck.ResourceActionUpdate), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "version", "1.38"), resource.TestCheckResourceAttr(c, "auto_mode.current_version", "1.39"),
			func(*terraform.State) error {
				if f.count("POST clusters") != 1 || f.count("PATCH clusters") != 0 || f.count("PUT auto-mode") != 3 {
					return fmt.Errorf("unexpected writes: %v", f.calls)
				}
				return nil
			},
		)},
		{PreConfig: func() { f.mu.Lock(); defer f.mu.Unlock(); f.auto.released = true; f.objects[slug]["autoMode"] = false }, Config: standard, ConfigPlanChecks: action(c, plancheck.ResourceActionNoop)},
		{Config: first, ExpectError: regexp.MustCompile("Auto Mode requires a new cluster")},
	}})
}

func TestAccAutoCreatePolicyRecovery(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mu.Lock()
	f.rejectFirstPolicy = true
	f.mu.Unlock()
	cfg := f.provider() + `
resource "ezghcloud_kubernetes_cluster" "app" {
 project_id = "prj_test"
 name = "service"
 version = "1.38"
 subnet_id = "sbn_123456789abc"
 bot_id = "bot_cluster00001"
 %s
}`
	managed := fmt.Sprintf(cfg, `auto_mode {
   node_bot = "bot_nodes0000001"
   defer_minor_until = "2099-08-09T00:00:00Z"
 }`)
	c := "ezghcloud_kubernetes_cluster.app"
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories, Steps: []resource.TestStep{
		{Config: managed, ExpectNonEmptyPlan: true, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "status", "active"),
			resource.TestCheckResourceAttr(c, "auto_mode.generation", "1"),
			resource.TestCheckNoResourceAttr(c, "auto_mode.applied_defer_minor_until"),
			resource.TestCheckResourceAttr(c, "auto_mode.etag", `"policy-1"`))},
		{Config: managed, ConfigPlanChecks: action(c, plancheck.ResourceActionUpdate), Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(c, "auto_mode.generation", "2"),
			resource.TestCheckResourceAttr(c, "auto_mode.applied_defer_minor_until", "2099-08-09T00:00:00.000Z"),
			resource.TestCheckResourceAttr(c, "auto_mode.defer_minor_until", "2099-08-09T00:00:00Z"))},
		{PreConfig: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.auto.released = true
			f.objects["kcl_000000000001"]["autoMode"] = false
		}, Config: fmt.Sprintf(cfg, ""), ConfigPlanChecks: action(c, plancheck.ResourceActionNoop)},
	}})
}
