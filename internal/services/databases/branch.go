package databases

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type endpointView struct {
	Hostname string
	Port     int64
}

func endpointFields(v *endpointView) (types.String, types.Int64) {
	if v == nil {
		return types.StringNull(), types.Int64Null()
	}
	return types.StringValue(v.Hostname), types.Int64Value(v.Port)
}

type branchView struct {
	Database, Mode, Time string
	ExpiresAt            *string
}

func (f *databaseFields) connectionAndBranch(v databaseView) {
	f.PoolingEnabled = types.BoolValue(v.PoolingEnabled)
	f.PooledEndpointHostname, f.PooledEndpointPort = endpointFields(v.PooledEndpoint)
	f.ReaderEndpointHostname, f.ReaderEndpointPort = endpointFields(v.ReaderEndpoint)
	f.BranchDatabaseID, f.BranchMode = types.StringNull(), types.StringNull()
	f.BranchSourceTime, f.BranchExpiresAt = types.StringNull(), types.StringNull()
	if b := v.Branch; b != nil {
		f.BranchDatabaseID = types.StringValue(b.Database)
		f.BranchMode = types.StringValue(b.Mode)
		f.BranchSourceTime = types.StringValue(b.Time)
		f.BranchExpiresAt = types.StringPointerValue(b.ExpiresAt)
	}
}

var branchIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

// branchRequest is used at plan and again at apply, when references have
// resolved. Never silently ignore a mask or downgrade a masked copy to full.
func (m *databaseModel) branchRequest(ctx context.Context, apply bool, d *diag.Diagnostics) map[string]any {
	if !apply && (m.BranchDatabaseID.IsUnknown() || m.BranchTime.IsUnknown() || m.BranchExpiresInSeconds.IsUnknown() || m.BranchMasks.IsUnknown()) {
		return nil
	}
	if !known(m.BranchDatabaseID) && !known(m.BranchMode) && !known(m.BranchTime) && !known(m.BranchExpiresInSeconds) && !known(m.BranchMasks) {
		return nil
	}
	invalid := func(field, reason string) { d.AddAttributeError(path.Root(field), "Invalid database branch", reason) }
	if known(m.SourceBackupID) || known(m.SourceDatabaseID) || known(m.SourceTime) {
		invalid("branch_database_id", "Choose one branch or restore source.")
	}
	parent := m.BranchDatabaseID.ValueString()
	if !strings.HasPrefix(parent, "dbi_") || !prefixedID.MatchString(parent) {
		invalid("branch_database_id", "Supply a parent database ID starting with dbi_.")
	}
	mode := m.BranchMode.ValueString()
	if !known(m.BranchMode) {
		mode = "schema"
	}
	if mode != "full" && mode != "schema" && mode != "masked" {
		invalid("branch_mode", "Choose schema, full or masked.")
	}
	b := map[string]any{"database": parent, "mode": mode}
	if known(m.BranchTime) {
		at, err := time.Parse(time.RFC3339Nano, m.BranchTime.ValueString())
		if err != nil || at.IsZero() || at.Nanosecond() != 0 {
			invalid("branch_time", "Use a whole second in RFC 3339 format.")
		}
		b["time"] = m.BranchTime.ValueString()
	}
	if known(m.BranchExpiresInSeconds) {
		ttl := m.BranchExpiresInSeconds.ValueInt64()
		if ttl < 300 || ttl > 2592000 || m.DeletionProtection.ValueBool() {
			invalid("branch_expires_in_seconds", "Choose 300 through 2592000 seconds and turn off deletion protection.")
		}
		b["expiresInSeconds"] = ttl
	}
	if mode != "masked" {
		if known(m.BranchMasks) {
			invalid("branch_masks", "Only masked copies accept branch_masks.")
		}
		return b
	}
	if len(m.BranchMasks.Elements()) < 1 || len(m.BranchMasks.Elements()) > 64 {
		invalid("branch_masks", "Choose 1 to 64 columns for a masked copy.")
		return nil
	}
	if !apply {
		for _, v := range m.BranchMasks.Elements() {
			if v.IsUnknown() {
				return nil
			}
		}
	}
	masks, diagnostics := stringMap(ctx, m.BranchMasks)
	d.Append(diagnostics...)
	var values []map[string]string
	for _, key := range slices.Sorted(maps.Keys(masks)) {
		parts := strings.Split(key, ".")
		method := masks[key]
		valid := len(parts) == 3 || len(parts) == 4
		if known(m.Engine) {
			valid = valid && ((m.Engine.ValueString() == "postgresql") == (len(parts) == 4))
		}
		for _, field := range parts {
			valid = valid && branchIdentifier.MatchString(field)
		}
		if !valid || (method != "null" && method != "redact") {
			invalid("branch_masks", "Use database.schema.table.column on PostgreSQL or database.table.column on other engines, with simple identifiers and the method null or redact.")
			return nil
		}
		val := map[string]string{"logicalDatabase": parts[0], "table": parts[len(parts)-2], "column": parts[len(parts)-1], "method": method}
		if len(parts) == 4 {
			val["schema"] = parts[1]
		}
		values = append(values, val)
	}
	b["masks"] = values
	return b
}

func (m *databaseModel) checkBranchUpdate(state *databaseModel, d *diag.Diagnostics) {
	if !m.BranchDatabaseID.Equal(state.BranchDatabaseID) || !m.BranchMode.Equal(state.BranchMode) ||
		!m.BranchMasks.Equal(state.BranchMasks) || !m.BranchTime.Equal(state.BranchTime) || !m.BranchExpiresInSeconds.Equal(state.BranchExpiresInSeconds) {
		d.AddError("Branch settings are immutable", "Create a separate database to change the branch parent, mode, time, masks or expiration. For an imported database omit branch_time, branch_masks and branch_expires_in_seconds.")
	}
	if known(state.BranchExpiresAt) && m.DeletionProtection.ValueBool() {
		d.AddAttributeError(path.Root("deletion_protection"), "Branch has an expiration", "An expiring database branch cannot be protected from deletion.")
	}
}
