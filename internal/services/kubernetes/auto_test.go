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
	var count atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "PUT" || !strings.HasSuffix(r.URL.Path, "/auto-mode") || r.Header.Get("If-Match") != `"policy-2"` {
			t.Errorf("improper write: %s %s %q", r.Method, r.URL.Path, r.Header.Get("If-Match"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["workerLimit"] != float64(7) || body["deferMinorUntil"] != "2027-02-18T12:00:00.000Z" {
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
	next.DeferMinorUntil = types.StringValue("2027-02-18T04:00:00-08:00")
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
