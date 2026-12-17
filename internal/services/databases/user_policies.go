package databases

import (
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type budgetView struct {
	Mode                               string
	StatementTimeoutMS, MaxConnections *int64
}

type poolView struct {
	PoolSize, MaxClientConnections *int64
}

func userPolicySchema(a map[string]schema.Attribute) {
	a["authentication"] = schema.StringAttribute{
		Optional: true, Computed: true, Default: stringdefault.StaticString("password"),
		Description: "Immutable authentication method. Use password (default) for a generated Secret or iam for short-lived query sessions. IAM requires readOnly or readWrite on a managed logical database.",
	}
	a["query_budget_mode"] = schema.StringAttribute{Optional: true, Description: "Use observe for sampled activity or enforce for native limits on new sessions. Set statement_timeout_ms, max_connections or both. Remove all three fields to clear a budget."}
	a["statement_timeout_ms"] = schema.Int64Attribute{Optional: true, Description: "Statement duration in milliseconds, from 1 to 86400000. On PostgreSQL and MariaDB the enforced default can be overridden by the client. Percona Server supports observation only."}
	a["max_connections"] = schema.Int64Attribute{Optional: true, Description: "Engine login sessions per server, including idle and pooled backends, from 1 to 100000."}
	a["pool_size"] = schema.Int64Attribute{Optional: true, Description: "Backend connections per logical database for a PostgreSQL password user, from 1 to 20. Subject to the database and per-user connection limits. Applies when pooling is enabled."}
	a["max_pool_clients"] = schema.Int64Attribute{Optional: true, Description: "Pooled clients across all logical databases for a PostgreSQL password user, from 1 to 500. Remove both pool fields to restore the defaults."}
}

func (m userModel) validatePolicies(old userModel, diags *diag.Diagnostics) {
	bad := func(field, summary, detail string) { diags.AddAttributeError(path.Root(field), summary, detail) }
	if known(m.Authentication) {
		if m.Authentication.ValueString() != "password" && !m.iam() {
			bad("authentication", "Invalid authentication", "Use password or iam.")
		}
		if known(old.Authentication) && !old.Authentication.Equal(m.Authentication) && m.DatabaseID.Equal(old.DatabaseID) && m.ProjectID.Equal(old.ProjectID) && m.Name.Equal(old.Name) {
			bad("authentication", "Authentication is immutable", "Create another database user for a different authentication method.")
		}
	}
	if m.iam() {
		if m.Preset.ValueString() == "owner" {
			bad("preset", "Invalid IAM preset", "Use readOnly or readWrite for IAM authentication.")
		}
		if known(m.PoolSize) || known(m.MaxPoolClients) {
			bad("authentication", "Pool settings require password authentication", "Remove pool_size and max_pool_clients for this IAM user.")
		}
	}
	if known(m.BudgetMode) {
		if v := m.BudgetMode.ValueString(); v != "observe" && v != "enforce" {
			bad("query_budget_mode", "Invalid query budget mode", "Use observe or enforce.")
		}
		if m.StatementTimeoutMS.IsNull() && m.MaxConnections.IsNull() {
			bad("query_budget_mode", "Missing query budget limit", "Set statement_timeout_ms, max_connections or both.")
		}
	} else if m.BudgetMode.IsNull() && (known(m.StatementTimeoutMS) || known(m.MaxConnections)) {
		bad("query_budget_mode", "Missing query budget mode", "Use observe or enforce with a query limit.")
	}
	for _, limit := range []struct {
		field, summary, detail string
		value                  types.Int64
		max                    int64
	}{
		{"statement_timeout_ms", "Invalid statement timeout", "Use 1 through 86400000 milliseconds.", m.StatementTimeoutMS, 86400000},
		{"max_connections", "Invalid connection limit", "Use 1 through 100000 connections.", m.MaxConnections, 100000},
		{"pool_size", "Invalid pool size", "Use 1 through 20 connections.", m.PoolSize, 20},
		{"max_pool_clients", "Invalid pool client limit", "Use 1 through 500 clients.", m.MaxPoolClients, 500},
	} {
		if known(limit.value) && (limit.value.ValueInt64() < 1 || limit.value.ValueInt64() > limit.max) {
			bad(limit.field, limit.summary, limit.detail)
		}
	}
}

func (m userModel) iam() bool { return m.Authentication.ValueString() == "iam" }

// A document is replaced as a unit. No field is sent on create for an
// unconfigured feature, so password users also work against older servers.
func (m userModel) policies(old userModel, body map[string]any) {
	if !m.BudgetMode.Equal(old.BudgetMode) || !m.StatementTimeoutMS.Equal(old.StatementTimeoutMS) || !m.MaxConnections.Equal(old.MaxConnections) {
		body["queryBudget"] = nil
		if known(m.BudgetMode) {
			b := map[string]any{"mode": m.BudgetMode.ValueString()}
			setInt(b, "statementTimeoutMs", m.StatementTimeoutMS)
			setInt(b, "maxConnections", m.MaxConnections)
			body["queryBudget"] = b
		}
	}
	if !m.PoolSize.Equal(old.PoolSize) || !m.MaxPoolClients.Equal(old.MaxPoolClients) {
		body["poolSettings"] = nil
		if known(m.PoolSize) || known(m.MaxPoolClients) {
			b := map[string]any{}
			setInt(b, "poolSize", m.PoolSize)
			setInt(b, "maxClientConnections", m.MaxPoolClients)
			body["poolSettings"] = b
		}
	}
}

func (m *userModel) fillPolicies(v childView) {
	if v.Authentication != nil {
		m.Authentication = types.StringValue(*v.Authentication)
	} else if !m.iam() {
		m.Authentication = types.StringValue("password")
	}
	m.BudgetMode, m.StatementTimeoutMS, m.MaxConnections = types.StringNull(), types.Int64Null(), types.Int64Null()
	m.PoolSize, m.MaxPoolClients = types.Int64Null(), types.Int64Null()
	if b := v.QueryBudget; b != nil {
		m.BudgetMode = types.StringValue(b.Mode)
		m.StatementTimeoutMS = types.Int64PointerValue(b.StatementTimeoutMS)
		m.MaxConnections = types.Int64PointerValue(b.MaxConnections)
	}
	if p := v.PoolSettings; p != nil {
		m.PoolSize = types.Int64PointerValue(p.PoolSize)
		m.MaxPoolClients = types.Int64PointerValue(p.MaxClientConnections)
	}
}
