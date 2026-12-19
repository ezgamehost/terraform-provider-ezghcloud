package lake

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	testOrg         = "org_111111111111"
	testProject     = "prj_222222222222"
	testBucket      = "tbk_333333333333"
	testOp          = "019c4d97-0c33-71de-8f8a-d0df31a555aa"
	testOrgUUID     = "019c4d97-0c33-71de-8f8a-d0df31a555bb"
	testProjectUUID = "019c4d97-0c33-71de-8f8a-d0df31a555cc"
	testResource    = "ezgh:us-west-1:" + testOrg + ":" + testProject + ":" + testBucket
)

func fixtureClient(t *testing.T, fn http.HandlerFunc) *client.Client {
	t.Helper()
	srv := httptest.NewServer(fn)
	t.Cleanup(srv.Close)
	return client.New(client.Config{OrganizationID: testOrg, Token: "fixture", Endpoints: map[string]string{"lake": srv.URL, "orgs": srv.URL}})
}

func bucketState(t *testing.T, r *catalogResource, m *bucketModel) tfsdk.State {
	t.Helper()
	var schema resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
	s := tfsdk.State{Schema: schema.Schema}
	if d := s.Set(t.Context(), m); d.HasError() {
		t.Fatal(d)
	}
	return s
}

func bucketFixture() *bucketModel {
	m := &bucketModel{}
	m.ID, m.Org, m.Project = types.StringValue(testBucket), types.StringValue(testOrg), types.StringValue(testProject)
	m.Name, m.Region, m.Status = types.StringValue("events"), types.StringValue("us-west-1"), types.StringValue("active")
	m.Mode, m.BucketID = types.StringValue("customer"), types.StringValue("bkt_444444444444")
	m.Timeout = types.StringValue("30m")
	return m
}

func TestReadRequiresConfirmedAbsence(t *testing.T) {
	root := client.OrgPath(testOrg, "projects", testProject)
	for _, condition := range []string{"credential revoked", "project hidden", "list denied", "listed on next page", "list malformed", "confirmed missing"} {
		t.Run(condition, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected write")
				}
				switch r.URL.Path {
				case root + "/table-buckets/" + testBucket:
					if condition == "credential revoked" {
						w.WriteHeader(401)
						return
					}
					w.WriteHeader(404)
					_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"TableBucket not found"}}`))
				case root:
					if condition == "project hidden" {
						w.WriteHeader(404)
						return
					}
					_, _ = w.Write([]byte(`{"slug":"prj_222222222222"}`))
				case root + "/table-buckets":
					switch condition {
					case "list denied":
						w.WriteHeader(403)
					case "list malformed":
						_, _ = w.Write([]byte(`{"tableBuckets":[]}`))
					case "listed on next page":
						if r.URL.Query().Get("cursor") == "" {
							_, _ = w.Write([]byte(`{"tableBuckets":[{"id":"tbk_aaaaaaaaaaaa"}],"nextCursor":"another"}`))
						} else {
							_, _ = w.Write([]byte(`{"tableBuckets":[{"id":"tbk_333333333333"}],"nextCursor":null}`))
						}
					default:
						_, _ = w.Write([]byte(`{"tableBuckets":[],"nextCursor":null}`))
					}
				default:
					t.Errorf("unexpected read %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			r := &catalogResource{kind: bucketKind, client: c}
			s := bucketState(t, r, bucketFixture())
			resp := resource.ReadResponse{State: s}
			r.Read(t.Context(), resource.ReadRequest{State: s}, &resp)
			if condition == "confirmed missing" {
				if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
					t.Fatalf("confirmed absence retained: %v", resp.Diagnostics)
				}
			} else if !resp.Diagnostics.HasError() || !resp.State.Raw.Equal(s.Raw) {
				t.Fatalf("unconfirmed absence lost the previous state: %v", resp.Diagnostics)
			}
		})
	}
}

func TestInterruptedCreateRetainsIdentity(t *testing.T) {
	// The response Location uses an organization UUID, even on requests
	// authenticated using a prefixed organization ID.
	loc := client.OrgPath(testOrgUUID, "operations", testOp)
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("must not poll a cancelled or redirected operation: %s", r.URL.Path)
		w.WriteHeader(401)
	})
	r := &catalogResource{kind: bucketKind, client: c}
	op := accepted{ID: testOp, Type: "CreateTableBucket", OrganizationID: testOrgUUID, ProjectID: testProjectUUID}
	op.Target.ResourceName = testResource
	raw, _ := json.Marshal(op)
	for _, location := range []string{loc, "https://attacker.invalid" + loc} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		m := bucketFixture()
		m.ID = types.StringUnknown()
		m.BucketName = types.StringUnknown()
		state := bucketState(t, r, m)
		var d diag.Diagnostics
		out := &client.Response{StatusCode: 202, Body: raw, Header: http.Header{"Location": {location}, "Retry-After": {"2"}}}
		err := r.await(ctx, out, "CreateTableBucket", m, &state, &d)
		if err == nil || d.HasError() || !state.Raw.IsFullyKnown() {
			t.Fatalf("operation did not retain state: %v %v", err, d)
		}
		if location == loc && !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %v", err)
		}
		if location != loc && !strings.Contains(err.Error(), "Location") {
			t.Fatalf("untrusted Location: %v", err)
		}
		var saved bucketModel
		if d := state.Get(t.Context(), &saved); d.HasError() || saved.ID.ValueString() != testBucket || saved.OperationID.ValueString() != testOp || !saved.BucketName.IsNull() {
			t.Fatalf("invalid interrupted state: %v %v", saved, d)
		}
	}
}

func TestMaintenanceCompareAndSwap(t *testing.T) {
	for _, failure := range []string{"concurrent change", "etag missing", "precondition failed"} {
		t.Run(failure, func(t *testing.T) {
			puts := 0
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					if failure != "etag missing" {
						w.Header().Set("ETag", `"read-version"`)
					}
					p := policy{History: 24, Target: 128}
					if failure == "concurrent change" {
						p.Target = 64
					}
					_ = json.NewEncoder(w).Encode(p)
					return
				}
				puts++
				if r.Header.Get("If-Match") != `"read-version"` {
					t.Error("missing precondition")
				}
				w.WriteHeader(412)
			})
			r := &catalogResource{kind: tableKind, client: c}
			old := tableModel{}
			old.Project = types.StringValue(testProject)
			old.ID = types.StringValue("ltb_aaaaaaaaaaaa")
			old.History, old.Target = types.Int64Value(24), types.Int64Value(128)
			next := old
			next.History = types.Int64Value(72)
			err := r.maintenance(t.Context(), &next, &old)
			want := 0
			if failure == "precondition failed" {
				want = 1
			}
			if err == nil || puts != want {
				t.Fatalf("unexpected writes %d, error %v", puts, err)
			}
		})
	}
}

func TestSchemaChanges(t *testing.T) {
	old := []column{{Name: "ts", Type: "timestamptz", Required: true, FieldID: 1}, {Name: "id", Type: "long", FieldID: 2}}
	if err := validColumns(old, "ts"); err != nil {
		t.Fatal(err)
	}
	before := append([]column(nil), old...)
	for _, change := range [][]column{
		{old[0]}, {old[1], old[0]}, {old[0], {Name: "id", Type: "string"}},
		{old[0], {Name: "id", Type: "long", Required: true}},
		{old[0], old[1], {Name: "kind", Type: "string", Required: true}},
	} {
		if compatible(before, change) == nil {
			t.Errorf("accepted an incompatible change: %v", change)
		}
	}
	if err := compatible(before, append(old, column{Name: "cost", Type: "decimal(38,6)"})); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"decimal(39,0)", "decimal(3,4)", "decimal(0,0)", "timestamp", "float", "binary"} {
		if validType(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if validColumns(old, "id") == nil || validColumns(old, "missing") == nil || validColumns(append(old, old[0]), "") == nil {
		t.Fatal("accepted invalid partition or duplicate column")
	}
}

func TestLakeImportRequiresCanonicalProject(t *testing.T) {
	for _, k := range []kind{bucketKind, namespaceKind, tableKind} {
		r := &catalogResource{kind: k}
		var schema resource.SchemaResponse
		r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
		resp := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema}}
		r.ImportState(t.Context(), resource.ImportStateRequest{ID: testOrg + "/" + testProjectUUID + "/" + k.prefix + "_111111111111"}, &resp)
		if !resp.Diagnostics.HasError() || resp.Diagnostics[0].Summary() != "Invalid import identifier" {
			t.Errorf("%s did not reject a UUID project before writing state: %v", k.name, resp.Diagnostics)
		}
	}
}

func TestFinishedCreateAndExpiredOperationKeepLiveResource(t *testing.T) {
	root := client.OrgPath(testOrg, "projects", testProject, "table-buckets", testBucket)
	c := fixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case root:
			_ = json.NewEncoder(w).Encode(record{
				ID: testBucket, Name: "events", OrganizationID: testOrg, ProjectID: testProject, Region: "us-west-1",
				ResourceName: testResource, Status: "changing", StorageMode: "managed",
			})
		case client.OrgPath(testOrg, "operations", testOp):
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Operation expired"}}`))
		default:
			t.Errorf("unexpected request %s", req.URL.Path)
		}
	})
	r := &catalogResource{kind: bucketKind, client: c}
	m := bucketFixture()
	m.Mode = types.StringValue("managed")
	m.BucketID = types.StringNull()
	m.OperationID = types.StringValue(testOp)
	s := bucketState(t, r, m)
	var d diag.Diagnostics
	r.finishCreate(t.Context(), m, &s, &d)
	if d.HasError() || d.WarningsCount() != 1 || m.ID.ValueString() != testBucket || m.Status.ValueString() != "changing" {
		t.Fatalf("tainted a completed create: %v", d)
	}
	resp := resource.ReadResponse{State: s}
	r.Read(t.Context(), resource.ReadRequest{State: s}, &resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 || !resp.State.Raw.Equal(s.Raw) {
		t.Fatalf("expired operation hid a live table bucket: %v", resp.Diagnostics)
	}
}

func TestLakeRefusesDeleteAfterWriterChange(t *testing.T) {
	const id = "ltb_aaaaaaaaaaaa"
	for _, preview := range []bool{false, true} {
		for _, status := range []string{"managed", "unknown"} {
			c := fixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method != "GET" || req.URL.Path != client.ProjectPath(testOrg, testProject, "tables", id) {
					t.Errorf("attempted to transfer or remove a writer: %s %s", req.Method, req.URL.Path)
					w.WriteHeader(409)
					return
				}
				v := record{
					ID: id, Name: "derived", OrganizationID: testOrg, ProjectID: testProject, Region: "us-west-1",
					ResourceName: "ezgh:us-west-1:" + testOrg + ":" + testProject + ":" + id, Status: "active", StorageMode: "managed",
					TableBucketID: testBucket, NamespaceID: "lns_222222222222", NamespaceName: "app",
					tableSchema: tableSchema{Columns: []column{{Name: "id", Type: "long", FieldID: 1}}},
					WritePolicy: &writePolicy{Mode: "replaceAll"}, WriterStatus: status, WriterGeneration: 2,
				}
				if status == "managed" {
					owner := "lpl_aaaaaaaaaaaa"
					v.WriterPipelineID = &owner
				}
				_ = json.NewEncoder(w).Encode(v)
			})
			r := &catalogResource{kind: tableKind, client: c, preview: preview}
			var schema resource.SchemaResponse
			r.Schema(t.Context(), resource.SchemaRequest{}, &schema)
			imp := resource.ImportStateResponse{State: tfsdk.State{Schema: schema.Schema, Raw: tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), nil)}}
			r.ImportState(t.Context(), resource.ImportStateRequest{ID: testOrg + "/" + testProject + "/" + id}, &imp)
			if imp.Diagnostics.HasError() {
				t.Fatal(imp.Diagnostics)
			}
			resp := resource.DeleteResponse{State: imp.State}
			r.Delete(t.Context(), resource.DeleteRequest{State: imp.State}, &resp)
			if !resp.Diagnostics.HasError() || !resp.State.Raw.Equal(imp.State.Raw) {
				t.Fatal("lost a table with a writer")
			}
		}
	}
}
