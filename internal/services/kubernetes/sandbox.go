package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const sandboxTimeout = "30m"

var sandboxStrongTag = regexp.MustCompile(`^"[!#-~]+"$`)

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

// Keep the strong ETag from the single-resource GET with the state used for
// planning. Never silently rebase a saved change on a newer generation.
func readSandbox(ctx context.Context, c *client.Client, p string, view any) (string, error) {
	out, err := c.Do(ctx, service, http.MethodGet, p, nil)
	if err != nil {
		return "", err
	}
	tag := out.Header.Get("ETag")
	if len(out.Header.Values("ETag")) != 1 || !sandboxStrongTag.MatchString(tag) {
		return "", errors.New("the Kubernetes response lacks a single strong ETag. Refresh before changing this resource")
	}
	if err := out.Decode(view); err != nil {
		return "", err
	}
	return tag, nil
}

func changeSandbox(ctx context.Context, c *client.Client, method, p string, body any, tag string) (*client.Response, error) {
	if !sandboxStrongTag.MatchString(tag) {
		return nil, errors.New("missing strong ETag. Refresh and create a new plan before changing this resource")
	}
	out, err := c.DoWithHeaders(ctx, service, method, p, body, http.Header{"If-Match": {tag}})
	var e *client.Error
	if errors.As(err, &e) && e.StatusCode == http.StatusPreconditionFailed {
		return nil, fmt.Errorf("the settings changed after the last read. Refresh and review a new plan: %w", err)
	}
	if err == nil && (out.StatusCode != http.StatusAccepted || operationID(out).ValueString() == "") {
		return nil, errors.New("the Kubernetes response lacks the expected operation. Refresh before retrying")
	}
	return out, err
}
