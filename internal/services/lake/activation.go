package lake

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// An activation is a receipt for an explicit, reviewed version. A changed
// active pointer never causes us to reactivate an old version on refresh.
type activationResource struct{ client *client.Client }

type activationModel struct {
	identity
	async
	PipelineID       types.String `tfsdk:"pipeline_id"`
	PlanDigest       types.String `tfsdk:"plan_digest"`
	Version          types.Int64  `tfsdk:"version"`
	Active           types.Bool   `tfsdk:"active"`
	DefinitionDigest types.String `tfsdk:"definition_digest"`
	Bot              types.String `tfsdk:"run_as_bot_id"`
	Trigger          types.String `tfsdk:"trigger"`
	CreatedAt        types.String `tfsdk:"created_at"`
}

func (r *activationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lake_pipeline_activation"
}
func (r *activationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &r.client, &resp.Diagnostics)
}
func (r *activationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	fields := pipelineKind.attributes()
	a := map[string]schema.Attribute{}
	for _, key := range []string{"id", "organization_id", "project_id", "name", "region", "resource_name", "status", "operation_id", "operation_timeout"} {
		a[key] = fields[key]
	}
	a["pipeline_id"] = schema.StringAttribute{Required: true, Description: "Lake pipeline ID (lpl_). Import its active version first if it already has one."}
	a["plan_digest"] = schema.StringAttribute{Required: true, Description: "Exact reviewed Lake plan digest. Set a new known digest to explicitly activate a new version."}
	a["version"] = schema.Int64Attribute{Computed: true, Description: "Activated version number."}
	a["active"] = schema.BoolAttribute{Computed: true, Description: "Whether this version is still selected, including while paused or blocked."}
	a["definition_digest"] = computed("Digest of the activated definition.")
	a["run_as_bot_id"] = computed("Bot bound to this version.")
	a["trigger"] = computed("Trigger of this version.")
	a["created_at"] = computed("Time this version was created.")
	resp.Schema = schema.Schema{Attributes: a, Description: "Activate a reviewed draft without launching a run or resetting progress. Requires lake.pipelines.activate, lake.pipelines.plan, lake.pipelines.readDefinition, bots.pass on the exact bot, and graph setup consent. Removal only forgets the receipt and leaves scheduling unchanged."}
}

func (m *activationModel) validate(prior *activationModel, d *diag.Diagnostics) {
	if !known(m.PlanDigest) || !digestPattern.MatchString(m.PlanDigest.ValueString()) {
		d.AddAttributeError(path.Root("plan_digest"), "Supply a reviewed plan digest", "Plan the draft separately, review the result and set its known lowercase SHA-256 before planning activation.")
	}
	if !validID(m.PipelineID.ValueString(), "lpl") || !validID(m.Project.ValueString(), "prj") {
		d.AddError("Invalid activation target", "Supply known, prefixed project and pipeline IDs from the reviewed plan.")
	}
	if _, err := timeout(m); err != nil {
		d.AddAttributeError(path.Root("operation_timeout"), "Invalid operation timeout", err.Error())
	}
	if prior != nil {
		if !m.PipelineID.Equal(prior.PipelineID) || !m.Project.Equal(prior.Project) {
			d.AddError("Cannot retarget an activation", "Use a separate activation for the other pipeline.")
		}
		if !m.PlanDigest.Equal(prior.PlanDigest) && !prior.Active.ValueBool() {
			d.AddError("The active version changed", "Import the current active version before approving another plan.")
		}
	}
}

func (r *activationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	d := &resp.Diagnostics
	var m activationModel
	d.Append(req.Plan.Get(ctx, &m)...)
	var prior *activationModel
	if !req.State.Raw.IsNull() {
		prior = &activationModel{}
		d.Append(req.State.Get(ctx, prior)...)
	}
	if !d.HasError() {
		m.validate(prior, d)
	}
}

func (r *activationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m activationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	r.apply(ctx, &m, nil, &resp.State, &resp.Diagnostics)
}
func (r *activationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior activationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	r.apply(ctx, &m, &prior, &resp.State, &resp.Diagnostics)
}

func (r *activationResource) apply(ctx context.Context, m, prior *activationModel, state *tfsdk.State, d *diag.Diagnostics) {
	if d.HasError() {
		return
	}
	m.validate(prior, d)
	m.ID = m.PipelineID
	if !pipelineKind.check(r.client, m, false, d) {
		return
	}
	if prior != nil {
		if !pipelineKind.check(r.client, prior, false, d) || !prior.ID.Equal(m.ID) {
			d.AddError("Invalid activation state", "Import the selected pipeline version again.")
			return
		}
		if m.PlanDigest.Equal(prior.PlanDigest) {
			prior.Timeout = m.Timeout
			d.Append(state.Set(ctx, prior)...)
			return
		}
	}
	ctx, cancel := bounded(ctx, m, d)
	defer cancel()
	live, err := pipelineKind.get(ctx, r.client, &m.identity, false)
	if err != nil {
		report(d, err)
		return
	}
	if prior == nil && live.ActiveVersion != nil {
		d.AddError("Pipeline already has an active version", "Import the current active version before approving a change.")
		return
	}
	if prior != nil && !prior.selected(live) {
		d.AddError("The active version changed", "Refresh and import the current active version before approving a change.")
		return
	}
	// Re-plan only in response to an explicit approval. The service also
	// fences the POST against concurrent edits and rechecks all grants.
	plan, err := getPlan(ctx, r.client, m.identity)
	if err != nil {
		report(d, err)
		return
	}
	if !*plan.Ready {
		d.AddError("Pipeline is not ready for activation", "Resolve the plan issues and review a new digest.")
		return
	}
	if plan.PlanDigest != m.PlanDigest.ValueString() || plan.DefinitionDigest != live.DraftDigest {
		d.AddError("The reviewed plan changed", "Review the current draft, bot, limits, transfers and permissions before activating.")
		return
	}
	out, err := mutate(ctx, r.client, "POST", m.item(r.client, pipelineKind, "activate"), map[string]string{"planDigest": plan.PlanDigest}, "")
	if err != nil {
		report(d, err)
		return
	}
	m.Version = types.Int64Null()
	m.Active = types.BoolNull()
	m.DefinitionDigest = types.StringValue(plan.DefinitionDigest)
	m.Bot = types.StringValue(plan.RunAsBotID)
	waiter := catalogResource{kind: pipelineKind, client: r.client}
	if err = waiter.await(ctx, out, "ActivatePipeline", m, state, d); err != nil {
		// A timeout retains the operation ID for refresh. After a terminal
		// failure preserve the prior receipt unless Lake has already selected
		// this exact plan and fenced the previous grants. Still fail the apply.
		var failed *client.OperationError
		if errors.As(err, &failed) {
			if prior != nil {
				d.Append(state.Set(ctx, prior)...)
			} else {
				state.RemoveResource(ctx)
			}
			r.refresh(ctx, m, state, d, false)
		}
		report(d, err)
		return
	}
	r.refresh(ctx, m, state, d, false)
	if !d.HasError() && !*plan.Compatible {
		d.AddWarning("Progress requires separate review", "Lake may block starts until you explicitly approve a new baseline. No progress was reset.")
	}
}

func (m *activationModel) selected(live *record) bool {
	return live.ActiveVersion != nil && *live.ActiveVersion == m.Version.ValueInt64() &&
		live.ActiveDigest != nil && *live.ActiveDigest == m.DefinitionDigest.ValueString() &&
		live.RunAsBotID != nil && *live.RunAsBotID == m.Bot.ValueString()
}

func (r *activationResource) refresh(ctx context.Context, m *activationModel, state *tfsdk.State, d *diag.Diagnostics, allowMissing bool) {
	live, err := pipelineKind.get(ctx, r.client, &m.identity, allowMissing)
	if err != nil {
		report(d, err)
		return
	}
	if live == nil {
		state.RemoveResource(ctx)
		return
	}
	pending := !known(m.Version)
	n := m.Version.ValueInt64()
	if pending {
		if live.ActiveVersion == nil {
			d.AddError("Cannot confirm activation", "No active version was returned. Check the operation before retrying.")
			return
		}
		n = *live.ActiveVersion
	}
	v, err := getVersion(ctx, r.client, m.identity, n)
	if err != nil {
		report(d, err)
		return
	}
	if known(m.PlanDigest) && m.PlanDigest.ValueString() != v.PlanDigest ||
		known(m.DefinitionDigest) && m.DefinitionDigest.ValueString() != v.DefinitionDigest ||
		known(m.Bot) && m.Bot.ValueString() != v.RunAsBotID {
		d.AddError("Version differs from the reviewed plan", "Check the selected version and import its metadata before continuing.")
		return
	}
	m.Name, m.Region = types.StringValue(live.Name), types.StringValue(live.Region)
	m.ResourceName, m.Status = types.StringValue(live.ResourceName), types.StringValue(live.Status)
	m.Version = types.Int64Value(n)
	m.PlanDigest, m.DefinitionDigest = types.StringValue(v.PlanDigest), types.StringValue(v.DefinitionDigest)
	m.Bot, m.Trigger = types.StringValue(v.RunAsBotID), types.StringValue(v.Trigger)
	m.CreatedAt = types.StringValue(v.CreatedAt)
	m.Active = types.BoolValue(live.ActiveVersion != nil && *live.ActiveVersion == n)
	if m.Active.ValueBool() && !m.selected(live) {
		d.AddError("Inconsistent active version", "The active bot or definition differs from the version metadata. Refresh before continuing.")
		return
	}
	d.Append(state.Set(ctx, m)...)
}

func (r *activationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m activationModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if !pipelineKind.check(r.client, &m, false, d) {
		return
	}
	if !m.ID.Equal(m.PipelineID) {
		d.AddError("Invalid activation state", "Import the selected pipeline version again.")
		return
	}
	ctx, cancel := bounded(ctx, &m, d)
	defer cancel()
	if d.HasError() {
		return
	}
	if !known(m.Version) {
		if !known(m.OperationID) || !known(m.PlanDigest) || !known(m.DefinitionDigest) || !known(m.Bot) {
			d.AddError("Incomplete activation receipt", "Check the selected pipeline version and import its metadata before continuing.")
			return
		}
		loc := client.OrgPath(r.client.OrganizationID, "operations", m.OperationID.ValueString())
		if err := r.client.Wait(ctx, service, loc); err != nil {
			// A failed installation can still select the reviewed version and
			// fence the previous grants. Operations can also expire. In either
			// case refresh verifies the exact plan, definition and bot.
			var terminal *client.OperationError
			var api *client.Error
			if !errors.As(err, &terminal) && !(errors.As(err, &api) && api.StatusCode == 404 && api.Code == "not_found") {
				report(d, err)
				return
			}
			d.AddWarning("Activation operation could not be confirmed", err.Error()+". Checking the selected version against the reviewed plan. No activation was retried.")
		}
	}
	r.refresh(ctx, &m, &resp.State, d, true)
}

func (r *activationResource) Delete(ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Removing an approval must never pause, delete, rewind or change
	// the active version. The pipeline has a separate lifecycle.
	resp.State.RemoveResource(ctx)
}

func (r *activationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) == 4 && validOrg(parts[0]) && validID(parts[1], "prj") && validID(parts[2], "lpl") {
		n, err := strconv.ParseInt(parts[3], 10, 64)
		if err == nil && n > 0 && strconv.FormatInt(n, 10) == parts[3] {
			var m activationModel
			m.Org, m.Project, m.ID = types.StringValue(parts[0]), types.StringValue(parts[1]), types.StringValue(parts[2])
			m.PipelineID, m.Version = m.ID, types.Int64Value(n)
			m.Timeout = types.StringValue(defaultTimeout)
			resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			return
		}
	}
	resp.Diagnostics.AddError("Invalid Lake activation import", "Use organization_id/project_id/pipeline_id/version with a positive version number.")
}
