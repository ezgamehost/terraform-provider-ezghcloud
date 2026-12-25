package network

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func initialNetworkGateway(vpcID types.String) networkGatewayModel {
	return networkGatewayModel{
		ID:              types.StringUnknown(),
		OrganizationID:  types.StringUnknown(),
		ProjectID:       types.StringValue("prj_test"),
		Name:            types.StringValue("main"),
		Description:     types.StringNull(),
		Tags:            types.MapValueMust(types.StringType, map[string]attr.Value{}),
		ResourceName:    types.StringUnknown(),
		Status:          types.StringUnknown(),
		VPCID:           vpcID,
		AttachmentState: types.StringUnknown(),
	}
}

func TestNetworkGatewayImportParsing(t *testing.T) {
	t.Parallel()
	org, project, id, err := parseImport("org_test/prj_test/ngw_abcdefghijkl", "ngw_")
	if err != nil || org != "org_test" || project != "prj_test" || id != "ngw_abcdefghijkl" {
		t.Fatalf("%q %q %q %v", org, project, id, err)
	}
	for _, raw := range []string{"ngw_abcdefghijkl", "org_test//ngw_abcdefghijkl", "org_test/prj_test/vpc_abcdefghijkl", "org_test/prj_test/ngw_short"} {
		if _, _, _, err := parseImport(raw, "ngw_"); err == nil {
			t.Errorf("accepted invalid import %q", raw)
		}
	}
}

func TestNetworkGatewayLifecycleAttachDetachAndDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const vpcA = "vpc_aaaaaaaaaaaa"
	const vpcB = "vpc_bbbbbbbbbbbb"
	const gwID = "ngw_abcdefghijkl"

	var calls []string
	var failAttach bool
	var failDetachInUse bool
	var deleted bool
	var denyParent bool
	wire := networkGatewayWire{
		ID:              "00000000-0000-0000-0000-000000000001",
		Slug:            gwID,
		Name:            "main",
		Tags:            map[string]string{},
		ResourceName:    "ezgh:test:" + gwID,
		Status:          "available",
		AttachmentState: "detached",
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/projects/prj_test") {
			if denyParent {
				w.WriteHeader(404)
				return
			}
			w.Write([]byte(`{"id":"prj_test"}`))
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/network-gateways"):
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing Idempotency-Key on POST")
			}
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if string(body["tags"]) == "null" {
				t.Error("tags must not be null")
			}
			var name string
			json.Unmarshal(body["name"], &name)
			wire.Name = name
			wire.VPC = nil
			wire.AttachmentState = "detached"
			deleted = false
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(wire)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/attach"):
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing Idempotency-Key on POST /attach")
			}
			if failAttach {
				w.WriteHeader(409)
				w.Write([]byte(`{"error":{"code":"vpc_has_gateway","message":"The VPC already has a network gateway"}}`))
				return
			}
			var body struct {
				VPC string `json:"vpc"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			v := body.VPC
			wire.VPC = &v
			wire.AttachmentState = "attached"
			json.NewEncoder(w).Encode(wire)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/detach"):
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing Idempotency-Key on POST /detach")
			}
			if failDetachInUse {
				w.WriteHeader(409)
				w.Write([]byte(`{"error":{"code":"gateway_in_use","message":"Public IPv4 addresses are mapped"}}`))
				return
			}
			wire.VPC = nil
			wire.AttachmentState = "detached"
			json.NewEncoder(w).Encode(wire)
		case r.Method == "PATCH":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if name, ok := body["name"].(string); ok {
				wire.Name = name
			}
			if desc, ok := body["description"]; ok {
				if desc == nil {
					wire.Description = nil
				} else if s, ok := desc.(string); ok {
					wire.Description = &s
				}
			}
			json.NewEncoder(w).Encode(wire)
		case r.Method == "GET":
			if deleted {
				w.WriteHeader(404)
				w.Write([]byte(`{"error":{"code":"not_found"}}`))
				return
			}
			json.NewEncoder(w).Encode(wire)
		case r.Method == "DELETE":
			if wire.AttachmentState != "detached" {
				w.WriteHeader(409)
				w.Write([]byte(`{"error":{"code":"gateway_attached","message":"detach it first"}}`))
				return
			}
			deleted = true
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()

	c := client.New(client.Config{OrganizationID: "org_test", Endpoints: map[string]string{"network": server.URL, "orgs": server.URL}})
	r := &networkGatewayResource{client: c}
	var s resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &s)

	// 1. Create with vpc_id set -> POST + POST /attach.
	plan := tfsdk.Plan{Schema: s.Schema}
	if diags := plan.Set(ctx, initialNetworkGateway(types.StringValue(vpcA))); diags.HasError() {
		t.Fatal(diags)
	}
	created := resource.CreateResponse{State: tfsdk.State{Schema: s.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	var m networkGatewayModel
	created.State.Get(ctx, &m)
	if m.ID.ValueString() != gwID || m.VPCID.ValueString() != vpcA || m.AttachmentState.ValueString() != "attached" {
		t.Fatalf("unexpected state after create: %+v", m)
	}

	// 2. Update metadata only -> PATCH only (no detach/attach).
	calls = nil
	m.Name = types.StringValue("renamed")
	m.Description = types.StringValue("internet path")
	plan.Set(ctx, m)
	updated := resource.UpdateResponse{State: created.State}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: created.State}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "PATCH ") {
		t.Fatalf("expected only PATCH, got %v", calls)
	}

	// 3. Move VPC A -> B -> POST /detach then POST /attach.
	calls = nil
	updated.State.Get(ctx, &m)
	m.VPCID = types.StringValue(vpcB)
	plan.Set(ctx, m)
	moved := resource.UpdateResponse{State: updated.State}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: updated.State}, &moved)
	if moved.Diagnostics.HasError() {
		t.Fatal(moved.Diagnostics)
	}
	if len(calls) != 2 || !strings.HasSuffix(calls[0], "/detach") || !strings.HasSuffix(calls[1], "/attach") {
		t.Fatalf("expected detach then attach, got %v", calls)
	}
	moved.State.Get(ctx, &m)
	if m.VPCID.ValueString() != vpcB || m.AttachmentState.ValueString() != "attached" {
		t.Fatalf("unexpected state after move: %+v", m)
	}

	// 4. Detach (B -> null) -> POST /detach only.
	calls = nil
	m.VPCID = types.StringNull()
	plan.Set(ctx, m)
	detached := resource.UpdateResponse{State: moved.State}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: moved.State}, &detached)
	if detached.Diagnostics.HasError() {
		t.Fatal(detached.Diagnostics)
	}
	if len(calls) != 1 || !strings.HasSuffix(calls[0], "/detach") {
		t.Fatalf("expected detach only, got %v", calls)
	}
	detached.State.Get(ctx, &m)
	if !m.VPCID.IsNull() || m.AttachmentState.ValueString() != "detached" {
		t.Fatalf("unexpected state after detach: %+v", m)
	}

	// 5. Re-attach (null -> A) -> POST /attach only.
	calls = nil
	m.VPCID = types.StringValue(vpcA)
	plan.Set(ctx, m)
	reattached := resource.UpdateResponse{State: detached.State}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: detached.State}, &reattached)
	if reattached.Diagnostics.HasError() {
		t.Fatal(reattached.Diagnostics)
	}
	if len(calls) != 1 || !strings.HasSuffix(calls[0], "/attach") {
		t.Fatalf("expected attach only, got %v", calls)
	}

	// 6. Delete when detach is refused (409 gateway_in_use) -> error, DELETE not called.
	calls = nil
	failDetachInUse = true
	failedDel := resource.DeleteResponse{State: reattached.State}
	r.Delete(ctx, resource.DeleteRequest{State: reattached.State}, &failedDel)
	if !failedDel.Diagnostics.HasError() {
		t.Fatal("expected error when detach fails with gateway_in_use")
	}
	if len(calls) != 1 || !strings.HasSuffix(calls[0], "/detach") {
		t.Fatalf("expected only detach attempt, got %v", calls)
	}
	failDetachInUse = false

	// 7. Delete attached -> POST /detach then DELETE.
	calls = nil
	delResp := resource.DeleteResponse{State: reattached.State}
	r.Delete(ctx, resource.DeleteRequest{State: reattached.State}, &delResp)
	if delResp.Diagnostics.HasError() {
		t.Fatal(delResp.Diagnostics)
	}
	if len(calls) != 2 || !strings.HasSuffix(calls[0], "/detach") || !strings.HasPrefix(calls[1], "DELETE ") {
		t.Fatalf("expected detach then delete, got %v", calls)
	}

	// 8. Missing resource with denied parent preserves state; accessible parent removes state.
	denyParent = true
	readResp := resource.ReadResponse{State: reattached.State}
	r.Read(ctx, resource.ReadRequest{State: reattached.State}, &readResp)
	if !readResp.Diagnostics.HasError() || readResp.State.Raw.IsNull() {
		t.Fatal("parent denial discarded resource state")
	}
	denyParent = false
	readResp = resource.ReadResponse{State: reattached.State}
	r.Read(ctx, resource.ReadRequest{State: reattached.State}, &readResp)
	if readResp.Diagnostics.HasError() || !readResp.State.Raw.IsNull() {
		t.Fatalf("confirmed absence failed: %v", readResp.Diagnostics)
	}

	// 9. Create where attach fails -> gateway stays tracked in state as detached (not orphaned).
	failAttach = true
	plan.Set(ctx, initialNetworkGateway(types.StringValue(vpcA)))
	partial := resource.CreateResponse{State: tfsdk.State{Schema: s.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, &partial)
	if !partial.Diagnostics.HasError() {
		t.Fatal("expected error when attach fails")
	}
	partial.State.Get(ctx, &m)
	if m.ID.ValueString() != gwID || !m.VPCID.IsNull() || m.AttachmentState.ValueString() != "detached" {
		t.Fatalf("partial create should keep detached gateway in state, got %+v", m)
	}
	failAttach = false

	// 10. Delete detached gateway when attached out-of-band -> DELETE 409 gateway_attached -> detach -> DELETE.
	calls = nil
	oob := vpcA
	wire.VPC = &oob
	wire.AttachmentState = "attached"
	oobDel := resource.DeleteResponse{State: partial.State}
	r.Delete(ctx, resource.DeleteRequest{State: partial.State}, &oobDel)
	if oobDel.Diagnostics.HasError() {
		t.Fatal(oobDel.Diagnostics)
	}
	if len(calls) != 3 || !strings.HasPrefix(calls[0], "DELETE ") || !strings.HasSuffix(calls[1], "/detach") || !strings.HasPrefix(calls[2], "DELETE ") {
		t.Fatalf("expected delete -> detach -> delete for out-of-band attachment, got %v", calls)
	}
}

func TestMalformedNetworkGatewayResponseCannotEraseIdentity(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer server.Close()
	r := &networkGatewayResource{client: client.New(client.Config{OrganizationID: "org_test", Endpoints: map[string]string{"network": server.URL}})}
	ctx := context.Background()
	var s resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &s)
	m := initialNetworkGateway(types.StringNull())
	m.ID = types.StringValue("ngw_abcdefghijkl")
	m.OrganizationID = types.StringValue("org_test")
	state := tfsdk.State{Schema: s.Schema}
	if diags := state.Set(ctx, m); diags.HasError() {
		t.Fatal(diags)
	}
	read := resource.ReadResponse{State: state}
	r.Read(ctx, resource.ReadRequest{State: state}, &read)
	if !read.Diagnostics.HasError() {
		t.Fatal("malformed API response accepted")
	}
	var got networkGatewayModel
	read.State.Get(ctx, &got)
	if got.ID.ValueString() != m.ID.ValueString() {
		t.Fatal("identity overwritten")
	}
}

func TestNetworkGatewayDataSourceLookup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const vpcA = "vpc_aaaaaaaaaaaa"
	const gwID = "ngw_abcdefghijkl"
	v := vpcA
	wire := networkGatewayWire{
		ID:              "00000000-0000-0000-0000-000000000001",
		Slug:            gwID,
		Name:            "main",
		Tags:            map[string]string{"env": "prod"},
		ResourceName:    "ezgh:test:" + gwID,
		Status:          "available",
		VPC:             &v,
		AttachmentState: "attached",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/organizations/org_test/projects/prj_test/network-gateways/"+gwID {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(wire)
	}))
	defer server.Close()

	d := &lookup{kind: "network_gateway", client: client.New(client.Config{OrganizationID: "org_test", Endpoints: map[string]string{"network": server.URL}})}
	var sr datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &sr)
	if diags := sr.Schema.ValidateImplementation(ctx); diags.HasError() {
		t.Fatal(diags)
	}
	if _, hasIPv4 := sr.Schema.Attributes["ipv4_cidr"]; hasIPv4 {
		t.Fatal("network_gateway data source should not expose ipv4_cidr")
	}
	var cfgState struct {
		ID              types.String `tfsdk:"id"`
		ProjectID       types.String `tfsdk:"project_id"`
		OrganizationID  types.String `tfsdk:"organization_id"`
		Name            types.String `tfsdk:"name"`
		Description     types.String `tfsdk:"description"`
		Tags            types.Map    `tfsdk:"tags"`
		ResourceName    types.String `tfsdk:"resource_name"`
		Status          types.String `tfsdk:"status"`
		VPCID           types.String `tfsdk:"vpc_id"`
		AttachmentState types.String `tfsdk:"attachment_state"`
	}
	cfgState.ID = types.StringValue(gwID)
	cfgState.ProjectID = types.StringValue("prj_test")
	cfgState.Tags = types.MapNull(types.StringType)
	state := tfsdk.State{Schema: sr.Schema}
	if diags := state.Set(ctx, cfgState); diags.HasError() {
		t.Fatal(diags)
	}
	cfg := tfsdk.Config{Schema: sr.Schema, Raw: state.Raw}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: sr.Schema}}
	d.Read(ctx, datasource.ReadRequest{Config: cfg}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var got = cfgState
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatal(diags)
	}
	if got.VPCID.ValueString() != vpcA || got.AttachmentState.ValueString() != "attached" || got.Name.ValueString() != "main" {
		t.Fatalf("unexpected data source state: %+v", got)
	}
}
