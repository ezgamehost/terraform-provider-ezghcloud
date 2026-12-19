package lake

import (
	"context"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// The preview extends the existing table rather than introducing another
// resource that could contend for the same writer. Keep the stable schemas
// and their Terraform models unchanged until the preview ships.
type writerFields struct {
	WritePolicy      types.Object `tfsdk:"write_policy"`
	WriterPipelineID types.String `tfsdk:"writer_pipeline_id"`
	WriterStatus     types.String `tfsdk:"writer_status"`
	WriterGeneration types.Int64  `tfsdk:"writer_generation"`
}
type policyTableModel struct {
	tableModel
	writerFields
}
type policyTableLookup struct {
	tableLookup
	writerFields
}

func catalogModel(m model) model {
	if t, ok := m.(*policyTableModel); ok {
		return &t.tableModel
	}
	return m
}

type writePolicy struct {
	Mode      string   `json:"mode"`
	DayColumn string   `json:"dayColumn,omitempty"`
	Key       []string `json:"key,omitempty"`
}
type policyValue struct {
	Mode types.String `tfsdk:"mode"`
	Day  types.String `tfsdk:"day_column"`
	Key  types.List   `tfsdk:"key"`
}

func addWriterSchema(a map[string]schema.Attribute) {
	a["write_policy"] = schema.SingleNestedAttribute{
		Optional: true, Computed: true, PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
		Description: "Immutable policy. Omit to append on creation or keep the existing policy on import.",
		Attributes: map[string]schema.Attribute{
			"mode":       schema.StringAttribute{Required: true, Description: "append, replaceAll, replaceDays or merge."},
			"day_column": schema.StringAttribute{Optional: true, Description: "Required only for replaceDays. Matches partition_by_day."},
			"key":        schema.ListAttribute{Optional: true, ElementType: types.StringType, Description: "Ordered, required key fields for merge only."},
		},
	}
	a["writer_pipeline_id"] = computed("Pipeline that owns this table, including while paused.")
	a["writer_status"] = computed("open, unmaintained or managed.")
	a["writer_generation"] = schema.Int64Attribute{Computed: true, Description: "Current writer generation."}
}

func (p writePolicy) validate(cols []column, partition string) error {
	if p.Mode != "replaceDays" && p.DayColumn != "" {
		return errors.New("day_column applies only to replaceDays")
	}
	if p.Mode != "merge" && len(p.Key) > 0 {
		return errors.New("key applies only to merge")
	}
	switch p.Mode {
	case "append", "replaceAll":
	case "replaceDays":
		if p.DayColumn == "" || p.DayColumn != partition {
			return errors.New("day_column must match partition_by_day on a required timestamptz column")
		}
	case "merge":
		if partition != "" {
			return errors.New("merge requires an unpartitioned table")
		}
		if len(p.Key) == 0 {
			return errors.New("merge requires a nonempty ordered key")
		}
		eligible := map[string]bool{}
		for _, c := range cols {
			eligible[c.Name] = c.Required && (c.Type == "string" || c.Type == "int" || c.Type == "long" || c.Type == "date" || strings.HasPrefix(c.Type, "decimal("))
		}
		for _, key := range p.Key {
			if !eligible[key] {
				return errors.New("each merge key must name a distinct required string, integer, date or decimal column")
			}
			delete(eligible, key)
		}
	default:
		return errors.New("choose append, replaceAll, replaceDays or merge")
	}
	return nil
}

func (t *policyTableModel) policy(ctx context.Context, cols []column, d *diag.Diagnostics) (writePolicy, bool) {
	var v policyValue
	var p writePolicy
	d.Append(t.WritePolicy.As(ctx, &v, basetypes.ObjectAsOptions{})...)
	if d.HasError() || !known(v.Mode) || v.Day.IsUnknown() || v.Key.IsUnknown() {
		return p, false
	}
	p.Mode, p.DayColumn = v.Mode.ValueString(), v.Day.ValueString()
	if known(v.Key) {
		for _, k := range v.Key.Elements() {
			if k.IsUnknown() {
				return p, false
			}
		}
		d.Append(v.Key.ElementsAs(ctx, &p.Key, false)...)
	}
	if known(v.Day) && p.DayColumn == "" || known(v.Key) && len(p.Key) == 0 {
		d.AddAttributeError(path.Root("write_policy"), "Invalid table write policy", "Omit unused day_column and key. Neither may be empty.")
	} else if err := p.validate(cols, t.Partition.ValueString()); err != nil {
		d.AddAttributeError(path.Root("write_policy"), "Invalid table write policy", err.Error()+".")
	}
	return p, !d.HasError()
}

func (t *policyTableModel) readWriter(ctx context.Context, v *record, d *diag.Diagnostics) error {
	// Older catalog responses have no writer fields and are append-only.
	p := writePolicy{Mode: "append"}
	status := v.WriterStatus
	if v.WritePolicy != nil {
		p = *v.WritePolicy
		if status == "" || v.WriterGeneration < 0 || (v.WriterPipelineID != nil && !validID(*v.WriterPipelineID, "lpl")) ||
			(status == "managed") != (v.WriterPipelineID != nil) || p.validate(v.Columns, v.day()) != nil {
			return errors.New("the Lake API returned an invalid table write policy or writer identity")
		}
	} else if status != "" || v.WriterPipelineID != nil || v.WriterGeneration != 0 {
		return errors.New("the Lake API omitted the writer policy")
	} else {
		status = "open"
	}
	pv := policyValue{Mode: types.StringValue(p.Mode), Key: types.ListNull(types.StringType)}
	var ds diag.Diagnostics
	if p.DayColumn != "" {
		pv.Day = types.StringValue(p.DayColumn)
	}
	if len(p.Key) > 0 {
		pv.Key, ds = types.ListValueFrom(ctx, types.StringType, p.Key)
		d.Append(ds...)
	}
	t.WritePolicy, ds = types.ObjectValueFrom(ctx, map[string]attr.Type{"mode": types.StringType, "day_column": types.StringType, "key": types.ListType{ElemType: types.StringType}}, pv)
	d.Append(ds...)
	t.WriterPipelineID = types.StringPointerValue(v.WriterPipelineID)
	t.WriterStatus = types.StringValue(status)
	t.WriterGeneration = types.Int64Value(v.WriterGeneration)
	return nil
}

// Check the fresh GET even when the table was planned before the preview
// was enabled. An unrecognized status is not permission to detach or delete.
func (v *record) writerReleased() bool {
	if v.WriterPipelineID != nil {
		return false
	}
	if v.WritePolicy == nil {
		return v.WriterStatus == "" && v.WriterGeneration == 0
	}
	if v.WritePolicy.validate(v.Columns, v.day()) != nil {
		return false
	}
	if v.WritePolicy.Mode == "append" {
		return v.WriterStatus == "open" && v.WriterGeneration == 0
	}
	return v.WriterStatus == "unmaintained" && v.WriterGeneration > 0
}

func checkWriter(next, prior model, replacing bool, d *diag.Diagnostics) {
	t, ok := prior.(*policyTableModel)
	if !ok {
		return
	}
	p := next.(*policyTableModel)
	if known(t.WritePolicy) && known(p.WritePolicy) && !p.WritePolicy.Equal(t.WritePolicy) {
		d.AddAttributeError(path.Root("write_policy"), "Table write policy is immutable", "Create a separate table. Changing a write policy cannot transfer its writer or progress.")
	}
	if replacing && (known(t.WriterPipelineID) || t.WriterStatus.ValueString() == "managed") {
		d.AddError("Table has a pipeline writer", "Remove the writer explicitly before replacing this table. A paused pipeline still owns its targets.")
	}
}
