package lake

import (
	"context"
	"errors"
	"fmt"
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
	identity
	NamespaceID   types.String `tfsdk:"namespace_id"`
	NamespaceName types.String `tfsdk:"namespace_name"`
	TableBucketID types.String `tfsdk:"table_bucket_id"`
	TableUUID     types.String `tfsdk:"table_uuid"`
	Mode          types.String `tfsdk:"storage_mode"`
	SchemaID      types.Int64  `tfsdk:"schema_id"`
	FieldIDs      types.Map    `tfsdk:"field_ids"`
	Columns       types.List   `tfsdk:"columns"`
	Partition     types.String `tfsdk:"partition_by_day"`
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
func (k kind) model(preview bool) model {
	if preview && k == tableKind {
		return &policyTableModel{}
	}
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

func validColumns(cols []column, day string) error {
	if len(cols) < 1 || len(cols) > 128 {
		return errors.New("provide 1 to 128 columns")
	}
	names := map[string]column{}
	for i, c := range cols {
		if !namePattern.MatchString(c.Name) || names[c.Name].Name != "" {
			return fmt.Errorf("column %d needs a unique lowercase SQL identifier", i+1)
		}
		if !validType(c.Type) {
			return fmt.Errorf("column %d has an unsupported Iceberg type", i+1)
		}
		names[c.Name] = c
	}
	if day != "" && (len(day) > 59 || names[day].Type != "timestamptz" || !names[day].Required) {
		return errors.New("partition_by_day must name a required timestamptz column of at most 59 characters")
	}
	return nil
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
	m := r.model(r.preview)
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
	switch v := catalogModel(m).(type) {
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
		if cols, ok := columns(ctx, v.Columns, d); ok {
			if e := validColumns(cols, v.Partition.ValueString()); e != nil {
				invalid("columns", e.Error())
			}
			if t, ok := m.(*policyTableModel); ok && known(t.WritePolicy) && !t.Partition.IsUnknown() {
				_, _ = t.policy(ctx, cols, d)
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
	if r.kind != tableKind || req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	nextModel, oldModel := r.model(r.preview), r.model(r.preview)
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, nextModel)...)
	d.Append(req.State.Get(ctx, oldModel)...)
	if d.HasError() {
		return
	}
	plan, old := catalogModel(nextModel).(*tableModel), catalogModel(oldModel).(*tableModel)
	replacing := !plan.Project.Equal(old.Project) || !plan.NamespaceID.Equal(old.NamespaceID) || !plan.Name.Equal(old.Name) || !plan.Partition.Equal(old.Partition)
	checkWriter(nextModel, oldModel, replacing, d)
	// A replacement creates a fresh schema.
	if replacing || d.HasError() {
		return
	}
	// Terraform proposes null for an omitted nested object with required
	// children. Restoring the immutable policy at attribute level leaves all
	// other computed values unknown. Only restore them on an actual no-op.
	if r.preview && plan.Columns.Equal(old.Columns) && plan.History.Equal(old.History) &&
		plan.Target.Equal(old.Target) && plan.Timeout.Equal(old.Timeout) &&
		nextModel.(*policyTableModel).WritePolicy.Equal(oldModel.(*policyTableModel).WritePolicy) {
		resp.Plan.Raw = req.State.Raw.Copy()
		return
	}
	before, ok := columns(ctx, old.Columns, d)
	next, ok2 := columns(ctx, plan.Columns, d)
	if ok && ok2 {
		if err := compatible(before, next); err != nil {
			d.AddAttributeError(path.Root("columns"), "Unsupported Lake schema change", err.Error()+". Add nullable columns at the end or create a separate table.")
		}
	}
}
