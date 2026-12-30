package dns

import (
	"context"
	"errors"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/validate"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type privateZoneModel struct {
	ID             types.String `tfsdk:"id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	ProjectID      types.String `tfsdk:"project_id"`
	Domain         types.String `tfsdk:"domain"`
	Tags           types.Map    `tfsdk:"tags"`
	ResourceName   types.String `tfsdk:"resource_name"`
	Status         types.String `tfsdk:"status"`
	RecordSetCount types.Int64  `tfsdk:"record_set_count"`
	Revision       types.String `tfsdk:"revision"`
	DeliveryStatus types.String `tfsdk:"delivery_status"`
}

type privateZoneView struct {
	Slug, Domain, Status, ResourceName, Revision, DeliveryStatus string
	RecordSetCount                                               *int64
	Tags                                                         map[string]string
}

func (m *privateZoneModel) load(ctx context.Context, c *client.Client, v privateZoneView, d *diag.Diagnostics) {
	if !scopedID(v.Slug, "pzn") || known(m.ID) && v.Slug != m.ID.ValueString() || v.Domain == "" || v.ResourceName == "" || v.Status == "" ||
		v.RecordSetCount == nil || *v.RecordSetCount < 0 || v.Tags == nil || !privateRevision.MatchString(v.Revision) || v.Revision == "0" || v.DeliveryStatus == "" {
		d.AddError("Invalid private zone response", "DNS returned an incomplete or mismatched zone.")
		return
	}
	m.ID, m.OrganizationID = types.StringValue(v.Slug), types.StringValue(c.OrganizationID)
	m.Domain, m.Status, m.ResourceName = types.StringValue(v.Domain), types.StringValue(v.Status), types.StringValue(v.ResourceName)
	m.RecordSetCount = types.Int64Value(*v.RecordSetCount)
	m.Revision, m.DeliveryStatus = types.StringValue(v.Revision), types.StringValue(v.DeliveryStatus)
	tags, diags := types.MapValueFrom(ctx, types.StringType, v.Tags)
	m.Tags = tags
	d.Append(diags...)
}

func readPrivateZone(ctx context.Context, c *client.Client, project, id string) (privateZoneView, error) {
	var v privateZoneView
	res, err := c.Do(ctx, service, "GET", privatePath(c, project, id), nil)
	if err == nil {
		err = res.Decode(&v)
	}
	return v, err
}

type privateZoneResource struct{ privateResource }

func (*privateZoneResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_private_zone"
}
func (*privateZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	a := privateBase("Private zone ID (pzn_).")
	a["domain"] = schema.StringAttribute{Required: true, Description: "Lowercase zone domain without a trailing dot. Changing it replaces the zone.", Validators: []validator.String{validate.Name{}}, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}}
	a["tags"] = schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType, Default: mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{})), Description: "Tags to set at creation. Changes are refused because replacing the zone would delete records."}
	a["resource_name"] = schema.StringAttribute{Computed: true, Description: "IAM resource name."}
	a["status"] = schema.StringAttribute{Computed: true, Description: "Current zone status."}
	a["record_set_count"] = schema.Int64Attribute{Computed: true, Description: "Number of record sets in the zone."}
	a["revision"] = schema.StringAttribute{Computed: true, Description: "Latest accepted zone revision, as a decimal string."}
	a["delivery_status"] = schema.StringAttribute{Computed: true, Description: "Whether all associated VPCs have applied the latest revision (pending or applied)."}
	resp.Schema = schema.Schema{Description: "A private DNS zone. Associate it with individual VPCs to serve its records. Remove shares and associations before destroying the zone. Destroying it deletes every remaining record.", Attributes: a}
}

func (*privateZoneResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state privateZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if !resp.Diagnostics.HasError() && known(plan.Tags) && !plan.Tags.Equal(state.Tags) && plan.ProjectID.Equal(state.ProjectID) && plan.Domain.Equal(state.Domain) {
		resp.Diagnostics.AddAttributeError(path.Root("tags"), "Private zone tags cannot be changed", "Keep the existing tags or create a new zone and move its records.")
	}
}

func (r *privateZoneResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m privateZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	body := map[string]any{"domain": m.Domain.ValueString(), "tags": tagsOf(ctx, m.Tags, &resp.Diagnostics)}
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := r.client.Do(ctx, service, "POST", privatePath(r.client, m.ProjectID.ValueString()), body)
	var v privateZoneView
	if err == nil {
		err = res.Decode(&v)
	}
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	m.load(ctx, r.client, v, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *privateZoneResource) missing(ctx context.Context, m privateZoneModel, err error, d *diag.Diagnostics) bool {
	if isMissing(err) {
		ok, check := collectionMissing(ctx, r.client, service, privatePath(r.client, m.ProjectID.ValueString()), "privateZones", m.ID.ValueString(), func(v privateZoneView) string { return v.Slug })
		if ok {
			return true
		}
		err = check
	}
	apiError(d, err)
	return false
}

func (r *privateZoneResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m privateZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	v, err := readPrivateZone(ctx, r.client, m.ProjectID.ValueString(), m.ID.ValueString())
	if err != nil {
		if r.missing(ctx, m, err, &resp.Diagnostics) {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	m.load(ctx, r.client, v, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}
func (r *privateZoneResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m privateZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if !r.ready(&resp.Diagnostics, m.OrganizationID) {
		return
	}
	res, err := r.client.DeleteWithKey(ctx, service, privatePath(r.client, m.ProjectID.ValueString(), m.ID.ValueString()))
	if err != nil {
		r.missing(ctx, m, err, &resp.Diagnostics)
		return
	}
	if res.StatusCode != 204 {
		resp.Diagnostics.AddError("Unexpected delete response", fmt.Sprintf("Expected HTTP 204 for %s.", m.ID.ValueString()))
	}
}

func (r *privateZoneResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	r.importKey(ctx, req, resp, "pzn_<ID>", func(parts []string) bool { return scopedID(parts[0], "pzn") }, "id")
}

// Reject ambiguous and missing matches even when they span multiple pages.
func onePrivateZone[T any](items []T, match func(T) bool) (T, error) {
	var found T
	n := 0
	for _, v := range items {
		if match(v) {
			found = v
			n++
		}
	}
	if n != 1 {
		return found, errors.New("expected one matching private zone. Check the project and specify an unambiguous zone ID")
	}
	return found, nil
}
