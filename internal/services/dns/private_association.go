package dns

import (
	"context"
	"errors"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const networkService = "network"

type associationModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	ProjectID      types.String `tfsdk:"project_id"`
	VPCID          types.String `tfsdk:"vpc_id"`
	PrivateZoneID  types.String `tfsdk:"private_zone_id"`
	Domain         types.String `tfsdk:"domain"`
	Region         types.String `tfsdk:"region"`
	ResourceName   types.String `tfsdk:"resource_name"`
	Status         types.String `tfsdk:"status"`
	Revision       types.String `tfsdk:"revision"`
	OperationID    types.String `tfsdk:"operation_id"`
}
type associationView struct{ Slug, VPC, PrivateZone, Domain, Region, ResourceName, Status, Revision string }

func (m associationModel) path(c *client.Client) string {
	return client.ProjectPath(c.OrganizationID, m.ProjectID.ValueString(), "private-zone-associations", m.ID.ValueString())
}
func (m associationModel) collection(c *client.Client) string {
	return client.ProjectPath(c.OrganizationID, m.ProjectID.ValueString(), "vpcs", m.VPCID.ValueString(), "private-zone-associations")
}

func (m *associationModel) read(ctx context.Context, c *client.Client) error {
	res, err := c.Do(ctx, networkService, "GET", m.path(c), nil)
	if err != nil {
		return err
	}
	var v associationView
	if err = res.Decode(&v); err != nil {
		return err
	}
	if v.Slug != m.ID.ValueString() || !scopedID(v.VPC, "vpc") || !scopedID(v.PrivateZone, "pzn") ||
		known(m.VPCID) && v.VPC != m.VPCID.ValueString() || known(m.PrivateZoneID) && v.PrivateZone != m.PrivateZoneID.ValueString() ||
		v.Domain == "" || v.Region == "" || v.ResourceName == "" || v.Status == "" || !privateRevision.MatchString(v.Revision) {
		return errors.New("Network returned an incomplete or mismatched private zone association")
	}
	m.OrganizationID = types.StringValue(c.OrganizationID)
	m.VPCID, m.PrivateZoneID = types.StringValue(v.VPC), types.StringValue(v.PrivateZone)
	m.Domain, m.Region, m.ResourceName = types.StringValue(v.Domain), types.StringValue(v.Region), types.StringValue(v.ResourceName)
	m.Status, m.Revision = types.StringValue(v.Status), types.StringValue(v.Revision)
	return nil
}

func (m associationModel) missing(ctx context.Context, c *client.Client, err error) (bool, error) {
	if !isMissing(err) || !known(m.VPCID) {
		return false, err
	}
	check := collectionMissing(ctx, c, networkService, m.collection(c), "associations", m.ID.ValueString())
	if isMissing(check) {
		// Network removes the association collection when its VPC is gone.
		vpcs := client.ProjectPath(c.OrganizationID, m.ProjectID.ValueString(), "vpcs")
		check = collectionMissing(ctx, c, networkService, vpcs, "vpcs", m.VPCID.ValueString())
	}
	return check == nil, check
}

type associationResource struct{ privateResource }

func (*associationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vpc_private_zone_association"
}
func (*associationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	a := privateBase("VPC association ID (pza_).")
	a["vpc_id"] = privateRef("vpc", "VPC ID (vpc_) in the selected project.")
	a["private_zone_id"] = privateRef("pzn", "Private zone ID (pzn_), owned by this project or shared with it.")
	a["domain"] = schema.StringAttribute{Computed: true, Description: "Private zone domain."}
	a["region"] = schema.StringAttribute{Computed: true, Description: "VPC region."}
	a["resource_name"] = schema.StringAttribute{Computed: true, Description: "IAM resource name of the association."}
	a["status"] = schema.StringAttribute{Computed: true, Description: "Current association status."}
	a["revision"] = schema.StringAttribute{Computed: true, Description: "Latest revision applied in this VPC, as a decimal string. Zero until the initial revision is applied."}
	a["operation_id"] = schema.StringAttribute{Computed: true, Description: "Create operation ID. Null when imported."}
	resp.Schema = schema.Schema{Description: "Serve a private DNS zone in one VPC. It hides public answers below the zone, even for missing records. Consider a narrower subdomain. Removing an association can expose parent or public answers. This grants no network connectivity. Creation and withdrawal each wait up to 20 minutes.", Attributes: a}
}

func (*associationResource) ModifyPlan(_ context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		resp.Diagnostics.AddWarning("Private zone withdrawal", "Parent or public DNS answers may become visible in this VPC.")
	} else if req.State.Raw.IsNull() || len(resp.RequiresReplace) > 0 {
		resp.Diagnostics.AddWarning("Private zone takes precedence", "The VPC will use this zone even for names with no matching record. This can hide public answers. Consider using a narrower subdomain.")
	}
}

func (r *associationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m associationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	res, err := r.client.Do(ctx, networkService, "POST", m.collection(r.client), map[string]string{"privateZone": m.PrivateZoneID.ValueString()})
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	op, err := res.Accepted()
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	if !scopedID(op.Slug(), "pza") {
		resp.Diagnostics.AddError("Missing association ID", fmt.Sprintf("Operation %s did not identify a private zone association.", op.ID))
		return
	}
	// The remote resource exists even if the wait or the following GET fails.
	// Retain its identity and only known facts in state for recovery.
	m.ID, m.OperationID = types.StringValue(op.Slug()), types.StringValue(op.ID)
	m.OrganizationID, m.ResourceName = types.StringValue(r.client.OrganizationID), types.StringValue(op.Target.ResourceName)
	m.Status = types.StringValue("associating")
	m.Region, m.Domain, m.Revision = types.StringNull(), types.StringNull(), types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() || !r.wait(ctx, networkService, op, &resp.Diagnostics) {
		return
	}
	if err = m.read(ctx, r.client); err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if m.Status.ValueString() != "active" {
		resp.Diagnostics.AddError("Association is not active", fmt.Sprintf("Check association %s and operation %s before retrying.", op.Slug(), op.ID))
	}
}
func (r *associationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m associationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	if err := m.read(ctx, r.client); err != nil {
		if gone, check := m.missing(ctx, r.client, err); gone {
			resp.State.RemoveResource(ctx)
		} else {
			apiError(&resp.Diagnostics, check)
		}
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
func (r *associationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m associationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	res, err := r.client.Do(ctx, networkService, "DELETE", m.path(r.client), nil)
	if err != nil {
		if gone, check := m.missing(ctx, r.client, err); !gone {
			apiError(&resp.Diagnostics, check)
		}
		return
	}
	op, err := res.Accepted()
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	if op.Slug() != m.ID.ValueString() {
		resp.Diagnostics.AddError("Unexpected withdrawal target", fmt.Sprintf("Operation %s did not target this association.", op.ID))
		return
	}
	r.wait(ctx, networkService, op, &resp.Diagnostics)
}
func (r *associationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	r.importKey(ctx, req, resp, "pza_<ID>", func(parts []string) bool { return scopedID(parts[0], "pza") }, "id")
}
