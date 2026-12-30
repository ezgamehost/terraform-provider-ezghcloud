package lake

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type identity struct {
	ID           types.String `tfsdk:"id"`
	Org          types.String `tfsdk:"organization_id"`
	Project      types.String `tfsdk:"project_id"`
	Name         types.String `tfsdk:"name"`
	Region       types.String `tfsdk:"region"`
	ResourceName types.String `tfsdk:"resource_name"`
	Status       types.String `tfsdk:"status"`
}

type async struct {
	OperationID types.String `tfsdk:"operation_id"`
	Timeout     types.String `tfsdk:"operation_timeout"`
}

type bucketFields struct {
	identity
	Mode       types.String `tfsdk:"storage_mode"`
	BucketID   types.String `tfsdk:"bucket_id"`
	BucketName types.String `tfsdk:"bucket_name"`
}
type bucketModel struct {
	bucketFields
	async
}
type namespaceModel struct {
	identity
	TableBucketID types.String `tfsdk:"table_bucket_id"`
}
type tableFields struct {
	writerFields
	identity
	NamespaceID   types.String `tfsdk:"namespace_id"`
	NamespaceName types.String `tfsdk:"namespace_name"`
	TableBucketID types.String `tfsdk:"table_bucket_id"`
	TableUUID     types.String `tfsdk:"table_uuid"`
	FormatVersion types.Int64  `tfsdk:"format_version"`
	Mode          types.String `tfsdk:"storage_mode"`
	SchemaID      types.Int64  `tfsdk:"schema_id"`
	FieldIDs      types.Map    `tfsdk:"field_ids"`
	Columns       types.List   `tfsdk:"columns"`
	Partition     types.String `tfsdk:"partition_by_day"`
	PartitionBy   types.Object `tfsdk:"partition_by"`
	History       types.Int64  `tfsdk:"history_hours"`
	Target        types.Int64  `tfsdk:"target_file_size_mib"`
}
type tableModel struct {
	tableFields
	async
}
type tableLookup struct {
	tableFields
	SnapshotID       types.String `tfsdk:"snapshot_id"`
	MetadataRevision types.Int64  `tfsdk:"metadata_revision"`
}

type model interface{ base() *identity }

func (b *identity) base() *identity { return b }
func (k kind) model() model {
	switch k {
	case connectionKind:
		return &connectionModel{}
	case pipelineKind:
		return &pipelineModel{}
	case bucketKind:
		return &bucketModel{}
	case namespaceKind:
		return &namespaceModel{}
	default:
		return &tableModel{}
	}
}

func (o *async) change() *async { return o }
func operation(m model) *async {
	if a, ok := m.(interface{ change() *async }); ok {
		return a.change()
	}
	return nil
}

func timeout(m model) (time.Duration, error) {
	value := defaultTimeout
	if o := operation(m); o != nil && known(o.Timeout) {
		value = o.Timeout.ValueString()
	}
	d, e := time.ParseDuration(value)
	if e != nil || d <= 0 {
		return 0, errors.New("use a positive duration such as 30m")
	}
	return d, nil
}

type columnModel struct {
	Name     types.String `tfsdk:"name"`
	Type     types.String `tfsdk:"type"`
	Required types.Bool   `tfsdk:"required"`
}

var columnType = types.ObjectType{AttrTypes: map[string]attr.Type{"name": types.StringType, "type": types.StringType, "required": types.BoolType}}

// columns returns known=false while an expression still determines the schema.
// A missing required flag is nullable, matching the nested attribute's default.
func columns(ctx context.Context, v types.List, d *diag.Diagnostics) (cols []column, complete bool) {
	if !known(v) {
		return nil, false
	}
	for _, elem := range v.Elements() {
		if elem.IsNull() {
			d.AddAttributeError(path.Root("columns"), "Invalid column", "Each column must define a name and type.")
			return nil, false
		}
		if elem.IsUnknown() {
			return nil, false
		}
	}
	var models []columnModel
	d.Append(v.ElementsAs(ctx, &models, false)...)
	if d.HasError() {
		return nil, false
	}
	for _, c := range models {
		if !known(c.Name) || !known(c.Type) || c.Required.IsUnknown() {
			return nil, false
		}
		cols = append(cols, column{Name: c.Name.ValueString(), Type: c.Type.ValueString(), Required: c.Required.ValueBool()})
	}
	return cols, true
}

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	decimalPattern = regexp.MustCompile(`^decimal\(([1-9][0-9]?),([0-9]{1,2})\)$`)
	idPattern      = regexp.MustCompile(`^[a-z]{3}_[a-z0-9]{12}$`)
	uuidPattern    = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func validID(id, prefix string) bool {
	return strings.HasPrefix(id, prefix+"_") && idPattern.MatchString(id)
}
func validOrg(s string) bool { return validID(s, "org") || uuidPattern.MatchString(s) }

func validType(t string) bool {
	switch t {
	case "string", "boolean", "int", "long", "double", "date", "timestamptz":
		return true
	}
	m := decimalPattern.FindStringSubmatch(t)
	if len(m) != 3 {
		return false
	}
	p, _ := strconv.Atoi(m[1])
	s, _ := strconv.Atoi(m[2])
	return p <= 38 && s <= p
}

// Comparing without IDs is safe only for an ordered prefix. Retain the actual
// assigned IDs when preparing the schema PUT.
func compatible(old, next []column) error {
	if len(next) < len(old) {
		return errors.New("existing columns cannot be removed")
	}
	for i, c := range next {
		if i >= len(old) {
			if c.Required {
				return errors.New("new columns must be nullable")
			}
		} else if prev := old[i]; c.Name != prev.Name || c.Type != prev.Type || c.Required != prev.Required {
			return errors.New("existing columns must stay unchanged and in order")
		}
	}
	return nil
}

func (r *catalogResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	m := r.model()
	d := &resp.Diagnostics
	d.Append(req.Config.Get(ctx, m)...)
	if d.HasError() {
		return
	}
	invalid := func(name, detail string) { d.AddAttributeError(path.Root(name), "Invalid Lake configuration", detail) }
	b := m.base()
	if r.kind != connectionKind && r.kind != pipelineKind && known(b.Name) && !namePattern.MatchString(b.Name.ValueString()) {
		invalid("name", "Use 1 to 63 lowercase letters, digits or underscores, starting with a letter.")
	}
	if known(b.Project) && !validID(b.Project.ValueString(), "prj") {
		invalid("project_id", "Use a project ID (prj_).")
	}
	if _, e := timeout(m); e != nil {
		invalid("operation_timeout", e.Error())
	}
	switch v := m.(type) {
	case *connectionModel:
		v.validate(ctx, false, d)
	case *pipelineModel:
		v.validateConfig(d)
	case *bucketModel:
		if known(v.Region) && strings.TrimSpace(v.Region.ValueString()) == "" {
			invalid("region", "Specify the Lake region.")
		}
		if known(v.BucketID) && !validID(v.BucketID.ValueString(), "bkt") {
			invalid("bucket_id", "Use an Object Storage bucket ID (bkt_).")
		}
		if !v.Mode.IsUnknown() {
			mode := v.Mode.ValueString()
			if v.Mode.IsNull() {
				mode = "managed"
			}
			switch mode {
			case "managed":
				if known(v.BucketID) {
					invalid("bucket_id", "Omit bucket_id for managed storage.")
				}
			case "customer":
				if v.BucketID.IsNull() {
					invalid("bucket_id", "Set bucket_id for customer storage.")
				}
			default:
				invalid("storage_mode", "Use managed or customer.")
			}
		}
	case *namespaceModel:
		if known(v.TableBucketID) && !validID(v.TableBucketID.ValueString(), "tbk") {
			invalid("table_bucket_id", "Use a Lake table bucket ID (tbk_).")
		}
		switch b.Name.ValueString() {
		case "information_schema", "pg_catalog", "system", "temp", "memory":
			invalid("name", "This namespace name is reserved by SQL.")
		}
	case *tableModel:
		if known(v.FormatVersion) && !validFormatVersion(v.FormatVersion.ValueInt64()) {
			invalid("format_version", "Choose Iceberg format version 2 or 3.")
		}
		if known(v.NamespaceID) && !validID(v.NamespaceID.ValueString(), "lns") {
			invalid("namespace_id", "Use a Lake namespace ID (lns_).")
		}
		if known(v.Partition) && v.Partition.ValueString() == "" {
			invalid("partition_by_day", "Choose a column or omit partition_by_day.")
		}
		if known(v.History) && (v.History.ValueInt64() < 24 || v.History.ValueInt64() > 720) {
			invalid("history_hours", "Choose 24 to 720 hours.")
		}
		if known(v.Target) && (v.Target.ValueInt64() < 16 || v.Target.ValueInt64() > 128) {
			invalid("target_file_size_mib", "Choose 16 to 128 MiB.")
		}
		parts, ready := v.partitions(d)
		if cols, ok := columns(ctx, v.Columns, d); ok {
			if e := validateColumns(cols, parts, false); e != nil {
				invalid("columns", e.Error())
			}
			if known(v.WritePolicy) && ready {
				_, _ = v.policy(ctx, cols, d)
			}
		}
	}
}

func (r *catalogResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.kind == pipelineKind {
		draftPlan(ctx, req, resp)
		return
	}
	if r.kind == connectionKind {
		connectionPlan(ctx, req, resp)
		return
	}
	if r.kind != tableKind || req.Plan.Raw.IsNull() {
		return
	}
	plan, old := &tableModel{}, &tableModel{}
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, plan)...)
	creating := req.State.Raw.IsNull()
	if !creating {
		d.Append(req.State.Get(ctx, old)...)
	}
	if d.HasError() {
		return
	}
	fresh := creating || !plan.Project.Equal(old.Project) || !plan.NamespaceID.Equal(old.NamespaceID) || !plan.Name.Equal(old.Name) || !plan.Partition.Equal(old.Partition) || !plan.PartitionBy.Equal(old.PartitionBy)
	// Terraform plans a replacement again with null state. Only default a
	// genuinely omitted format on that pass or on an initial create. An
	// unknown expression may still resolve to an explicit v2 choice.
	if fresh {
		var configured types.Int64
		d.Append(req.Config.GetAttribute(ctx, path.Root("format_version"), &configured)...)
		if d.HasError() {
			return
		}
		if configured.IsNull() {
			if creating {
				d.Append(resp.Plan.SetAttribute(ctx, path.Root("format_version"), types.Int64Value(3))...)
			} else if old.FormatVersion.ValueInt64() == 2 {
				d.AddAttributeWarning(path.Root("format_version"), "Replacement defaults to Iceberg v3", "Set format_version = 2 to keep v2 on the new table if your writers require it. A v3 table cannot be downgraded.")
			}
		}
	}
	if !creating {
		// Terraform can delete the original before resolving a replacement's
		// inputs. Check the format while the original is still in state.
		if fresh && plan.FormatVersion.IsUnknown() {
			d.AddAttributeError(path.Root("format_version"), "Unknown Iceberg format", "Resolve format_version before replacing the table, or omit it to use the default for a new table.")
		}
		checkFormatChange(plan, old, d)
		checkWriter(plan, old, fresh, d)
	}
	if d.HasError() {
		return
	}
	// Reject invalid replacement schemas during planning, before Terraform
	// can destroy the old table. Only unchanged in-place columns can retain
	// an existing name collision on a legacy day table.
	if fresh {
		if next, ok := columns(ctx, plan.Columns, d); ok {
			plan.checkNewNames(next, d)
		}
		return
	}
	// Terraform proposes null for an omitted nested object with required
	// children. Restoring the immutable policy at attribute level leaves all
	// other computed values unknown. Only restore them on an actual no-op.
	if plan.Columns.Equal(old.Columns) && plan.History.Equal(old.History) &&
		plan.Target.Equal(old.Target) && plan.Timeout.Equal(old.Timeout) &&
		plan.WritePolicy.Equal(old.WritePolicy) && plan.FormatVersion.Equal(old.FormatVersion) {
		resp.Plan.Raw = req.State.Raw.Copy()
		return
	}
	before, ok := columns(ctx, old.Columns, d)
	next, ok2 := columns(ctx, plan.Columns, d)
	if ok && ok2 {
		if err := compatible(before, next); err != nil {
			d.AddAttributeError(path.Root("columns"), "Unsupported Lake schema change", err.Error()+". Add nullable columns at the end or create a separate table.")
		} else {
			plan.checkNewNames(next[len(before):], d)
		}
	}
}

func (t *tableModel) checkNewNames(cols []column, d *diag.Diagnostics) {
	if parts, ready := t.partitions(d); ready {
		if err := checkPartitionName(cols, parts); err != nil {
			d.AddAttributeError(path.Root("columns"), "Invalid Lake schema", err.Error())
		}
	}
}
