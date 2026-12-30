package dns

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	testPrivateProject = "prj_aaaaaaaaaaaa"
	testRecipient      = "prj_bbbbbbbbbbbb"
	testPrivateVPC     = "vpc_aaaaaaaaaaaa"
	testAssociation    = "pza_aaaaaaaaaaaa"
	testOrgPath        = "/v1/organizations/org_aaaaaaaaaaaa"
	testProjectPath    = testOrgPath + "/projects/" + testPrivateProject
	testZonePath       = testProjectPath + "/private-zones/" + testPrivateZone
)

func privateState(t *testing.T, r resource.Resource, model any) tfsdk.State {
	t.Helper()
	var sr resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
	s := tfsdk.State{Schema: sr.Schema}
	if d := s.Set(t.Context(), model); d.HasError() {
		t.Fatal(d)
	}
	return s
}

func testShare() privateShareModel {
	return privateShareModel{
		ID: types.StringValue(testPrivateZone + "/" + testRecipient), ProjectID: types.StringValue(testPrivateProject),
		ZoneID: types.StringValue(testPrivateZone), RecipientProjectID: types.StringValue(testRecipient), Status: types.StringValue("revoking"),
	}
}

func TestPrivateShareResumesOnlyMatchingWithdrawal(t *testing.T) {
	const opID = "01990000-0000-7000-8000-000000000001"
	const unshare = "UnsharePrivateZone"
	for _, tc := range []struct {
		name, conflictID, opType, zone, final string
		polls                                 int32
		success                               bool
	}{
		{"resumed", opID, unshare, testPrivateZone, "succeeded", 2, true},
		{"failed", opID, unshare, testPrivateZone, "failed", 2, false},
		{"different operation", opID, "DisassociatePrivateZone", testPrivateZone, "succeeded", 1, false},
		{"different zone", opID, unshare, "pzn_bbbbbbbbbbbb", "succeeded", 1, false},
		{"invalid operation ID", "../other", unshare, testPrivateZone, "succeeded", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deletes, polls atomic.Int32
			c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "0")
				switch r.Method + " " + r.URL.Path {
				case "DELETE " + testZonePath + "/shares/" + testRecipient:
					deletes.Add(1)
					w.WriteHeader(409)
					fmt.Fprintf(w, `{"error":{"code":"operation_in_progress","operationId":%q}}`, tc.conflictID)
				case "GET " + testOrgPath + "/operations/" + opID:
					status := "running"
					if polls.Add(1) > 1 {
						status = tc.final
					}
					fmt.Fprintf(w, `{"id":%q,"type":%q,"status":%q,"target":{"id":"01990000-0000-7000-8000-000000000002","type":"PrivateZone","resourceName":"ezgh::org_aaaaaaaaaaaa:prj_aaaaaaaaaaaa:%s"}}`, opID, tc.opType, status, tc.zone)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(404)
				}
			})
			r := &privateShareResource{privateResource{client: c}}
			var resp resource.DeleteResponse
			r.Delete(t.Context(), resource.DeleteRequest{State: privateState(t, r, testShare())}, &resp)
			if tc.success == resp.Diagnostics.HasError() || deletes.Load() != 1 || polls.Load() != tc.polls {
				t.Fatalf("deletes=%d polls=%d diagnostics=%v", deletes.Load(), polls.Load(), resp.Diagnostics)
			}
		})
	}
}

// A deleted zone or VPC removes its children. Only a successful project list
// proving the parent is absent may turn the child collection's 404 into success.
func TestPrivateChildrenAfterParentRemoval(t *testing.T) {
	for _, kind := range []string{"record", "share", "association"} {
		for _, tc := range []struct {
			name   string
			status int
			gone   bool
		}{
			{"removed", 200, true},
			{"still present", 200, false},
			{"denied", 403, false},
			{"hidden", 404, false},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				parent, collection, slug := testProjectPath+"/private-zones", "privateZones", testPrivateZone
				if kind == "association" {
					parent, collection, slug = testProjectPath+"/vpcs", "vpcs", testPrivateVPC
				}
				var checks atomic.Int32
				c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method == "GET" && r.URL.Path == parent {
						checks.Add(1)
						w.WriteHeader(tc.status)
						if tc.status != 200 {
							return
						}
						if r.URL.Query().Get("cursor") == "" {
							fmt.Fprintf(w, `{%q:[],"nextCursor":"more"}`, collection)
							return
						}
						list := "[]"
						if !tc.gone {
							list = fmt.Sprintf(`[{"slug":%q}]`, slug)
						}
						fmt.Fprintf(w, `{%q:%s,"nextCursor":null}`, collection, list)
						return
					}
					switch r.URL.Path {
					case testZonePath + "/records", testZonePath + "/shares", testZonePath + "/shares/" + testRecipient,
						testProjectPath + "/private-zone-associations/" + testAssociation, testProjectPath + "/vpcs/" + testPrivateVPC + "/private-zone-associations":
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL)
					}
					w.WriteHeader(404)
				})
				base := privateResource{client: c}
				var r resource.Resource
				var model any
				switch kind {
				case "record":
					r, model = &privateRecordResource{base}, privateTestRecord(t)
				case "share":
					r, model = &privateShareResource{base}, testShare()
				case "association":
					r, model = &associationResource{base}, associationModel{ID: types.StringValue(testAssociation), ProjectID: types.StringValue(testPrivateProject), VPCID: types.StringValue(testPrivateVPC)}
				}
				state := privateState(t, r, model)
				read := resource.ReadResponse{State: state}
				r.Read(t.Context(), resource.ReadRequest{State: state}, &read)
				var del resource.DeleteResponse
				r.Delete(t.Context(), resource.DeleteRequest{State: state}, &del)
				wantChecks := int32(2) // one list on refresh and another on destroy
				if tc.status == 200 {
					wantChecks *= 2 // both pages on each list
				}
				if read.State.Raw.IsNull() != tc.gone || read.Diagnostics.HasError() == tc.gone || del.Diagnostics.HasError() == tc.gone || checks.Load() != wantChecks {
					t.Fatalf("checks=%d state removed=%t read=%v delete=%v", checks.Load(), read.State.Raw.IsNull(), read.Diagnostics, del.Diagnostics)
				}
			})
		}
	}
}

func TestPrivateChangeRestartsInvalidCursorOnce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ttl          int
		invalidScans int32
		writeStatus  int
	}{
		{"unrelated change", 60, 1, 200},
		{"same record changed", 61, 1, 0},
		{"cursor invalid twice", 60, 2, 0},
		{"invalid cursor then stale ETag", 60, 1, 412},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scans, writes atomic.Int32
			c := privateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					writes.Add(1)
					if r.Header.Get("If-Match") != `"r2"` {
						t.Error("write used a stale revision")
					}
					if tc.writeStatus != 200 {
						w.WriteHeader(412)
						return
					}
					fmt.Fprint(w, `{"revision":"3","deliveryStatus":"pending"}`)
					return
				}
				q := r.URL.Query()
				if r.Method != "GET" || q.Get("limit") != "100" {
					t.Errorf("wrong page request %s %s", r.Method, r.URL)
				}
				if q.Get("cursor") == "" {
					scans.Add(1)
				}
				n := scans.Load()
				if n > 2 {
					t.Error("exceeded retry budget")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("ETag", fmt.Sprintf(`"r%d"`, n))
				cursor := "next/+==" + strconv.Itoa(int(n))
				switch q.Get("cursor") {
				case "":
					fmt.Fprintf(w, `{"records":[],"nextCursor":%q}`, cursor)
				case cursor:
					if n <= tc.invalidScans {
						w.WriteHeader(400)
						fmt.Fprint(w, `{"error":{"code":"invalid_cursor"}}`)
						return
					}
					fmt.Fprintf(w, `{"records":[{"name":"db","type":"A","ttl":%d,"values":["10.40.1.8"]}],"nextCursor":null}`, tc.ttl)
				default:
					t.Error("stale or corrupted signed cursor")
					w.WriteHeader(400)
				}
			})
			m := privateTestRecord(t)
			next := m
			next.TTL = types.Int64Value(120)
			r := privateRecordResource{privateResource{client: c}}
			err := r.change(t.Context(), &m, &next)
			var expectedWrites int32
			if tc.writeStatus != 0 {
				expectedWrites = 1
			}
			if (err == nil) != (tc.writeStatus == 200) || writes.Load() != expectedWrites || scans.Load() != 2 {
				t.Fatalf("scans=%d writes=%d err=%v", scans.Load(), writes.Load(), err)
			}
		})
	}
}
