package lake_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

const (
	connectionID   = "lpc_o1b2j3e4c5t6"
	connectionPath = root + "/pipeline-connections/" + connectionID
	pipelineID     = "lpl_p1p2p3p4p5p6"
	pipelinePath   = root + "/pipelines/" + pipelineID
	created        = "2026-12-18T06:30:00.000Z"
)

// Each test supplies only the exact public routes it needs. Unexpected
// requests, including launches, data reads and grant transfers, fail the test.
type previewAPI struct {
	sync.Mutex
	t       *testing.T
	route   func(http.ResponseWriter, *http.Request, []byte) bool
	ops     map[string]object
	keys    map[string]bool
	changes []string
}

func previewServer(t *testing.T, api *previewAPI) string {
	t.Helper()
	api.t = t
	api.ops = map[string]object{}
	api.keys = map[string]bool{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	t.Setenv("EZGHCLOUD_API_TOKEN", "fixture")
	t.Setenv("EZGHCLOUD_ORGANIZATION_ID", org)
	return fmt.Sprintf(`provider "ezghcloud" {
  endpoints = {lake = %[1]q, orgs = %[1]q, warehouse = %[1]q}
}
`, srv.URL)
}

func writeAPI(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func (f *previewAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	body, err := io.ReadAll(r.Body)
	if err != nil || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Request-Id") == "" ||
		(r.Method == "GET" || r.Method == "DELETE") && len(body) > 0 {
		f.t.Errorf("bad request envelope for %s %s", r.Method, r.URL.Path)
		w.WriteHeader(400)
		return
	}
	if r.Method == "POST" {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || f.keys[key] {
			f.t.Error("missing or reused idempotency key")
		}
		f.keys[key] = true
	}
	if r.Method == "GET" && f.ops[r.URL.Path] != nil {
		writeAPI(w, 200, f.ops[r.URL.Path])
		return
	}
	if r.Method != "GET" {
		f.changes = append(f.changes, r.Method+" "+r.URL.Path)
	}
	if !f.route(w, r, body) {
		f.t.Errorf("unexpected public request or payload for %s %s", r.Method, r.URL.Path)
		writeAPI(w, 400, object{"error": object{"code": "invalid_request", "message": "Wrong request"}})
	}
}

func publicItem(id, name, status string) object {
	return object{
		"id": id, "slug": id, "resourceName": "ezgh:us-west-1:" + org + ":" + project + ":" + id,
		"organizationId": org, "projectId": project, "name": name, "region": "us-west-1", "status": status,
		"createdAt": created, "updatedAt": created,
	}
}

func (f *previewAPI) accept(w http.ResponseWriter, id, typ, event string) {
	opID := fmt.Sprintf("019c4d97-0c33-71de-8f8a-%012d", len(f.ops)+1)
	loc := "/v1/organizations/" + orgUUID + "/operations/" + opID
	op := object{"id": opID, "organizationId": orgUUID, "projectId": projectUUID, "status": "queued", "type": event,
		"target": object{"id": "019c4d97-0c33-71de-8f8a-00cdeedf4077", "type": typ, "resourceName": "ezgh:us-west-1:" + org + ":" + project + ":" + id},
	}
	w.Header().Set("Location", loc)
	w.Header().Set("Retry-After", "0")
	writeAPI(w, http.StatusAccepted, op)
	op["status"] = "succeeded"
	f.ops[loc] = op
}
