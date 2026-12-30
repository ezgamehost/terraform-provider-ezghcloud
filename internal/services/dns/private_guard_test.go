package dns

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const testPrivateZone = "pzn_aaaaaaaaaaaa"

func privateTestClient(t *testing.T, handler http.HandlerFunc) *client.Client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return client.New(client.Config{
		OrganizationID: "org_aaaaaaaaaaaa",
		Endpoints:      map[string]string{service: s.URL, networkService: s.URL},
	})
}

func privateTestRecord(t *testing.T) privateRecordModel {
	t.Helper()
	values, d := types.SetValueFrom(t.Context(), types.StringType, []string{"10.40.1.8"})
	if d.HasError() {
		t.Fatal(d)
	}
	return privateRecordModel{
		ProjectID: types.StringValue("prj_aaaaaaaaaaaa"), ZoneID: types.StringValue(testPrivateZone),
		Name: types.StringValue("db"), Type: types.StringValue("A"), TTL: types.Int64Value(60), Values: values,
	}
}

func TestPrivateRecordsRefuseCompetingChanges(t *testing.T) {
	for _, tc := range []struct {
		action string
		writes int32
		want   string
	}{
		{"create", 0, "already exists"},
		{"update", 1, "changed since the plan"},
		{"delete", 1, "changed since the plan"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var writes atomic.Int32
			c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "GET":
					w.Header().Set("ETag", fmt.Sprintf(`"r%d"`, writes.Load()+1))
					fmt.Fprintf(w, `{"records":[{"name":"db","type":"A","ttl":%d,"values":["10.40.1.8"]}],"nextCursor":null}`, 60+writes.Load())
				case "POST":
					if writes.Add(1) != 1 || r.Header.Get("If-Match") != `"r1"` {
						t.Error("overwrote a concurrent edit")
					}
					w.WriteHeader(http.StatusPreconditionFailed)
				default:
					t.Errorf("unexpected %s", r.Method)
				}
			})
			resource := privateRecordResource{privateResource{client: c}}
			m := privateTestRecord(t)
			prior, plan := &m, new(m)
			plan.TTL = types.Int64Value(120)
			switch tc.action {
			case "create":
				prior = nil
			case "delete":
				plan = nil
			}
			err := resource.change(t.Context(), prior, plan)
			if err == nil || !strings.Contains(err.Error(), tc.want) || writes.Load() != tc.writes {
				t.Fatalf("writes=%d, got %v, want %q", writes.Load(), err, tc.want)
			}
		})
	}
}

func TestPrivateRecordRequiresConsistentPages(t *testing.T) {
	for _, tc := range []struct{ name, tag, page string }{
		{"no etag", "", `{"records":[],"nextCursor":null}`},
		{"weak etag", `W/"x"`, `{"records":[],"nextCursor":null}`},
		{"missing records", `"one"`, `{"nextCursor":null}`},
		{"null records", `"one"`, `{"records":null,"nextCursor":null}`},
		{"missing cursor", `"one"`, `{"records":[]}`},
		{"empty cursor", `"one"`, `{"records":[],"nextCursor":""}`},
		{"repeated cursor", `"one"`, `{"records":[],"nextCursor":"again"}`},
		{"changed etag", `"two"`, `{"records":[],"nextCursor":null}`},
		{"bad entry", `"one"`, `{"records":[{}],"nextCursor":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("write without a valid read")
				}
				if r.URL.Query().Get("cursor") == "" {
					w.Header().Set("ETag", `"one"`)
					fmt.Fprint(w, `{"records":[],"nextCursor":"again"}`)
					return
				}
				w.Header().Set("ETag", tc.tag)
				fmt.Fprint(w, tc.page)
			})
			m := privateTestRecord(t)
			if _, _, err := m.find(t.Context(), c); err == nil {
				t.Error("invalid response treated as a missing record")
			}
		})
	}
}

func TestPrivateZoneMissingRequiresAuthoritativeList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		page   string
		gone   bool
	}{
		{"hidden", 404, `{}`, false},
		{"denied", 403, `{}`, false},
		{"wrong collection", 200, `{"items":[],"nextCursor":null}`, false},
		{"bad collection", 200, `{"privateZones":[{"slug":"broken"}],"nextCursor":null}`, false},
		{"partial", 200, `{"privateZones":[]}`, false},
		{"still present", 200, `{"privateZones":[{"slug":"pzn_aaaaaaaaaaaa"}],"nextCursor":null}`, false},
		{"gone", 200, `{"privateZones":[],"nextCursor":null}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/private-zones") {
					t.Errorf("unexpected check %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.page)
			})
			res := privateZoneResource{privateResource{client: c}}
			var d diag.Diagnostics
			zone := privateZoneModel{ID: types.StringValue(testPrivateZone), ProjectID: types.StringValue("prj_aaaaaaaaaaaa")}
			gone := res.missing(t.Context(), zone, &client.Error{StatusCode: 404}, &d)
			if gone != tc.gone || d.HasError() == gone {
				t.Fatalf("gone=%v, diagnostics=%v", gone, d)
			}
		})
	}
}

func TestPrivateDNSRejectsDifferentOrganization(t *testing.T) {
	r := privateResource{client: client.New(client.Config{OrganizationID: "org_aaaaaaaaaaaa"})}
	var d diag.Diagnostics
	if r.ready(&d, types.StringValue("org_bbbbbbbbbbbb")) || !d.HasError() {
		t.Fatal("allowed access using the wrong organization")
	}
}
