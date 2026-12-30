package dns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type privateShareModel struct {
	ID                 types.String `tfsdk:"id"`
	OrganizationID     types.String `tfsdk:"organization_id"`
	ProjectID          types.String `tfsdk:"project_id"`
	ZoneID             types.String `tfsdk:"zone_id"`
	RecipientProjectID types.String `tfsdk:"recipient_project_id"`
	Status             types.String `tfsdk:"status"`
	CreatedAt          types.String `tfsdk:"created_at"`
}
type privateShareView struct{ Project, Status, CreatedAt string }

func (m privateShareModel) collection(c *client.Client) string {
	return privatePath(c, m.ProjectID.ValueString(), m.ZoneID.ValueString(), "shares")
}
func (m *privateShareModel) load(c *client.Client, v privateShareView, d *diag.Diagnostics) {
	if v.Project != m.RecipientProjectID.ValueString() || v.Status == "" || v.CreatedAt == "" {
		d.AddError("Invalid private zone share", "DNS returned an incomplete share or a different recipient.")
		return
	}
	m.OrganizationID = types.StringValue(c.OrganizationID)
	m.ID = types.StringValue(m.ZoneID.ValueString() + "/" + v.Project)
	m.Status, m.CreatedAt = types.StringValue(v.Status), types.StringValue(v.CreatedAt)
}

func (m privateShareModel) find(ctx context.Context, c *client.Client) (*privateShareView, error) {
	shares, err := client.ListNamed[privateShareView](ctx, c, service, m.collection(c), "shares")
	if err != nil {
		return nil, verifyZoneAbsent(ctx, c, m.ProjectID.ValueString(), m.ZoneID.ValueString(), err)
	}
	for _, s := range shares {
		if !scopedID(s.Project, "prj") {
			return nil, errors.New("DNS returned a share without a valid recipient")
		}
		if s.Project == m.RecipientProjectID.ValueString() {
			return &s, nil
		}
	}
	return nil, nil
}

type privateShareResource struct{ privateResource }

func (*privateShareResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_private_zone_share"
}
func (*privateShareResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	a := privateBase("Share key (zone_id/recipient_project_id).")
	a["zone_id"] = privateRef("pzn", "Private zone ID (pzn_) in the owner project.")
	a["recipient_project_id"] = privateRef("prj", "Recipient project ID (prj_) in this organization.")
	a["status"] = schema.StringAttribute{Computed: true, Description: "Current share status, active or revoking."}
	a["created_at"] = schema.StringAttribute{Computed: true, Description: "Time the owner shared the zone."}
	resp.Schema = schema.Schema{Description: "Allow another project to associate a private zone with its VPCs. Sharing grants no network connectivity or record editing rights. Destroying the share withdraws all its associations and can make parent or public answers visible again.", Attributes: a}
}

func (r *privateShareResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m privateShareModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	res, err := r.client.Do(ctx, service, "POST", m.collection(r.client), map[string]string{"project": m.RecipientProjectID.ValueString()})
	var view privateShareView
	if err == nil {
		err = res.Decode(&view)
	}
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	m.load(r.client, view, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}
func (r *privateShareResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m privateShareModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	view, err := m.find(ctx, r.client)
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	if view == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	m.load(r.client, *view, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}
func (r *privateShareResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m privateShareModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	res, err := r.client.DeleteWithKey(ctx, service, privatePath(r.client, m.ProjectID.ValueString(), m.ZoneID.ValueString(), "shares", m.RecipientProjectID.ValueString()))
	if isMissing(err) {
		view, check := m.find(ctx, r.client)
		if check != nil {
			apiError(&resp.Diagnostics, check)
			return
		}
		if view == nil {
			return
		}
	}
	// A subsequent destroy uses a new key. DNS identifies the withdrawal
	// already in progress for this grant in the conflict response.
	var op client.AcceptedOperation
	var conflict *client.Error
	switch {
	case err == nil:
		op, err = res.Accepted()
	case errors.As(err, &conflict) && conflict.StatusCode == http.StatusConflict && conflict.Code == "operation_in_progress":
		var id string
		if json.Unmarshal(conflict.Details["operationId"], &id) == nil && id != "" {
			op, err = r.client.GetOperation(ctx, service, id)
		}
	}
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	if op.Type != "UnsharePrivateZone" || op.Target.Type != "PrivateZone" || op.Slug() != m.ZoneID.ValueString() {
		resp.Diagnostics.AddError("Unexpected withdrawal target", fmt.Sprintf("Operation %s is not a share withdrawal on the requested zone.", op.ID))
		return
	}
	r.wait(ctx, service, op, &resp.Diagnostics)
}
func (r *privateShareResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	r.importKey(ctx, req, resp, "pzn_<ID>/prj_<recipient>", func(parts []string) bool { return scopedID(parts[0], "pzn") && scopedID(parts[1], "prj") }, "zone_id", "recipient_project_id")
}
