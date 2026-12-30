package dns

import (
	"context"
	"errors"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/validate"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func privateLookupAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"project_id": schema.StringAttribute{Required: true, Description: "Project in which to look up the zone.", Validators: []validator.String{privateID("project")}},
		"id":         schema.StringAttribute{Optional: true, Computed: true, Description: "Private zone ID (pzn_). Set either id or domain.", Validators: []validator.String{privateID("pzn")}},
		"domain":     schema.StringAttribute{Optional: true, Computed: true, Description: "Lowercase zone domain without a trailing dot. Set either id or domain.", Validators: []validator.String{validate.Name{}}},
	}
}

func lookupKey(d *diag.Diagnostics, c *client.Client, id, domain string) bool {
	if d.HasError() || missingProvider(d, c) {
		return false
	}
	if (id == "") == (domain == "") {
		d.AddError("Set id or domain", "Select exactly one of id or domain for the private zone.")
		return false
	}
	return true
}

type privateZoneDataSource struct{ client *client.Client }

func (*privateZoneDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_private_zone"
}
func (*privateZoneDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := privateLookupAttributes()
	a["organization_id"] = schema.StringAttribute{Computed: true, Description: "Organization selected by the provider."}
	a["tags"] = schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Private zone tags."}
	a["resource_name"] = schema.StringAttribute{Computed: true, Description: "IAM resource name."}
	a["status"] = schema.StringAttribute{Computed: true, Description: "Current zone status."}
	a["record_set_count"] = schema.Int64Attribute{Computed: true, Description: "Number of record sets."}
	a["revision"] = schema.StringAttribute{Computed: true, Description: "Latest accepted revision as a decimal string."}
	a["delivery_status"] = schema.StringAttribute{Computed: true, Description: "Delivery of the latest revision to associated VPCs (pending or applied)."}
	resp.Schema = schema.Schema{Description: "Look up a private zone owned by this project. Use its ID for a direct read or its domain to search the project's private zones.", Attributes: a}
}
func (d *privateZoneDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &d.client)
}
func (d *privateZoneDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m privateZoneModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	id, domain, project := m.ID.ValueString(), m.Domain.ValueString(), m.ProjectID.ValueString()
	if !lookupKey(&resp.Diagnostics, d.client, id, domain) {
		return
	}
	var v privateZoneView
	var err error
	if id != "" {
		v, err = readPrivateZone(ctx, d.client, project, id)
	} else {
		var zones []privateZoneView
		zones, err = client.ListNamed[privateZoneView](ctx, d.client, service, privatePath(d.client, project), "privateZones")
		if err == nil {
			v, err = onePrivateZone(zones, func(z privateZoneView) bool { return z.Domain == domain })
		}
	}
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	m.load(ctx, d.client, v, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

// This projection must never read a zone or record through its owner's project.
type sharedZoneModel struct {
	ProjectID      types.String `tfsdk:"project_id"`
	ID             types.String `tfsdk:"id"`
	Domain         types.String `tfsdk:"domain"`
	OwnerProjectID types.String `tfsdk:"owner_project_id"`
}
type sharedZoneView struct{ PrivateZone, Domain, OwnerProject string }
type sharedZoneDataSource struct{ client *client.Client }

func (*sharedZoneDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_shared_private_zone"
}
func (*sharedZoneDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := privateLookupAttributes()
	a["owner_project_id"] = schema.StringAttribute{Computed: true, Description: "Project ID of the zone owner."}
	resp.Schema = schema.Schema{Description: "Look up a private zone shared with the selected recipient project. Use an ID if several owners share the same domain. This lookup reads only the recipient's grants.", Attributes: a}
}
func (d *sharedZoneDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &d.client)
}
func (d *sharedZoneDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m sharedZoneModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	id, domain := m.ID.ValueString(), m.Domain.ValueString()
	if !lookupKey(&resp.Diagnostics, d.client, id, domain) {
		return
	}
	url := client.ProjectPath(d.client.OrganizationID, m.ProjectID.ValueString(), "shared-private-zones")
	zones, err := client.ListNamed[sharedZoneView](ctx, d.client, service, url, "privateZones")
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	v, err := onePrivateZone(zones, func(z sharedZoneView) bool {
		if id != "" {
			return z.PrivateZone == id
		}
		return z.Domain == domain
	})
	if err == nil && (!scopedID(v.PrivateZone, "pzn") || !scopedID(v.OwnerProject, "prj") || v.Domain == "") {
		err = errors.New("DNS returned an incomplete shared zone")
	}
	if err != nil {
		apiError(&resp.Diagnostics, err)
		return
	}
	m.ID, m.Domain, m.OwnerProjectID = types.StringValue(v.PrivateZone), types.StringValue(v.Domain), types.StringValue(v.OwnerProject)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
