// Package lake manages the Lake catalog, source connections and pipeline definitions.
// File-based definitions keep SQL out of state.
package lake

import (
	"context"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	lookup "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	service        = "lake"
	defaultTimeout = "30m"
)

type kind struct {
	name, collection, prefix, description string
}

var (
	bucketKind    = kind{"table_bucket", "table-buckets", "tbk", "A Lake catalog with managed files or an existing EZGH Object Storage bucket. Destroy removes only an empty table bucket and releases its storage grant. Customer files and the underlying Object Storage bucket remain."}
	namespaceKind = kind{"namespace", "namespaces", "lns", "An Iceberg namespace in one Lake table bucket. Destroy requires an empty namespace."}
	tableKind     = kind{"table", "tables", "ltb", "An Iceberg table with an immutable write policy. The default is append. Create a separate table to change modes. Add nullable columns at the end and change maintenance settings in place. Destroy deletes a managed table or detaches a customer table, leaving its files in Object Storage. Use lifecycle { prevent_destroy = true } to guard important tables against replacement or deletion."}
	replace       = []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep          = []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
)

func Resources() []func() resource.Resource {
	return []func() resource.Resource{
		func() resource.Resource { return &catalogResource{kind: bucketKind} },
		func() resource.Resource { return &catalogResource{kind: namespaceKind} },
		func() resource.Resource { return &catalogResource{kind: tableKind} },
		func() resource.Resource { return &catalogResource{kind: connectionKind} },
		func() resource.Resource { return &catalogResource{kind: pipelineKind} },
		func() resource.Resource { return &activationResource{} },
	}
}

func DataSources() []func() datasource.DataSource {
	return []func() datasource.DataSource{
		func() datasource.DataSource { return &catalogLookup{kind: bucketKind} },
		func() datasource.DataSource { return &catalogLookup{kind: namespaceKind} },
		func() datasource.DataSource { return &catalogLookup{kind: tableKind} },
		func() datasource.DataSource { return &catalogLookup{kind: connectionKind} },
		func() datasource.DataSource { return &catalogLookup{kind: pipelineKind} },
		func() datasource.DataSource { return &pipelineList{} },
		func() datasource.DataSource { return &pipelineInspector{view: "plan"} },
		func() datasource.DataSource { return &pipelineInspector{view: "version"} },
		func() datasource.DataSource { return &pipelineInspector{view: "run"} },
	}
}

type catalogResource struct {
	kind
	client *client.Client
}
type catalogLookup struct {
	kind
	client *client.Client
}

func (r *catalogResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lake_" + r.name
}
func (d *catalogLookup) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lake_" + d.name
}
func configure(v any, c **client.Client, diagnostics *diag.Diagnostics) {
	if v == nil {
		return
	}
	var ok bool
	if *c, ok = v.(*client.Client); !ok || *c == nil {
		diagnostics.AddError("Invalid provider configuration", "Expected the EZGH Cloud API client.")
	}
}
func (r *catalogResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &r.client, &resp.Diagnostics)
}
func (d *catalogLookup) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &d.client, &resp.Diagnostics)
}

func immutable(desc string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, PlanModifiers: keep, Description: desc}
}

func computed(desc string) schema.StringAttribute {
	return schema.StringAttribute{Computed: true, Description: desc}
}

func (k kind) attributes() map[string]schema.Attribute {
	a := map[string]schema.Attribute{
		"id":              schema.StringAttribute{Computed: true, PlanModifiers: keep, Description: "Lake " + strings.ReplaceAll(k.name, "_", " ") + " ID (" + k.prefix + "_)."},
		"organization_id": schema.StringAttribute{Computed: true, PlanModifiers: keep, Description: "Organization managed by the configured provider."},
		"project_id":      schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Prefixed project ID (prj_). Changing it requires replacement."},
		"name":            schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Lowercase SQL identifier of 1 to 63 letters, digits or underscores, starting with a letter. Changing it requires replacement."},
		"region":          immutable("Lake region."),
		"resource_name":   immutable("Full Lake resource name for IAM policies."),
		"status":          computed("Current Lake status. A blocked storage grant requires explicit intervention."),
	}
	if k != namespaceKind {
		a["operation_id"] = computed("Last asynchronous operation started by this resource. Unavailable on import.")
		a["operation_timeout"] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(defaultTimeout), Description: "Maximum wait per change, including the operation and subsequent reads. Defaults to 30m."}
	}
	switch k {
	case connectionKind:
		addConnectionSchema(a)
	case pipelineKind:
		addPipelineSchema(a)
	case bucketKind:
		a["region"] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("us-west-1"), PlanModifiers: replace, Description: "Lake region. Defaults to us-west-1. Changing it requires replacement."}
		a["storage_mode"] = schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("managed"), PlanModifiers: replace, Description: "managed (default) for Lake-managed storage or customer to attach your own bucket. Changing it requires replacement."}
		a["bucket_id"] = schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Existing compatible EZGH Object Storage bucket (bkt_) in this project and region. Required for customer storage, omitted for managed storage. Changing it requires replacement."}
		a["bucket_name"] = immutable("Object Storage bucket name for customer storage.")
	case namespaceKind:
		a["table_bucket_id"] = schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Lake table bucket (tbk_). Changing it requires replacement."}
	case tableKind:
		a["table_bucket_id"] = immutable("Lake table bucket (tbk_).")
		a["namespace_id"] = schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "Lake namespace (lns_). Changing it requires replacement."}
		a["namespace_name"] = immutable("Namespace to use in qualified SQL names.")
		a["table_uuid"] = immutable("Iceberg table UUID.")
		a["format_version"] = schema.Int64Attribute{
			Optional: true, Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseNonNullStateForUnknown()},
			Description: "Iceberg format for a new table, 2 or 3. Choose 3 for row lineage if v3 is enabled for your project and supported by your clients. Omission keeps an existing table's current version but defaults to v2 on creation, including replacement. To upgrade v2 to v3, make a separate Iceberg upgrade-format-version commit, then refresh. Downgrades are unsupported.",
		}
		a["storage_mode"] = immutable("Storage mode inherited from the table bucket.")
		a["schema_id"] = schema.Int64Attribute{Computed: true, Description: "Current Iceberg schema ID."}
		a["field_ids"] = schema.MapAttribute{Computed: true, ElementType: types.Int64Type, Description: "Iceberg field IDs keyed by column name."}
		a["columns"] = schema.ListNestedAttribute{
			Required: true, Description: "Ordered columns with up to 128 field IDs including nested fields, list elements, map keys and map values. Add nullable columns at the end.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"name":     schema.StringAttribute{Required: true, Description: "Unique lowercase SQL identifier, 1 to 63 characters."},
				"type":     schema.StringAttribute{Required: true, Description: "string, boolean, int, long, double, date, timestamptz, or decimal(p,s) with precision 1 to 38 and scale 0 to p. Nest up to four levels using struct<name:type,...>, list<type> and map<string,type> without spaces. Nested columns require the append policy."},
				"required": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false), Description: "Require a non-null value. Defaults to false."},
			}},
		}
		a["partition_by_day"] = schema.StringAttribute{Optional: true, PlanModifiers: replace, Description: "Partition by the UTC day of this required timestamptz column, whose name may have at most 59 characters. Omit when using partition_by. Changing it requires replacement."}
		a["partition_by"] = schema.SingleNestedAttribute{
			Optional: true, PlanModifiers: []planmodifier.Object{objectplanmodifier.RequiresReplace()},
			Description: "One partition transform for an append table. Use partition_by_day for day partitioning. Omit both to leave the table unpartitioned. Changing it requires replacement.",
			Attributes: map[string]schema.Attribute{
				"column":    schema.StringAttribute{Required: true, Description: "Required top-level timestamptz column for time transforms, or required int, long or string column for buckets."},
				"transform": schema.StringAttribute{Required: true, Description: "year, month or hour in UTC, or bucket[N] with 1 to 1024 buckets."},
			},
		}
		a["history_hours"] = schema.Int64Attribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}, Description: "Snapshot retention in hours, 24 to 720. Lake starts at 24. Omit to keep the current value."}
		a["target_file_size_mib"] = schema.Int64Attribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}, Description: "Compaction target in MiB, 16 to 128. Lake starts at 128. Omit to keep the current value."}
		addWriterSchema(a)
	}
	return a
}

func (r *catalogResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{Description: r.description, Attributes: r.attributes()}

}

func (d *catalogLookup) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := map[string]lookup.Attribute{}
	fields := d.attributes()
	for key, field := range fields {
		if key == "operation_id" || key == "operation_timeout" || key == "renewal_generation" || key == "definition_sha256" || field.IsSensitive() {
			continue
		}
		description, _, _ := strings.Cut(field.GetDescription(), " Changing it")
		switch key {
		case "bucket_id":
			description = "Object Storage bucket ID for customer storage."
		case "storage_mode":
			description = "Whether Lake manages the files (managed) or they belong to the customer (customer)."
		case "region":
			description = "Lake region."
		case "partition_by_day":
			description = "UTC day partition column, or null when using a different partition layout."
		case "partition_by":
			description = "Column and transform for year, month, hour or bucket partitions. Null for day and unpartitioned tables."
		case "target_file_size_mib":
			description = "Current target file size in MiB."
		case "history_hours":
			description = "Current snapshot retention in hours."
		case "format_version":
			description = "Iceberg table format version."
		}
		switch t := field.GetType().(type) {
		case types.ObjectType:
			a[key] = lookup.ObjectAttribute{Computed: true, AttributeTypes: t.AttrTypes, Description: description}
		case types.MapType:
			a[key] = lookup.MapAttribute{Computed: true, ElementType: t.ElemType, Description: description}
		case types.ListType:
			if key == "columns" {
				description = "Ordered Iceberg columns with name, type and required."
			}
			a[key] = lookup.ListAttribute{Computed: true, ElementType: t.ElemType, Description: description}
		default:
			switch field.GetType() {
			case types.BoolType:
				a[key] = lookup.BoolAttribute{Computed: true, Description: description}
			case types.Int64Type:
				a[key] = lookup.Int64Attribute{Computed: true, Description: description}
			default:
				input := key == "id" || key == "project_id"
				a[key] = lookup.StringAttribute{Required: input, Computed: !input, Description: description}
			}
		}
	}
	if d.kind == tableKind {
		a["snapshot_id"] = lookup.StringAttribute{Computed: true, Description: "Current Iceberg snapshot ID as a decimal string, or null on an empty table."}
		a["metadata_revision"] = lookup.Int64Attribute{Computed: true, Description: "Current metadata revision."}
	}
	resp.Schema = lookup.Schema{Description: "Read a Lake " + strings.ReplaceAll(d.name, "_", " ") + " by its ID and project.", Attributes: a}
}

func known(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }
