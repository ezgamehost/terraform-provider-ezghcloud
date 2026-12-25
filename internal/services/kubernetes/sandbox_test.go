package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	testCluster = "kcl_123456789abc"
	testProfile = "ksp_123456789abc"
	testUID     = "0199a3c2-5b1e-7d40-9f3a-2c8e6b1d4f70"
)

func namespacePlan(ctx context.Context) sandboxProfileModel {
	return sandboxProfileModel{
		ID: types.StringUnknown(), ProjectID: types.StringValue("prj_test"), ClusterID: types.StringValue(testCluster),
		Name: types.StringValue("jobs"), Scope: types.StringValue("Namespace"), Namespace: types.StringValue("media"),
		MatchLabels: mapValue(ctx, map[string]string{"example.com/job": ""}), Tags: mapValue(ctx, nil),
		ImagePullBotID: types.StringValue("bot_123456789abc"), SubnetID: types.StringValue("sbn_123456789abc"),
		MaxPods: types.Int64Value(2), CompletedPodRetentionSeconds: types.Int64Value(0),
		AdmissionEnabled: types.BoolValue(true), OperationTimeout: types.StringValue("1m"),
	}
}

// Never return a failed activation from Create. Terraform taints partial
// creates and a replacement would discard the ID used by the launch grant.
func TestSandboxProfileMustBeCreatedPaused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := &sandboxProfileResource{client: testClient(t, func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected %s before a paused apply", req.Method)
		w.WriteHeader(400)
	})}
	m := namespacePlan(ctx)
	p := asState(t, r, &m)
	plan := tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: p.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "admission_enabled = false") {
		t.Fatalf("expected instructions to apply paused: %v", resp.Diagnostics)
	}
}

func TestSandboxProfileActivationDenied(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["namespace"] != "media" ||
				!reflect.DeepEqual(body["matchLabels"], map[string]any{"example.com/job": ""}) || body["admissionEnabled"] != nil {
				t.Errorf("wrong create request %v, %v", body, err)
			}
			w.Header().Set("Location", "/v1/organizations/org_test/operations/create")
			w.WriteHeader(202)
			fmt.Fprintf(w, `{"id":"create","target":{"resourceName":"ezgh:us-west-1:org_test:prj_test:%s"}}`, testProfile)
		case "GET":
			if strings.HasSuffix(r.URL.Path, "/operations/create") {
				fmt.Fprint(w, `{"status":"succeeded"}`)
				return
			}
			w.Header().Set("ETag", `"profile-1"`)
			fmt.Fprintf(w, `{"slug":%q,"resourceName":"ezgh:us-west-1:org_test:prj_test:%s","cluster":%q,
				"name":"jobs","scope":"Namespace","namespace":"media","namespaceUid":%q,"matchLabels":{"example.com/job":""},
				"subnet":"sbn_123456789abc","imagePullBot":"bot_123456789abc","status":"active","generation":1,
				"admissionEnabled":false,"tags":{},"activePods":0,"completedPodRetentionSeconds":0,"maxPods":2}`, testProfile, testProfile, testCluster, testUID)
		case "PATCH":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, map[string]any{"admissionEnabled": true}) || r.Header.Get("If-Match") != `"profile-1"` {
				t.Errorf("wrong activation %v %v", body, err)
			}
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":{"code":"access_denied","message":"not for display","permission":"kubernetes.sandboxProfiles.update"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	})
	r := &sandboxProfileResource{client: c}
	m := namespacePlan(ctx)
	m.AdmissionEnabled = types.BoolValue(false)
	p := asState(t, r, &m)
	resp := resource.CreateResponse{State: tfsdk.State{Schema: p.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if d := resp.State.Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	m.AdmissionEnabled = types.BoolValue(true)
	planned := asState(t, r, &m)
	u := resource.UpdateResponse{State: resp.State}
	r.Update(ctx, resource.UpdateRequest{State: resp.State, Plan: tfsdk.Plan{Schema: p.Schema, Raw: planned.Raw}}, &u)
	if !u.Diagnostics.HasError() || strings.Contains(u.Diagnostics.Errors()[0].Detail(), "not for display") {
		t.Fatalf("expected safe denial: %v", u.Diagnostics)
	}
	var got sandboxProfileModel
	if d := u.State.Get(ctx, &got); d.HasError() || got.ID.ValueString() != testProfile || got.NamespaceUID.ValueString() != testUID ||
		got.AdmissionEnabled.ValueBool() || got.OperationID.ValueString() != "create" || got.ETag.ValueString() != `"profile-1"` {
		t.Fatalf("lost paused profile: %v %#v", d, got)
	}
}

func TestSandboxSchedulingGuardrails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name, savedTag      string
		available, eligible bool
		want                string
	}{
		{"missing tag", "", true, true, "new plan"},
		{"new generation", `"cluster-0"`, true, true, "new plan"},
		{"unavailable inventory", `"cluster-1"`, false, true, "affected workloads"},
		{"default blocked", `"cluster-1"`, true, false, "Enable a Cluster profile"},
		{"server race", `"cluster-1"`, true, true, "new plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					w.Header().Set("ETag", `"cluster-1"`)
					fmt.Fprintf(w, `{"mode":"OptIn","status":"active","generation":1,"eligible":true,"defaultEligible":%t,"defaultReason":"Enable a Cluster profile","impactAvailable":%t,"affectedWorkloads":[],"preservedStatefulSets":[]}`, tc.eligible, tc.available)
					return
				}
				if tc.name != "server race" || r.Method != "PATCH" || r.Header.Get("If-Match") != tc.savedTag {
					t.Errorf("unreviewed %s with tag %q", r.Method, r.Header.Get("If-Match"))
				}
				w.WriteHeader(412)
				fmt.Fprint(w, `{"error":{"code":"precondition_failed","message":"New generation"}}`)
			})
			r := &sandboxSchedulingResource{client: c}
			m := sandboxSchedulingModel{ClusterID: types.StringValue(testCluster), ProjectID: types.StringValue("prj_test")}
			m.fill(ctx, c, schedulingView{Mode: "OptIn", Status: "active", Generation: 1}, tc.savedTag)
			old := asState(t, r, &m)
			m.Mode = types.StringValue("Default")
			p := asState(t, r, &m)
			resp := resource.UpdateResponse{State: old}
			r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}, State: old}, &resp)
			if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), tc.want) {
				t.Errorf("want error containing %q, got %v", tc.want, resp.Diagnostics)
			}
		})
	}
}

func TestSandboxProfilePauseReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/sandbox-scheduling") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("ETag", `"cluster-3"`)
		fmt.Fprint(w, `{"mode":"Default","status":"active","generation":3,"eligible":true,"defaultEligible":true,"impactAvailable":true,"affectedWorkloads":["media/Deployment/jobs"],"preservedStatefulSets":["data/StatefulSet/store"]}`)
	})
	r := &sandboxProfileResource{client: c}
	m := namespacePlan(ctx)
	m.ID = types.StringValue(testProfile)
	old := asState(t, r, &m)
	m.AdmissionEnabled = types.BoolValue(false)
	p := asState(t, r, &m)
	resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{State: old, Plan: resp.Plan}, &resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
		t.Fatalf("missing pause review: %v", resp.Diagnostics)
	}
	for _, want := range []string{"media/Deployment/jobs", "data/StatefulSet/store", "queue"} {
		if !strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), want) {
			t.Errorf("missing %s in %v", want, resp.Diagnostics)
		}
	}
}
func TestSandboxProfileMissingEndpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name, msg        string
		cluster, project int
		forget           bool
	}{
		{"route missing", "Route not found", 200, 200, false},
		{"profile removed", "Sandbox profile not found", 200, 200, true},
		{"cluster removed", "Cluster not found", 404, 200, true},
		{"project inaccessible", "Sandbox profile not found", 200, 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				code := 404
				if strings.HasSuffix(r.URL.Path, "/"+testCluster) {
					code = tc.cluster
				}
				if strings.HasSuffix(r.URL.Path, "/prj_test") {
					code = tc.project
				}
				w.WriteHeader(code)
				fmt.Fprintf(w, `{"error":{"code":"not_found","message":%q}}`, tc.msg)
			})
			r := &sandboxProfileResource{client: c}
			m := namespacePlan(ctx)
			m.ID, m.OrganizationID, m.Status, m.ETag = types.StringValue(testProfile), types.StringValue(c.OrganizationID), types.StringValue("active"), types.StringValue(`"profile-1"`)
			old := asState(t, r, &m)
			read := resource.ReadResponse{State: old}
			r.Read(ctx, resource.ReadRequest{State: old}, &read)
			if read.Diagnostics.HasError() == tc.forget || read.State.Raw.IsNull() != tc.forget {
				t.Errorf("unexpected read: %v", read.Diagnostics)
			}
			for _, status := range []string{"active", "deleting"} {
				m.Status = types.StringValue(status)
				old = asState(t, r, &m)
				del := resource.DeleteResponse{State: old}
				r.Delete(ctx, resource.DeleteRequest{State: old}, &del)
				if del.Diagnostics.HasError() == tc.forget {
					t.Errorf("unexpected %s delete: %v", status, del.Diagnostics)
				}
			}
		})
	}
}

func TestSandboxSchedulingMissingEndpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name             string
		cluster, project int
		forget           bool
	}{
		{"older endpoint", 200, 200, false},
		{"inaccessible project", 404, 403, false},
		{"cluster removed", 404, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected write %s", r.Method)
				}
				status := 404
				switch {
				case strings.HasSuffix(r.URL.Path, "/"+testCluster):
					status = tc.cluster
				case strings.HasSuffix(r.URL.Path, "/prj_test"):
					status = tc.project
				}
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":{"code":"not_found","message":"Unavailable"}}`)
			})
			r := &sandboxSchedulingResource{client: c}
			m := sandboxSchedulingModel{ClusterID: types.StringValue(testCluster), ProjectID: types.StringValue("prj_test")}
			m.fill(ctx, c, schedulingView{Mode: "Default", Status: "active", Generation: 1}, `"cluster-1"`)
			old := asState(t, r, &m)
			resp := resource.ReadResponse{State: old}
			r.Read(ctx, resource.ReadRequest{State: old}, &resp)
			if resp.Diagnostics.HasError() == tc.forget || resp.State.Raw.IsNull() != tc.forget {
				t.Errorf("read ignored endpoint or visibility failure: %v, absent=%v", resp.Diagnostics, resp.State.Raw.IsNull())
			}
			del := resource.DeleteResponse{State: old}
			r.Delete(ctx, resource.DeleteRequest{State: old}, &del)
			if del.Diagnostics.HasError() == tc.forget {
				t.Errorf("release ignored endpoint or visibility failure: %v", del.Diagnostics)
			}
		})
	}
}
func TestSandboxProfileRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH":
			if r.Header.Get("If-Match") != `"profile-2"` {
				t.Errorf("changed a generation the plan didn't cover: %q", r.Header.Get("If-Match"))
			}
			w.Header().Set("Location", "/v1/organizations/org_test/operations/resize")
			w.WriteHeader(202)
			fmt.Fprint(w, `{"id":"resize","status":"queued"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/operations/resize"):
			fmt.Fprint(w, `{"status":"failed","error":{"code":"sandbox_launch_denied","message":"Check the cluster Bot grants"}}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/"+testProfile):
			w.Header().Set("ETag", `"profile-4"`)
			fmt.Fprintf(w, `{"slug":%q,"resourceName":"ezgh:us-west-1:org_test:prj_test:%s","cluster":%q,
				"name":"jobs","scope":"Namespace","namespace":"media","namespaceUid":%q,"matchLabels":{"example.com/job":""},
				"subnet":"sbn_123456789abc","imagePullBot":"bot_123456789abc","status":"failed","generation":4,"reason":"Check the cluster Bot grants",
				"admissionEnabled":false,"tags":{},"activePods":1,"completedPodRetentionSeconds":0,"maxPods":2}`, testProfile, testProfile, testCluster, testUID)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	})
	r := &sandboxProfileResource{client: c}
	m := namespacePlan(ctx)
	m.ID, m.ETag = types.StringValue(testProfile), types.StringValue(`"profile-2"`)
	old := asState(t, r, &m)
	m.MaxPods = types.Int64Value(6)
	p := asState(t, r, &m)
	resp := resource.UpdateResponse{State: old}
	r.Update(ctx, resource.UpdateRequest{State: old, Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}}, &resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Check the cluster Bot grants") {
		t.Fatalf("missing operation failure: %v", resp.Diagnostics)
	}
	var got sandboxProfileModel
	if d := resp.State.Get(ctx, &got); d.HasError() || got.MaxPods.ValueInt64() != 2 || got.AdmissionEnabled.ValueBool() ||
		got.ETag.ValueString() != `"profile-4"` || got.OperationID.ValueString() != "resize" || got.Status.ValueString() != "failed" {
		t.Fatalf("lost rolled-back settings: %v, status %s, ETag %s, max_pods %s, admission %s", d, got.Status, got.ETag, got.MaxPods, got.AdmissionEnabled)
	}
}
