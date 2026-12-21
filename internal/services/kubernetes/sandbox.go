package kubernetes

import (
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const sandboxTimeout = "30m"

func sandboxAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"organization_id":   schema.StringAttribute{Computed: true, Description: "Organization managed by the configured provider.", PlanModifiers: keepString},
		"project_id":        schema.StringAttribute{Required: true, Description: "Project containing the cluster. Changing it requires replacement.", PlanModifiers: replace},
		"cluster_id":        schema.StringAttribute{Required: true, Description: "Cluster ID (kcl_). Changing it requires replacement.", PlanModifiers: replace},
		"status":            schema.StringAttribute{Computed: true, Description: "Current status reported by Kubernetes."},
		"reason":            schema.StringAttribute{Computed: true, Description: "Reason for a delay or failure, when provided."},
		"generation":        schema.Int64Attribute{Computed: true, Description: "Current configuration generation."},
		"etag":              schema.StringAttribute{Computed: true, Description: "Strong ETag of the last read. A concurrent change requires a fresh plan."},
		"operation_id":      schema.StringAttribute{Computed: true, Description: "Most recent operation started by this resource. Empty after import."},
		"operation_timeout": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(sandboxTimeout), Description: "Maximum wait for each operation. Defaults to 30m."},
	}
}

func sandboxValidateID(d *diag.Diagnostics, key, prefix string, value types.String) {
	if known(value) && (!strings.HasPrefix(value.ValueString(), prefix) || !prefixedID.MatchString(value.ValueString())) {
		d.AddAttributeError(path.Root(key), "Invalid "+key, "Use a prefixed "+prefix+" ID.")
	}
}

func sandboxValidateTimeout(d *diag.Diagnostics, timeout types.String) {
	if known(timeout) {
		if duration, err := time.ParseDuration(timeout.ValueString()); err != nil || duration <= 0 {
			d.AddAttributeError(path.Root("operation_timeout"), "Invalid operation timeout", "Use a positive duration, for example 30m.")
		}
	}
}
