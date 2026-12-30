package network

import (
	"context"
	"fmt"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/validate"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A caller opts in by selecting one resource. Existing instance reads do not
// acquire a dependency on Network and never guess a name from other fields.
type managedNameLookup struct {
	client *client.Client
	kind   string
}

func (d *managedNameLookup) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.kind
}
func (d *managedNameLookup) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := map[string]schema.Attribute{
		"project_id":       schema.StringAttribute{Required: true, Description: "Project owning the resource."},
		"vpc_id":           schema.StringAttribute{Computed: true, Description: "VPC ID, null for a public interface."},
		"private_dns_name": schema.StringAttribute{Computed: true, Description: "Fully qualified private DNS name without a trailing dot, or null when unavailable."},
	}
	description := "Read a load balancer by ID. Only internal load balancers have a private DNS name. A listener may require a specific HTTP Host or TLS server name."
	a["id"] = schema.StringAttribute{Required: true, Description: "Load balancer ID (lbr_)."}
	if d.kind == "network_interface" {
		description = "Read a network interface by ID and its available private DNS names."
		a["id"] = schema.StringAttribute{Required: true, Description: "Network interface ID (eni_)."}
		a["instance_dns_name"] = schema.StringAttribute{Computed: true, Description: "Fully qualified name of the attached instance in this VPC, or null when unavailable."}
	}
	resp.Schema = schema.Schema{Description: description, Attributes: a}
}
func (d *managedNameLookup) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	var ok bool
	d.client, ok = req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Invalid provider configuration", "Expected an EZGH Cloud API client.")
	}
}
func (d *managedNameLookup) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "Configure the EZGH Cloud provider before reading this resource.")
		return
	}
	var id, project types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &project)...)
	if resp.Diagnostics.HasError() {
		return
	}
	service, collection, prefix := "lb", "load-balancers", "lbr_"
	if d.kind == "network_interface" {
		service, collection, prefix = "network", "network-interfaces", "eni_"
	}
	if !validate.ProjectID(project.ValueString()) || !validSlug(id.ValueString(), prefix) {
		resp.Diagnostics.AddError("Invalid resource reference", fmt.Sprintf("Specify a project and a %s ID followed by 12 lowercase letters or digits.", prefix))
		return
	}
	res, err := d.client.Do(ctx, service, "GET", client.ProjectPath(d.client.OrganizationID, project.ValueString(), collection, id.ValueString()), nil)
	var v struct {
		Slug, Scheme                         string
		VPC, PrivateDNSName, InstanceDNSName *string
	}
	if err == nil {
		err = res.Decode(&v)
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read "+d.kind, err.Error())
		return
	}
	if v.Slug != id.ValueString() || v.VPC != nil && !validSlug(*v.VPC, "vpc_") {
		resp.Diagnostics.AddError("Invalid resource response", "The API returned a different resource ID or an invalid VPC reference.")
		return
	}
	if v.VPC == nil || d.kind == "load_balancer" && v.Scheme != "internal" {
		v.PrivateDNSName, v.InstanceDNSName = nil, nil
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), project)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vpc_id"), types.StringPointerValue(v.VPC))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("private_dns_name"), types.StringPointerValue(v.PrivateDNSName))...)
	if d.kind == "network_interface" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("instance_dns_name"), types.StringPointerValue(v.InstanceDNSName))...)
	}
}
