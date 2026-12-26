package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestAutoTimeoutAndStateFences(t *testing.T) {
	// not parallel: the first read must finish within 300 ms
	var calls atomic.Int32
	var status atomic.Value
	status.Store("degraded")
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/auto-mode") {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		w.Header().Set("ETag", `"policy-3"`)
		switch status.Load().(string) {
		case "standard":
			fmt.Fprint(w, `{"status":"standard","generation":0,"pools":[]}`)
		case "malformed":
			fmt.Fprint(w, `{"status":"ready","generation":4,"workerLimit":6}`)
		case "unavailable":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":{"code":"not_found","message":"not_found"}}`)
		case "degraded":
			fmt.Fprint(w, `{"status":"degraded","generation":3,"observedGeneration":2,"workerLimit":5,"nodeBot":"bot_123456789abc","pools":[{"name":"general","nodeGroup":"kng_123456789abc","instanceType":"gs-1.large","minSize":2,"maxSize":3},{"name":"large","nodeGroup":"kng_123456789abd","instanceType":"gs-1.xlarge","minSize":0,"maxSize":1}],"conditions":[{"message":"Capacity unavailable.","remedy":"Check subnet room."}]}`)
		}
	})
	r := &clusterResource{client: c}
	m := activeCluster()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	managed := true
	v := clusterView{AutoMode: &managed, Version: "1.38"}
	var d diag.Diagnostics
	r.readAuto(ctx, &m, v, true, &d)
	if d.HasError() || len(d.Warnings()) != 1 || !strings.Contains(d.Warnings()[0].Detail(), "Check subnet room") || m.AutoMode == nil || m.AutoMode.ETag.ValueString() != `"policy-3"` {
		t.Fatalf("readiness and retained state: %v %v", m.AutoMode, d)
	}
	original := m.AutoMode
	for _, s := range []string{"malformed", "unavailable", "standard"} {
		status.Store(s)
		d = nil
		r.readAuto(t.Context(), &m, v, false, &d)
		if !d.HasError() || m.AutoMode != original {
			t.Fatalf("%s caused unconfirmed handoff", s)
		}
	}
	managed = false
	d = nil
	r.readAuto(t.Context(), &m, v, false, &d)
	if d.HasError() || m.AutoMode != nil || calls.Load() != 5 {
		t.Fatalf("handoff: %v %v", m, d)
	}
}

func TestAutoModeConditionalUpdate(t *testing.T) {
	t.Parallel()
	var count atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "PUT" || !strings.HasSuffix(r.URL.Path, "/auto-mode") || r.Header.Get("If-Match") != `"policy-2"` {
			t.Errorf("improper write: %s %s %q", r.Method, r.URL.Path, r.Header.Get("If-Match"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["workerLimit"] != float64(7) || body["deferMinorUntil"] != "2099-02-18T12:00:00.000Z" {
			t.Errorf("body %v: %v", body, err)
		}
		w.WriteHeader(412)
		fmt.Fprint(w, `{"error":{"code":"precondition_failed","message":"stale policy"}}`)
	})
	r := &clusterResource{client: c}
	m := activeCluster()
	prior := autoModeModel{NodeBot: types.StringValue("bot_aaaaaaaaaaaa"), WorkerLimit: types.Int64Value(5), ETag: types.StringValue(`"policy-2"`), Pools: types.MapNull(poolType)}
	m.AutoMode = &prior
	next := prior
	next.DeferMinorUntil = types.StringValue("2099-02-18T04:00:00-08:00")
	next.WorkerLimit = types.Int64Value(7)
	plan := m
	plan.AutoMode = &next
	s, p := asState(t, r, m), asState(t, r, plan)
	response := resource.UpdateResponse{State: s}
	r.Update(t.Context(), resource.UpdateRequest{State: s, Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}}, &response)
	if !response.Diagnostics.HasError() || !strings.Contains(response.Diagnostics.Errors()[0].Detail(), "review a new plan") || count.Load() != 1 || !response.State.Raw.Equal(s.Raw) {
		t.Fatalf("rebased a stale update: %d %v", count.Load(), response.Diagnostics)
	}
	deleteResp := resource.DeleteResponse{State: s}
	r.Delete(t.Context(), resource.DeleteRequest{State: s}, &deleteResp)
	if !deleteResp.Diagnostics.HasError() || count.Load() != 1 {
		t.Fatal("implicit release on delete")
	}
}

func TestAutoCreateFollowup(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"old", "unavailable", "denied", "stalled", "changed"} {
		t.Run(step, func(t *testing.T) {
			var posted, put atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "POST":
					posted.Add(1)
					w.Header().Set("Location", "/v1/organizations/org_test/operations/op1")
					w.WriteHeader(202)
					fmt.Fprint(w, `{"id":"op1","status":"queued","target":{"resourceName":"ezgh:us-west-1:org_test:prj_test:kcl_123456789abc"}}`)
				case strings.Contains(r.URL.Path, "/operations/"):
					fmt.Fprint(w, `{"id":"op1","status":"succeeded"}`)
				case r.Method == "PUT":
					put.Add(1)
					w.WriteHeader(412)
					fmt.Fprint(w, `{"error":{"code":"precondition_failed","message":"stale policy"}}`)
				case strings.HasSuffix(r.URL.Path, "/auto-mode"):
					if step == "unavailable" {
						w.WriteHeader(403)
						fmt.Fprint(w, `{"error":{"code":"forbidden","message":"missing get"}}`)
						return
					}
					status, gen := "ready", 1
					if step == "stalled" {
						status = "degraded"
					}
					if step == "changed" {
						gen = 2
					}
					w.Header().Set("ETag", `"policy"`)
					fmt.Fprintf(w, `{"status":%q,"generation":%d,"observedGeneration":1,"workerLimit":5,"nodeBot":"bot_123456789abc","pools":[{"name":"general","nodeGroup":"kng_123456789abc","instanceType":"gs-1.large","minSize":2,"maxSize":3},{"name":"large","nodeGroup":"kng_123456789abd","instanceType":"gs-1.xlarge","minSize":0,"maxSize":1}]}`, status, gen)
				default:
					fmt.Fprint(w, `{"slug":"kcl_123456789abc","status":"active","autoMode":true,"version":"1.36","endpoint":{"publicAccessCidrs":[]},"logging":{"types":[]}}`)
				}
			})
			m := activeCluster()
			m.ID, m.OperationID, m.OperationTimeout = types.StringUnknown(), types.StringUnknown(), types.StringValue("500ms")
			later := time.Now().AddDate(1, 0, 0).UTC().Format(time.RFC3339)
			if step == "old" {
				later = "2000-01-01T00:00:00Z"
			}
			m.AutoMode = &autoModeModel{NodeBot: types.StringValue("bot_123456789abc"), WorkerLimit: types.Int64Value(5), Pools: types.MapUnknown(poolType), ETag: types.StringUnknown(), DeferMinorUntil: types.StringValue(later)}
			r := &clusterResource{client: c}
			plan := asState(t, r, m)
			resp := resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema}}
			r.Create(t.Context(), resource.CreateRequest{Plan: tfsdk.Plan{Schema: plan.Schema, Raw: plan.Raw}}, &resp)
			if step == "old" {
				if !resp.Diagnostics.HasError() || posted.Load() != 0 {
					t.Fatalf("past deferral was not rejected before creating a cluster: %v", resp.Diagnostics)
				}
				return
			}
			var got clusterModel
			diags := resp.State.Get(t.Context(), &got)
			if diags.HasError() || resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() < 1 || got.ID.ValueString() != "kcl_123456789abc" || got.Status.ValueString() != "active" || got.AutoMode == nil {
				t.Fatalf("post-create failure tainted the cluster: %v %v status %v", resp.Diagnostics, diags, got.Status)
			}
			if step != "unavailable" && got.AutoMode.ETag.ValueString() != `"policy"` {
				t.Fatalf("lost observed policy: %#v", got.AutoMode)
			}
			if (step == "denied") != (put.Load() == 1) {
				t.Fatalf("policy write count %d", put.Load())
			}
		})
	}
}
func TestAutoReadDoesNotWaitForWorkers(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH":
			w.Header().Set("Location", "/v1/organizations/org_test/operations/op1")
			w.WriteHeader(202)
			fmt.Fprint(w, `{"id":"op1","status":"queued","target":{"resourceName":"ezgh:us-west-1:org_test:prj_test:kcl_123456789abc"}}`)
		case strings.Contains(r.URL.Path, "/operations/"):
			fmt.Fprint(w, `{"id":"op1","status":"succeeded"}`)
		case strings.HasSuffix(r.URL.Path, "/auto-mode"):
			w.Header().Set("ETag", `"policy"`)
			fmt.Fprint(w, `{"status":"degraded","generation":2,"observedGeneration":1,"workerLimit":5,"nodeBot":"bot_123456789abc","pools":[{"name":"general","nodeGroup":"kng_123456789abc","instanceType":"gs-1.large","minSize":2,"maxSize":3},{"name":"large","nodeGroup":"kng_123456789abd","instanceType":"gs-1.xlarge","minSize":0,"maxSize":1}]}`)
		default:
			status := "active"
			if reads.Add(1) == 1 {
				status = "updating"
			}
			fmt.Fprintf(w, `{"slug":"kcl_123456789abc","status":%q,"autoMode":true,"version":"1.36","endpoint":{"publicAccessCidrs":[]},"logging":{"types":[]}}`, status)
		}
	})
	m := activeCluster()
	m.OperationID, m.OperationTimeout = types.StringValue("op1"), types.StringValue("300ms")
	r := &clusterResource{client: c}
	state := asState(t, r, m)
	resp := resource.ReadResponse{State: state}
	r.Read(t.Context(), resource.ReadRequest{State: state}, &resp)
	if len(resp.Diagnostics) != 0 || reads.Load() != 2 {
		t.Fatalf("read waited for degraded workers: %v", resp.Diagnostics)
	}
	for _, setting := range []string{"timeout", "public_endpoint"} {
		t.Run(setting, func(t *testing.T) {
			var plan clusterModel
			if d := resp.State.Get(t.Context(), &plan); d.HasError() {
				t.Fatal(d)
			}
			if setting == "timeout" {
				plan.OperationTimeout = types.StringValue("350ms")
			} else {
				plan.PublicAccessCIDRs = listValue(t.Context(), []string{"203.0.113.4/32"})
			}
			p := asState(t, r, plan)
			out := resource.UpdateResponse{State: resp.State}
			r.Update(t.Context(), resource.UpdateRequest{State: resp.State, Plan: tfsdk.Plan{Schema: p.Schema, Raw: p.Raw}}, &out)
			if len(out.Diagnostics) != 0 {
				t.Fatalf("%s update waited for unrelated worker readiness: %v", setting, out.Diagnostics)
			}
		})
	}
}
func TestAutoReplacementRejectedAtPlan(t *testing.T) {
	t.Parallel()
	state := activeCluster()
	state.AutoMode = &autoModeModel{NodeBot: types.StringValue("bot_123456789abc"), WorkerLimit: types.Int64Value(5), Pools: types.MapNull(poolType)}
	for _, key := range []string{"name", "project_id"} {
		plan := state
		if key == "name" {
			plan.Name = types.StringValue("other")
		} else {
			plan.ProjectID = types.StringValue("prj_other")
		}
		if resp := modifyCluster(t, state, plan); !resp.Diagnostics.HasError() {
			t.Errorf("accepted replacement via %s", key)
		}
	}
}
