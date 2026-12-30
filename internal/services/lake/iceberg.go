package lake

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func validFormatVersion(version int64) bool { return version == 2 || version == 3 }

// A format upgrade is an explicit, irreversible Iceberg transaction. Never
// turn a difference into an implicit replacement, even alongside other edits.
func checkFormatChange(plan, old *tableModel, d *diag.Diagnostics) {
	if !known(plan.FormatVersion) || plan.FormatVersion.Equal(old.FormatVersion) {
		return
	}
	detail := "Refresh the table to read its current format before setting format_version."
	if known(old.FormatVersion) {
		if old.FormatVersion.ValueInt64() == 3 {
			detail = "Iceberg v3 tables cannot be downgraded. Omit format_version or set it to 3."
		} else {
			detail = "To upgrade an existing v2 table to v3, use a separate Iceberg upgrade-format-version commit, then refresh. Otherwise omit format_version or keep it at 2."
		}
	}
	d.AddAttributeError(path.Root("format_version"), "Iceberg format can only be selected at creation", detail)
}

// Counts include the containing field. Only top-level IDs are visible to
// Terraform. A map key and value each have an ID, as does a list element.
type typeCursor struct {
	rest   string
	fields int
}

func (p *typeCursor) take(prefix string) bool {
	var ok bool
	p.rest, ok = strings.CutPrefix(p.rest, prefix)
	return ok
}

func (p *typeCursor) parse(depth int) bool {
	p.fields++
	if p.fields > 128 || depth > 4 {
		return false
	}
	switch {
	case p.take("list<"):
		return p.parse(depth+1) && p.take(">")
	case p.take("map<string,"):
		p.fields++
		return p.parse(depth+1) && p.take(">")
	case p.take("struct<"):
		seen := map[string]bool{}
		for {
			name, rest, ok := strings.Cut(p.rest, ":")
			if !ok || !namePattern.MatchString(name) || seen[name] {
				return false
			}
			p.rest, seen[name] = rest, true
			if !p.parse(depth + 1) {
				return false
			}
			if !p.take(",") {
				return p.take(">")
			}
		}
	default:
		n := strings.IndexAny(p.rest, ",>")
		if strings.HasPrefix(p.rest, "decimal(") {
			n = strings.IndexByte(p.rest, ')') + 1
		} else if n < 0 {
			n = len(p.rest)
		}
		typ := p.rest[:n]
		p.rest = p.rest[n:]
		// Older top-level decimals also accept a zero-padded scale.
		if m := decimalPattern.FindStringSubmatch(typ); depth > 0 && len(m) == 3 && len(m[2]) > 1 && m[2][0] == '0' {
			return false
		}
		return validType(typ)
	}
}

func validateColumns(cols []column, parts []transform, assigned bool) error {
	if len(cols) < 1 || len(cols) > 128 {
		return errors.New("provide 1 to 128 columns")
	}
	names := make(map[string]column, len(cols))
	var p typeCursor
	for i, c := range cols {
		if !namePattern.MatchString(c.Name) || names[c.Name].Name != "" {
			return fmt.Errorf("column %d needs a unique lowercase SQL identifier", i+1)
		}
		if assigned && c.FieldID != int64(p.fields+1) {
			return errors.New("the Lake API returned missing or inconsistent field IDs")
		}
		p.rest = c.Type
		if !p.parse(0) || p.rest != "" {
			return fmt.Errorf("column %d needs a valid Lake type with at most four nested containers and 128 field IDs across the table", i+1)
		}
		names[c.Name] = c
	}
	if len(parts) == 0 {
		return nil
	}
	if len(parts) != 1 {
		return errors.New("choose a single partition transform")
	}
	t := parts[0]
	c := names[t.Column]
	switch t.Transform {
	case "day", "year", "month", "hour":
		if !c.Required || c.Type != "timestamptz" {
			return errors.New("time partitioning requires a required timestamptz column")
		}
	default:
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(t.Transform, "bucket["), "]"))
		if err != nil || n < 1 || n > 1024 || t.Transform != "bucket["+strconv.Itoa(n)+"]" {
			return errors.New("choose day, year, month, hour or bucket[N] with N from 1 to 1024")
		}
		if !c.Required || (c.Type != "int" && c.Type != "long" && c.Type != "string") {
			return errors.New("bucket partitioning requires a required int, long or string column")
		}
	}
	if len(t.fieldName()) > 63 {
		return errors.New("the generated Iceberg partition name must fit in 63 characters")
	}
	return nil
}

func (t transform) fieldName() string {
	suffix, _, _ := strings.Cut(t.Transform, "[")
	return t.Column + "_" + suffix
}

// A colliding name can already exist on older day tables. Allow refresh
// and existing columns, but never create a new collision.
func checkPartitionName(cols []column, parts []transform) error {
	if len(parts) == 1 {
		for _, c := range cols {
			if c.Name == parts[0].fieldName() {
				return fmt.Errorf("column %s conflicts with the generated partition name", c.Name)
			}
		}
	}
	return nil
}

var partitionAttrs = map[string]attr.Type{"column": types.StringType, "transform": types.StringType}

func (t *tableFields) partitions(d *diag.Diagnostics) ([]transform, bool) {
	if t.Partition.IsUnknown() || t.PartitionBy.IsUnknown() {
		return nil, false
	}
	if known(t.Partition) && known(t.PartitionBy) {
		d.AddAttributeError(path.Root("partition_by"), "Conflicting partition settings", "Choose partition_by or partition_by_day.")
		return nil, false
	}
	if known(t.Partition) {
		return []transform{{Column: t.Partition.ValueString(), Transform: "day"}}, true
	}
	if !known(t.PartitionBy) {
		return []transform{}, true
	}
	attrs := t.PartitionBy.Attributes()
	col, kind := attrs["column"].(types.String), attrs["transform"].(types.String)
	if col.IsUnknown() || kind.IsUnknown() {
		return nil, false
	}
	if kind.ValueString() == "day" {
		d.AddAttributeError(path.Root("partition_by"), "Use partition_by_day", "Specify the day partition column with partition_by_day.")
		return nil, false
	}
	return []transform{{Column: col.ValueString(), Transform: kind.ValueString()}}, true
}

func (t *tableFields) readPartition(parts []transform) {
	t.Partition = types.StringNull()
	t.PartitionBy = types.ObjectNull(partitionAttrs)
	if len(parts) == 1 {
		p := parts[0]
		if p.Transform == "day" {
			t.Partition = types.StringValue(p.Column)
		} else {
			t.PartitionBy = types.ObjectValueMust(partitionAttrs, map[string]attr.Value{"column": types.StringValue(p.Column), "transform": types.StringValue(p.Transform)})
		}
	}
}
