package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type networkGatewayResource struct{ client *client.Client }

type networkGatewayModel struct {
	ID              types.String `tfsdk:"id"`
	OrganizationID  types.String `tfsdk:"organization_id"`
	ProjectID       types.String `tfsdk:"project_id"`
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	Tags            types.Map    `tfsdk:"tags"`
	ResourceName    types.String `tfsdk:"resource_name"`
	Status          types.String `tfsdk:"status"`
	VPCID           types.String `tfsdk:"vpc_id"`
	AttachmentState types.String `tfsdk:"attachment_state"`
}

type networkGatewayWire struct {
	ID              string            `json:"id"`
	Slug            string            `json:"slug"`
	Name            string            `json:"name"`
	Description     *string           `json:"description"`
	Tags            map[string]string `json:"tags"`
	ResourceName    string            `json:"resourceName"`
	Status          string            `json:"status"`
	VPC             *string           `json:"vpc"`
	AttachmentState string            `json:"attachmentState"`
}

func (v *networkGatewayWire) UnmarshalJSON(b []byte) error {
	type wire networkGatewayWire
	var decoded wire
	if err := json.Unmarshal(b, &decoded); err != nil {
		return errors.New("invalid network gateway JSON response")
	}
	if !validSlug(decoded.Slug, "ngw_") || decoded.Name == "" || decoded.ResourceName == "" ||
		(decoded.Status != "available" && decoded.Status != "deleting") ||
		(decoded.AttachmentState != "detached" && decoded.AttachmentState != "attached") ||
		(decoded.VPC != nil && !validSlug(*decoded.VPC, "vpc_")) {
		return errors.New("network gateway response is missing valid identity or required fields")
	}
	*v = networkGatewayWire(decoded)
	return nil
}

func (m *networkGatewayModel) fromWire(ctx context.Context, v networkGatewayWire) {
	m.ID = types.StringValue(v.Slug)
	m.Name = types.StringValue(v.Name)
	m.Description = types.StringPointerValue(v.Description)
	if v.Tags == nil {
		v.Tags = map[string]string{}
	}
	m.Tags, _ = types.MapValueFrom(ctx, types.StringType, v.Tags)
	m.ResourceName = types.StringValue(v.ResourceName)
	m.Status = types.StringValue(v.Status)
	m.VPCID = types.StringPointerValue(v.VPC)
	m.AttachmentState = types.StringValue(v.AttachmentState)
}

func (r *networkGatewayResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_gateway"
}

func (r *networkGatewayResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	a := baseAttributes()
	a["id"] = schema.StringAttribute{Computed: true, Description: "Canonical prefixed resource ID (ngw_).", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	a["resource_name"] = schema.StringAttribute{Computed: true, Description: "IAM resource name.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	a["vpc_id"] = schema.StringAttribute{
		Optional:    true,
		Description: "Optional VPC ID (vpc_) in the same project to attach the gateway to. Changing it detaches from the previous VPC and attaches to the new one; unsetting it detaches the gateway. A VPC can have at most one attached network gateway.",
	}
	a["attachment_state"] = schema.StringAttribute{
		Computed:    true,
		Description: "Current attachment state (detached or attached).",
	}
	resp.Schema = schema.Schema{
		Description: "Manage an EZGH Cloud network gateway: the internet path for a VPC's mapped public IPv4 addresses and public IPv6 /64 prefixes. Set `vpc_id` to attach the gateway to a VPC in the same project. Destroying an attached gateway detaches it first; detach fails if any public IPv4 mapping, public IPv6 /64 interface, NAT gateway, load balancer, or Kubernetes cluster still uses the VPC's gateway.",
		Attributes:  a,
	}
}

func (r *networkGatewayResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	var ok bool
	r.client, ok = req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Invalid provider configuration", fmt.Sprintf("Expected API client, got %T", req.ProviderData))
	}
}

func (r *networkGatewayResource) path(m networkGatewayModel, id ...string) string {
	return client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "network-gateways", id...)
}

func (r *networkGatewayResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m networkGatewayModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.OrganizationID = types.StringValue(r.client.OrganizationID)
	var tags map[string]string
	resp.Diagnostics.Append(m.Tags.ElementsAs(ctx, &tags, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if tags == nil {
		tags = map[string]string{}
	}
	plannedVPC := m.VPCID

	body := map[string]any{
		"name":        m.Name.ValueString(),
		"description": m.Description.ValueStringPointer(),
		"tags":        tags,
	}
	response, err := r.client.Do(ctx, "network", "POST", r.path(m), body)
	if err != nil {
		resp.Diagnostics.AddError("Create network gateway", err.Error())
		return
	}
	var v networkGatewayWire
	if err = response.Decode(&v); err != nil {
		resp.Diagnostics.AddError("Decode network gateway", err.Error())
		return
	}
	m.fromWire(ctx, v)
	// Record the created gateway before attaching so a failed attach leaves it tracked rather than orphaned.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !plannedVPC.IsNull() && !plannedVPC.IsUnknown() {
		response, err = r.client.Do(ctx, "network", "POST", r.path(m, m.ID.ValueString())+"/attach", map[string]any{"vpc": plannedVPC.ValueString()})
		if err != nil {
			resp.Diagnostics.AddError("Attach network gateway", err.Error())
			return
		}
		var attached networkGatewayWire
		if err = response.Decode(&attached); err != nil {
			resp.Diagnostics.AddError("Decode network gateway", err.Error())
			return
		}
		m.fromWire(ctx, attached)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *networkGatewayResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m networkGatewayModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := checkOrg(r.client, m.OrganizationID); err != nil {
		resp.Diagnostics.AddError("Organization mismatch", err.Error())
		return
	}
	response, err := r.client.Do(ctx, "network", "GET", r.path(m, m.ID.ValueString()), nil)
	if err != nil {
		gone, e := readGone(ctx, r.client, m.ProjectID.ValueString(), err)
		if gone {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Read network gateway", e.Error())
		return
	}
	var v networkGatewayWire
	if err = response.Decode(&v); err != nil {
		resp.Diagnostics.AddError("Decode network gateway", err.Error())
		return
	}
	m.OrganizationID = types.StringValue(r.client.OrganizationID)
	m.fromWire(ctx, v)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *networkGatewayResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior networkGatewayModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := checkOrg(r.client, m.OrganizationID); err != nil {
		resp.Diagnostics.AddError("Organization mismatch", err.Error())
		return
	}
	m.OrganizationID = types.StringValue(r.client.OrganizationID)
	plannedVPC := m.VPCID
	priorVPC := prior.VPCID
	p := r.path(m, m.ID.ValueString())
	changed := false

	if !m.Name.Equal(prior.Name) || !m.Description.Equal(prior.Description) || !m.Tags.Equal(prior.Tags) {
		var tags map[string]string
		resp.Diagnostics.Append(m.Tags.ElementsAs(ctx, &tags, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if tags == nil {
			tags = map[string]string{}
		}
		body := map[string]any{
			"name":        m.Name.ValueString(),
			"description": m.Description.ValueStringPointer(),
			"tags":        tags,
		}
		response, err := r.client.Do(ctx, "network", "PATCH", p, body)
		if err != nil {
			resp.Diagnostics.AddError("Update network gateway", err.Error())
			return
		}
		var v networkGatewayWire
		if err = response.Decode(&v); err != nil {
			resp.Diagnostics.AddError("Decode network gateway", err.Error())
			return
		}
		m.fromWire(ctx, v)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		if resp.Diagnostics.HasError() {
			return
		}
		changed = true
	}

	if !plannedVPC.Equal(priorVPC) {
		if !priorVPC.IsNull() && priorVPC.ValueString() != "" {
			response, err := r.client.Do(ctx, "network", "POST", p+"/detach", nil)
			if err != nil {
				resp.Diagnostics.AddError("Detach network gateway", err.Error())
				return
			}
			var v networkGatewayWire
			if err = response.Decode(&v); err != nil {
				resp.Diagnostics.AddError("Decode network gateway", err.Error())
				return
			}
			m.fromWire(ctx, v)
			// Persist the detached state before re-attaching so a failed attach does not leave stale VPC state.
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			if resp.Diagnostics.HasError() {
				return
			}
			changed = true
		}
		if !plannedVPC.IsNull() && plannedVPC.ValueString() != "" {
			response, err := r.client.Do(ctx, "network", "POST", p+"/attach", map[string]any{"vpc": plannedVPC.ValueString()})
			if err != nil {
				resp.Diagnostics.AddError("Attach network gateway", err.Error())
				return
			}
			var v networkGatewayWire
			if err = response.Decode(&v); err != nil {
				resp.Diagnostics.AddError("Decode network gateway", err.Error())
				return
			}
			m.fromWire(ctx, v)
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			if resp.Diagnostics.HasError() {
				return
			}
			changed = true
		}
	}

	if !changed {
		response, err := r.client.Do(ctx, "network", "GET", p, nil)
		if err != nil {
			resp.Diagnostics.AddError("Refresh network gateway", err.Error())
			return
		}
		var v networkGatewayWire
		if err = response.Decode(&v); err != nil {
			resp.Diagnostics.AddError("Decode network gateway", err.Error())
			return
		}
		m.fromWire(ctx, v)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *networkGatewayResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m networkGatewayModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := checkOrg(r.client, m.OrganizationID); err != nil {
		resp.Diagnostics.AddError("Organization mismatch", err.Error())
		return
	}
	p := r.path(m, m.ID.ValueString())
	if (!m.VPCID.IsNull() && m.VPCID.ValueString() != "") || m.AttachmentState.ValueString() == "attached" {
		if _, err := r.client.Do(ctx, "network", "POST", p+"/detach", nil); err != nil {
			gone, e := readGone(ctx, r.client, m.ProjectID.ValueString(), err)
			if gone {
				return
			}
			resp.Diagnostics.AddError("Detach network gateway", e.Error())
			return
		}
	}
	err := deleteResource(ctx, r.client, "network", m.ProjectID.ValueString(), "network-gateways", m.ID.ValueString())
	var apiErr *client.Error
	if errors.As(err, &apiErr) && apiErr.Code == "gateway_attached" {
		if _, detachErr := r.client.Do(ctx, "network", "POST", p+"/detach", nil); detachErr != nil {
			gone, e := readGone(ctx, r.client, m.ProjectID.ValueString(), detachErr)
			if gone {
				return
			}
			resp.Diagnostics.AddError("Detach network gateway", e.Error())
			return
		}
		err = deleteResource(ctx, r.client, "network", m.ProjectID.ValueString(), "network-gateways", m.ID.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Delete network gateway", err.Error())
	}
}

func (r *networkGatewayResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, project, id, err := parseImport(req.ID, "ngw_")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	if r.client != nil && org != r.client.OrganizationID {
		resp.Diagnostics.AddError("Organization mismatch", "Import organization must match the provider organization.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), org)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), project)...)
}
