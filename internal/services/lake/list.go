package lake

import (
	"context"
	"errors"
	"slices"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	lookup "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type pipelineList struct{ client *client.Client }

func (l *pipelineList) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lake_pipelines"
}
func (l *pipelineList) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &l.client, &resp.Diagnostics)
}

func (l *pipelineList) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	// The list is exactly the metadata projection of the singular lookup.
	var one datasource.SchemaResponse
	single := catalogLookup{kind: pipelineKind}
	single.Schema(ctx, req, &one)
	fields := make(map[string]attr.Type, len(one.Schema.Attributes))
	for k, v := range one.Schema.Attributes {
		fields[k] = v.GetType()
	}
	resp.Schema = lookup.Schema{Description: "List pipeline metadata in one project with lake.pipelines.list. Filters are applied locally to all pages.", Attributes: map[string]lookup.Attribute{
		"project_id": lookup.StringAttribute{Required: true, Description: "Lake project ID (prj_)."},
		"engine":     lookup.StringAttribute{Optional: true, Description: "Match an exact engine kind, such as warehouseSql."},
		"source":     lookup.StringAttribute{Optional: true, Description: "Match an exact source kind, such as objectDrops."},
		"pipelines":  readList("Pipelines matching all supplied filters.", fields),
	}}
}

func (l *pipelineList) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	d := &resp.Diagnostics
	var m struct {
		Project   types.String `tfsdk:"project_id"`
		Engine    types.String `tfsdk:"engine"`
		Source    types.String `tfsdk:"source"`
		Pipelines types.List   `tfsdk:"pipelines"`
	}
	d.Append(req.Config.Get(ctx, &m)...)
	if d.HasError() {
		return
	}
	b := identity{Project: m.Project}
	if err := b.validate(l.client, false); err != nil {
		d.AddError("Invalid Lake scope", err.Error())
		return
	}
	route := client.ProjectPath(l.client.OrganizationID, m.Project.ValueString(), pipelineKind.collection)
	rows, err := client.ListAs[record](ctx, l.client, service, route)
	if err != nil {
		report(d, err)
		return
	}
	out := make([]pipelineFields, 0, len(rows))
	seen := map[string]bool{}
	for i := range rows {
		v := &rows[i]
		b.ID = types.StringValue(v.ID)
		if err := pipelineKind.validate(v, &b); err != nil {
			report(d, err)
			return
		}
		if seen[v.ID] {
			report(d, errors.New("the Lake pipeline list repeated an ID while paging, refresh before trying again"))
			return
		}
		seen[v.ID] = true
		if known(m.Engine) && !slices.Contains(v.Engines, m.Engine.ValueString()) || known(m.Source) && !slices.Contains(v.Sources, m.Source.ValueString()) {
			continue
		}
		var item pipelineModel
		item.identity = b
		if err := fill(ctx, l.client, &item, v, d); err != nil {
			report(d, err)
			return
		}
		out = append(out, item.pipelineFields)
	}
	list, ds := types.ListValueFrom(ctx, m.Pipelines.ElementType(ctx), out)
	m.Pipelines = list
	d.Append(ds...)
	if !d.HasError() {
		d.Append(resp.State.Set(ctx, &m)...)
	}
}
