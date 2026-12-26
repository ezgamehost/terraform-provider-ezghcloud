package kubernetes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccKubernetesSandboxLifecycle(t *testing.T) {
	t.Parallel()
	const (
		base               = "/v1/organizations/org_test"
		clusterID          = "kcl_123456789abc"
		profileID          = "ksp_123456789abc"
		cluster            = base + "/projects/prj_test/clusters/" + clusterID
		collection         = cluster + "/sandbox-profiles"
		item               = collection + "/" + profileID
		scheduling         = cluster + "/sandbox-scheduling"
		profileResource    = "ezghcloud_kubernetes_sandbox_profile.apps"
		schedulingResource = "ezghcloud_kubernetes_sandbox_scheduling.cluster"
	)
	var mu sync.Mutex
	var profile map[string]any
	mode := "OptIn"
	generation, version, operations, polls := 0, 0, 0, 0
	var changes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		respond := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
		accept := func(slug string) {
			operations++
			id := fmt.Sprintf("op-%d", operations)
			w.Header().Set("Location", base+"/operations/"+id)
			respond(202, map[string]any{"id": id, "status": "queued", "target": map[string]any{"resourceName": "ezgh:us-west-1:org_test:prj_test:" + slug}})
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tag := fmt.Sprintf(`"%s-%d"`, profileID, version)
		if r.URL.Path == scheduling {
			tag = fmt.Sprintf(`"%s-%d"`, clusterID, generation)
		}
		if r.Method == "PATCH" || r.Method == "DELETE" {
			if r.Header.Get("If-Match") != tag {
				t.Errorf("%s %s with If-Match %q instead of %q", r.Method, r.URL.Path, r.Header.Get("If-Match"), tag)
				respond(412, map[string]any{"error": map[string]any{"code": "precondition_failed"}})
				return
			}
		}
		switch {
		case strings.HasPrefix(r.URL.Path, base+"/operations/") && r.Method == "GET":
			polls++
			respond(200, map[string]any{"status": "succeeded"})
		case r.URL.Path == base+"/projects/prj_test" && r.Method == "GET":
			respond(200, map[string]any{"id": "prj_test"})
		case r.URL.Path == cluster && r.Method == "GET":
			respond(200, map[string]any{"slug": clusterID, "status": "active"})
		case r.URL.Path == collection && r.Method == "POST":
			want := map[string]any{"name": "apps", "scope": "Cluster", "namespace": nil, "matchLabels": map[string]any{}, "maxPods": 4.0,
				"completedPodRetentionSeconds": 60.0, "subnet": "sbn_123456789abc", "imagePullBot": "bot_123456789abc", "tags": map[string]any{}}
			if !reflect.DeepEqual(body, want) || r.Header.Get("Idempotency-Key") == "" || profile != nil {
				t.Errorf("create %v", body)
			}
			profile = body
			version, generation = 1, generation+1
			profile["cluster"], profile["slug"], profile["resourceName"] = clusterID, profileID, "ezgh:us-west-1:org_test:prj_test:"+profileID
			profile["admissionEnabled"], profile["activePods"], profile["generation"], profile["status"] = false, 0, version, "active"
			changes = append(changes, "create paused")
			accept(profileID)
		case r.URL.Path == item && profile == nil:
			respond(404, map[string]any{"error": map[string]any{"code": "not_found", "message": "Sandbox profile not found"}})
		case r.URL.Path == item && r.Method == "GET":
			w.Header().Set("ETag", tag)
			respond(200, profile)
		case r.URL.Path == item && r.Method == "PATCH":
			want := map[string]any{"admissionEnabled": true, "maxPods": 5.0, "completedPodRetentionSeconds": 0.0, "tags": map[string]any{"env": "test"}}
			if !reflect.DeepEqual(body, want) {
				t.Errorf("profile changes %v", body)
			}
			for k, v := range body {
				profile[k] = v
			}
			version++
			generation++
			profile["generation"] = version
			changes = append(changes, "enable")
			accept(profileID)
		case r.URL.Path == scheduling && r.Method == "GET":
			w.Header().Set("ETag", tag)
			respond(200, map[string]any{
				"mode": mode, "generation": generation, "status": "active", "reason": nil, "eligible": true, "eligibilityReason": nil,
				"defaultEligible": profile != nil && profile["admissionEnabled"] == true, "defaultReason": nil, "impactAvailable": true,
				"affectedWorkloads": []string{"web/Deployment/app"}, "preservedStatefulSets": []string{"data/StatefulSet/store"},
			})
		case r.URL.Path == scheduling && r.Method == "PATCH":
			next, _ := body["mode"].(string)
			if len(body) != 1 || next == mode || next == "Default" && profile["admissionEnabled"] != true {
				t.Errorf("mode change %s -> %v", mode, body)
			}
			mode = next
			generation++
			changes = append(changes, next)
			accept(clusterID)
		case r.URL.Path == item && r.Method == "DELETE":
			if mode != "OptIn" || body != nil {
				t.Errorf("deleting in %s with body %v", mode, body)
			}
			profile = nil
			changes = append(changes, "delete")
			accept(profileID)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	paused := fmt.Sprintf(`
provider "ezghcloud" {
 api_token = "fixture"
 organization_id = "org_test"
 endpoints = { kubernetes = %[1]q, orgs = %[1]q }
}
resource "ezghcloud_kubernetes_sandbox_profile" "apps" {
 project_id = "prj_test"
 cluster_id = "kcl_123456789abc"
 name = "apps"
 scope = "Cluster"
 subnet_id = "sbn_123456789abc"
 image_pull_bot_id = "bot_123456789abc"
 max_pods = 4
 completed_pod_retention_seconds = 60
}
`, server.URL)
	enabled := strings.Replace(paused, "max_pods = 4\n completed_pod_retention_seconds = 60", `max_pods = 5
 completed_pod_retention_seconds = 0
 admission_enabled = true
 tags = { env = "test" }`, 1)
	managed := enabled + `
resource "ezghcloud_kubernetes_sandbox_scheduling" "cluster" {
 project_id = "prj_test"
 cluster_id = "kcl_123456789abc"
 mode = "Default"
 depends_on = [ezghcloud_kubernetes_sandbox_profile.apps]
}
`
	optIn := strings.Replace(managed, `mode = "Default"`, `mode = "OptIn"`, 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			if profile != nil || mode != "OptIn" || polls != operations || strings.Join(changes, ",") != "create paused,enable,Default,OptIn,Default,OptIn,delete" {
				return fmt.Errorf("profile=%v, mode=%s, changes=%v, waited for %d/%d", profile, mode, changes, polls, operations)
			}
			return nil
		}, Steps: []resource.TestStep{
			{Config: enabled, PlanOnly: true, ExpectError: regexp.MustCompile("Create a paused Sandbox profile")},
			{Config: strings.Replace(paused, " completed_pod_retention_seconds = 60", "", 1), ExpectError: regexp.MustCompile("completed_pod_retention_seconds")},
			{Config: strings.Replace(paused, "max_pods = 4", "max_pods = 301", 1), ExpectError: regexp.MustCompile("Invalid Sandbox Pod limit")},
			{Config: strings.Replace(paused, `scope = "Cluster"`, `scope = "Namespace"`, 1), ExpectError: regexp.MustCompile("Namespace scope requires")},
			{Config: strings.Replace(paused, `scope = "Cluster"`, `scope = "Namespace"
 namespace = "media"
 match_labels = { "bad..prefix/sample" = "value" }`, 1), ExpectError: regexp.MustCompile("Invalid Sandbox match label")},
			{Config: paused, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(profileResource, "id", profileID),
				resource.TestCheckResourceAttr(profileResource, "admission_enabled", "false"),
				resource.TestCheckResourceAttr(profileResource, "generation", "1"),
				resource.TestCheckNoResourceAttr(profileResource, "namespace_uid"))},
			{Config: enabled, ConfigPlanChecks: action(profileResource, plancheck.ResourceActionUpdate), Check: resource.TestCheckResourceAttr(profileResource, "completed_pod_retention_seconds", "0")},
			{Config: strings.Replace(enabled, "sbn_123456789abc", "sbn_000000000001", 1), PlanOnly: true, ExpectError: regexp.MustCompile("Create a paused Sandbox profile")},
			{Config: strings.Replace(paused, "sbn_123456789abc", "sbn_000000000001", 1), PlanOnly: true, ExpectNonEmptyPlan: true},
			{Config: managed, Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(schedulingResource, "id", clusterID),
				resource.TestCheckResourceAttr(schedulingResource, "mode", "Default"),
				resource.TestCheckResourceAttr(schedulingResource, "affected_workloads.0", "web/Deployment/app"),
				resource.TestCheckResourceAttr(schedulingResource, "preserved_stateful_sets.0", "data/StatefulSet/store"))},
			{Config: managed, ConfigPlanChecks: action(profileResource, plancheck.ResourceActionNoop)},
			{ResourceName: profileResource, ImportState: true, ImportStateId: "org_test/prj_test/" + clusterID + "/" + profileID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
			{ResourceName: schedulingResource, ImportState: true, ImportStateId: "org_test/prj_test/" + clusterID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
			{Config: optIn, ConfigPlanChecks: action(schedulingResource, plancheck.ResourceActionUpdate)},
			{Config: managed, ConfigPlanChecks: action(schedulingResource, plancheck.ResourceActionUpdate)},
		}})
}
