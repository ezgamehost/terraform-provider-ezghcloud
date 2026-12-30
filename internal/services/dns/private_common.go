package dns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/validate"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const privateOperationTimeout = 20 * time.Minute

var (
	privateSlug     = regexp.MustCompile(`^[a-z]{3}_[a-z0-9]{12}$`)
	privateRevision = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

func scopedID(s, prefix string) bool {
	return privateSlug.MatchString(s) && strings.HasPrefix(s, prefix+"_")
}

type privateID string

func (v privateID) Description(context.Context) string {
	if v == "project" {
		return "Use a prj_ ID or a project UUID."
	}
	return "Expected a " + string(v) + "_ ID followed by 12 lowercase letters or digits."
}
func (v privateID) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }
func (v privateID) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !known(req.ConfigValue) {
		return
	}
	id := req.ConfigValue.ValueString()
	if v == "project" {
		if !validate.ProjectID(id) {
			resp.Diagnostics.AddAttributeError(req.Path, "Invalid project ID", "Use a prj_ ID or a project UUID.")
		}
		return
	}
	if !scopedID(id, string(v)) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid resource ID", v.Description(ctx))
	}
}

func privatePath(c *client.Client, project string, rest ...string) string {
	return client.ProjectPath(c.OrganizationID, project, "private-zones", rest...)
}

func privateBase(id string) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id":              schema.StringAttribute{Computed: true, Description: id, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"organization_id": schema.StringAttribute{Computed: true, Description: "Organization selected by the provider.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"project_id":      privateRef("project", "Project that owns this resource."),
	}
}

func privateRef(prefix, description string) schema.StringAttribute {
	return schema.StringAttribute{Required: true, Description: description + " Changing it replaces the resource.",
		Validators: []validator.String{privateID(prefix)}, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}}
}

type privateResource struct{ client *client.Client }

func (r *privateResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}

// Each configurable field is immutable unless a resource implements Update.
func (*privateResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Unsupported change", "This resource has no in-place update. Review the replacement plan.")
}

func (r *privateResource) ready(d *diag.Diagnostics, org types.String) bool {
	if d.HasError() || missingProvider(d, r.client) {
		return false
	}
	if known(org) && org.ValueString() != r.client.OrganizationID {
		d.AddError("Organization mismatch", "The saved organization must match the configured provider.")
		return false
	}
	return true
}

// Import only within the explicitly selected project. A record owner or a
// recipient is part of the key, never a reason to search other projects.
func (r *privateResource) importKey(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse, format string, valid func([]string) bool, fields ...string) {
	if missingProvider(&resp.Diagnostics, r.client) {
		return
	}
	parts := strings.Split(req.ID, "/")
	if len(parts) != 2+len(fields) || !validate.ProjectID(parts[1]) || !valid(parts[2:]) {
		resp.Diagnostics.AddError("Invalid import identifier", "Expected organization_id/project_id/"+format+".")
		return
	}
	if parts[0] != r.client.OrganizationID {
		resp.Diagnostics.AddError("Organization mismatch", "Import using the organization configured on this provider.")
		return
	}
	for i, name := range append([]string{"organization_id", "project_id"}, fields...) {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(name), parts[i])...)
	}
	if fields[0] != "id" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), strings.Join(parts[2:], "/"))...)
	}
}

func isMissing(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && e.StatusCode == http.StatusNotFound
}

// A 404 can also mean the endpoint is disabled or the project is hidden.
// Return nil only when every page of the named collection confirms absence.
func collectionMissing(ctx context.Context, c *client.Client, svc, path, key, id string) error {
	items, err := client.ListNamed[struct{ Slug string }](ctx, c, svc, path, key)
	if err != nil {
		return fmt.Errorf("cannot confirm absence of %s: %w", id, err)
	}
	prefix, _, _ := strings.Cut(id, "_")
	for _, item := range items {
		if !scopedID(item.Slug, prefix) || item.Slug == id {
			return fmt.Errorf("the parent list did not confirm absence of %s", id)
		}
	}
	return nil
}

// Deleting a zone also removes its children. A 404 on its records or shares
// is conclusive only if the project still answers and no longer lists the zone.
func verifyZoneAbsent(ctx context.Context, c *client.Client, project, zone string, err error) error {
	if !isMissing(err) {
		return err
	}
	return collectionMissing(ctx, c, service, privatePath(c, project), "privateZones", zone)
}

func (r *privateResource) wait(ctx context.Context, service string, op client.AcceptedOperation, d *diag.Diagnostics) bool {
	ctx, cancel := context.WithTimeout(ctx, privateOperationTimeout)
	defer cancel()
	if err := r.client.WaitAccepted(ctx, service, op); err != nil {
		d.AddError("Private DNS operation did not complete", fmt.Sprintf("Operation %s on %s: %v. Refresh state before trying again.", op.ID, op.Slug(), err))
		return false
	}
	return true
}
