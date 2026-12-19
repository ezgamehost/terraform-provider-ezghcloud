package warehouse

import (
	"context"
	"errors"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Keep the API's stable code, request ID and required permission. Profile
// diagnostics must not contain upstream messages, field values or SQL.
func profileError(d *diag.Diagnostics, err error) {
	if err == nil {
		return
	}
	detail := err.Error()
	var api *client.Error
	if errors.As(err, &api) {
		switch api.Code {
		case "profile_in_use":
			detail += ". Release pipeline bindings and finish running work before deleting this profile."
		case "profile_name_taken":
			detail += ". Import the existing profile or choose a new name."
		case "credential_mismatch":
			detail += ". Check the pinned Secret field and version against the managed SQL user."
		}
	}
	d.AddError("Warehouse execution profile request failed", detail)
}

func (l *profileLookup) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m profileMetadata
	d := &resp.Diagnostics
	d.Append(req.Config.Get(ctx, &m)...)
	if !m.check(l.client, false, d) {
		return
	}
	v, err := m.get(ctx, l.client, false)
	if err != nil {
		profileError(d, err)
		return
	}
	m.fill(v)
	d.Append(resp.State.Set(ctx, &m)...)
}

func (r *profileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m profileModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	if !m.check(r.client, true, d) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.Timeout, d)
	defer cancel()
	body := m.validate(ctx, true, d)
	if d.HasError() {
		return
	}
	r.change(ctx, &m, nil, body, &resp.State, d)
}

// No ETag exists for rotation or deletion. Recheck the exact identity,
// immutable scope, pinned reference and revision from the saved plan before
// a write. Warehouse also serializes profile operations and checks bindings.
func (r *profileResource) unchanged(ctx context.Context, prior *profileModel, deleting bool, d *diag.Diagnostics) bool {
	v, err := prior.get(ctx, r.client, deleting)
	if err != nil {
		profileError(d, err)
		return false
	}
	if v == nil {
		return false
	}
	current := *prior
	current.load(ctx, v, d)
	if d.HasError() {
		return false
	}
	if !prior.sameScope(&current) || prior.credential() != current.credential() || !prior.Revision.Equal(current.Revision) ||
		v.Status != "available" && v.Status != "failed" {
		d.AddError("Execution profile changed after planning", "Refresh the profile and review its current revision before continuing.")
		return false
	}
	return true
}

func (r *profileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior profileModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	d.Append(req.State.Get(ctx, &prior)...)
	if !prior.check(r.client, false, d) {
		return
	}
	m.validate(ctx, true, d)
	if d.HasError() {
		return
	}
	if !m.sameScope(&prior) {
		d.AddError("Execution profile scope is immutable", "Create a separate profile for this scope.")
		return
	}
	if m.credential() == prior.credential() {
		prior.Timeout = m.Timeout
		d.Append(resp.State.Set(ctx, &prior)...)
		return
	}
	ctx, cancel := timeoutContext(ctx, m.Timeout, d)
	defer cancel()
	if d.HasError() || !r.unchanged(ctx, &prior, false, d) {
		return
	}
	r.change(ctx, &m, &prior, m.credential(), &resp.State, d)
}

func (r *profileResource) change(ctx context.Context, m, prior *profileModel, body any, state *tfsdk.State, d *diag.Diagnostics) {
	pending := *m
	route, event, revision := m.route(), "CreateExecutionProfile", int64(1)
	if prior != nil {
		// While rotating, Warehouse still serves the last verified reference.
		// A timeout or failure must not make an unverified version current.
		pending = *prior
		pending.Timeout = m.Timeout
		route = prior.route(prior.ID.ValueString(), "rotate")
		event, revision = "RotateExecutionProfile", prior.Revision.ValueInt64()+1
	}
	out, err := r.client.Do(ctx, service, "POST", route, body)
	if err != nil {
		profileError(d, err)
		return
	}
	if err = r.await(ctx, out, event, &pending, state, d); err != nil {
		var failed *client.OperationError
		if prior != nil && errors.As(err, &failed) {
			pending.Status = prior.Status
			pending.FailureCode = types.StringValue(failed.Code)
			d.Append(state.Set(ctx, &pending)...)
		}
		profileError(d, err)
		return
	}
	v, err := pending.get(ctx, r.client, false)
	if err != nil {
		profileError(d, err)
		return
	}
	actual := pending
	actual.load(ctx, v, d)
	if d.HasError() {
		return
	}
	if v.Status != "available" || v.Revision != revision || !m.sameScope(&actual) || m.credential() != actual.credential() {
		d.AddError("Cannot confirm execution profile revision", "Check the assigned profile and operation before retrying. The expected revision, status or scope differs.")
		return
	}
	d.Append(state.Set(ctx, &actual)...)
}

func (r *profileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m profileModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if !m.check(r.client, false, d) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.Timeout, d)
	defer cancel()
	if d.HasError() {
		return
	}
	v, err := m.get(ctx, r.client, true)
	if err != nil {
		profileError(d, err)
		return
	}
	if v != nil && known(m.OperationID) && v.Status == m.Status.ValueString() && (v.Status == "creating" || v.Status == "rotating" || v.Status == "deleting") {
		loc := client.OrgPath(v.OrganizationID, "operations", m.OperationID.ValueString())
		if err = r.client.Wait(ctx, service, loc); err != nil {
			var terminal *client.OperationError
			if !errors.As(err, &terminal) {
				profileError(d, err)
				return
			}
			d.AddWarning("Execution profile operation did not succeed", terminal.Error())
		}
		v, err = m.get(ctx, r.client, true)
		if err != nil {
			profileError(d, err)
			return
		}
	}
	if v == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	previous := m
	m.load(ctx, v, d)
	if d.HasError() {
		return
	}
	if known(previous.User) && !previous.sameScope(&m) {
		d.AddError("Execution profile scope changed", "The profile does not match its recorded immutable scope. Check its identity and import it before continuing.")
		return
	}
	if known(previous.Revision) && !previous.Revision.Equal(m.Revision) && previous.Status.ValueString() != "rotating" {
		d.AddWarning("Execution profile revision changed", "Review the current pinned Secret reference before applying a new rotation.")
	}
	d.Append(resp.State.Set(ctx, &m)...)
}

func (r *profileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m profileModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if !m.check(r.client, false, d) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.Timeout, d)
	defer cancel()
	if d.HasError() {
		return
	}
	if !r.unchanged(ctx, &m, true, d) {
		if !d.HasError() {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	out, err := r.client.Do(ctx, service, "DELETE", m.route(m.ID.ValueString()), nil)
	if err == nil {
		err = r.await(ctx, out, "DeleteExecutionProfile", &m, &resp.State, d)
	}
	if err != nil {
		profileError(d, err)
		return
	}
	resp.State.RemoveResource(ctx)
}

func (*profileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	p := strings.Split(req.ID, "/")
	if len(p) != 4 || !profileOrg(p[0]) || !hasPrefixID(p[1], "prj") || !hasPrefixID(p[2], "whs") || !hasPrefixID(p[3], "wep") {
		resp.Diagnostics.AddError("Invalid execution profile import", "Use organization_id/project_id/warehouse_id/execution_profile_id with whs_ and wep_ IDs.")
		return
	}
	for i, k := range []string{"organization_id", "project_id", "warehouse_id", "id"} {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(k), types.StringValue(p[i]))...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("operation_timeout"), types.StringValue(defaultTimeout))...)
}
