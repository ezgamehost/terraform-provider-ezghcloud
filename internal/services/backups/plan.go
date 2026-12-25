package backups

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type planModel struct {
	ID                   types.String    `tfsdk:"id"`
	OrganizationID       types.String    `tfsdk:"organization_id"`
	ProjectID            types.String    `tfsdk:"project_id"`
	ResourceName         types.String    `tfsdk:"resource_name"`
	Name                 types.String    `tfsdk:"name"`
	Tags                 types.Map       `tfsdk:"tags"`
	VaultID              types.String    `tfsdk:"vault_id"`
	ResourceIDs          types.Set       `tfsdk:"resource_ids"`
	ResourceTypes        types.Set       `tfsdk:"resource_types"`
	ResourceTags         types.Map       `tfsdk:"resource_tags"`
	Schedule             *scheduleModel  `tfsdk:"schedule"`
	Retention            *retentionModel `tfsdk:"retention"`
	ContinuousWindowDays types.Int64     `tfsdk:"continuous_window_days"`
	RestoreTest          *scheduleModel  `tfsdk:"restore_test"`
	ExpireRecoveryPoints types.Bool      `tfsdk:"expire_recovery_points"`
	Status               types.String    `tfsdk:"status"`
}
type scheduleModel struct {
	Cron     types.String `tfsdk:"cron"`
	TimeZone types.String `tfsdk:"time_zone"`
}
type retentionModel struct {
	Days   types.Int64 `tfsdk:"days"`
	Weeks  types.Int64 `tfsdk:"weeks"`
	Months types.Int64 `tfsdk:"months"`
	Years  types.Int64 `tfsdk:"years"`
}

type scheduleView struct {
	Cron     string `json:"cron"`
	TimeZone string `json:"timeZone"`
}
type retentionView struct {
	Days   int64 `json:"days"`
	Weeks  int64 `json:"weeks"`
	Months int64 `json:"months"`
	Years  int64 `json:"years"`
}
type planView struct {
	Slug, ResourceName, Name, Status, VaultID string
	Tags                                      map[string]string
	Selection                                 struct {
		Resources []string
		All       *struct {
			Types []string
			Tags  map[string]string
		}
	}
	Schedule    scheduleView
	Retention   retentionView
	Continuous  *struct{ WindowDays int64 }
	RestoreTest *scheduleView
	// RefusedChildren are what the plan's resources depend on and it may not back up.
	RefusedChildren []struct{ ID, Type, ParentID, Code, Message string }
}

type planResource struct{ client *client.Client }

func (*planResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_backups_plan"
}

func (*planResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	schedule := map[string]schema.Attribute{
		"cron":      schema.StringAttribute{Required: true, Description: "Five cron fields, at most once an hour, such as 0 3 * * *."},
		"time_zone": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("UTC"), Description: "IANA time zone, such as America/Los_Angeles. UTC when left out."},
	}
	kept := func(d string) schema.Int64Attribute {
		return schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(0), Description: d}
	}
	resp.Schema = schema.Schema{Description: "Backs up resources on a schedule into a vault. Give resource_ids, or resource_types to take every resource of those types in the project, now and later. What those resources depend on, such as the volumes of a cluster, is backed up with them. Destroying it cancels its running backups; its recovery points stay until they expire, and expire_recovery_points lets go of those it kept beyond that.", Attributes: map[string]schema.Attribute{
		"id":              computed("Plan ID (bkp_)."),
		"organization_id": computed("Organization managed by the configured provider."),
		"project_id":      schema.StringAttribute{Required: true, Description: "Project identifier. Changing it replaces the plan.", PlanModifiers: replace},
		"resource_name":   computed("IAM resource name."),
		"name":            schema.StringAttribute{Required: true, Description: "Plan name. Changes in place."},
		"tags":            tagsAttribute(),
		"vault_id":        schema.StringAttribute{Required: true, Description: "Vault (bkv_) that stores the backups. Changing it replaces the plan; recovery points stay in the old vault until they expire.", PlanModifiers: replace},
		"resource_ids":    schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Resources to back up, by prefixed ID (vol_…), at most 100."},
		"resource_types":  schema.SetAttribute{Optional: true, ElementType: types.StringType, Description: "Back up every resource of these types, such as blockstore.volume. `ezgh backups types` lists them."},
		"resource_tags":   schema.MapAttribute{Optional: true, ElementType: types.StringType, Description: "With resource_types: only resources with all of these tags."},
		"schedule":        schema.SingleNestedAttribute{Required: true, Description: "When to back up.", Attributes: schedule},
		"retention": schema.SingleNestedAttribute{Required: true, Description: "How long backups are kept. A change applies to the plan's existing recovery points too, except those whose retention was changed one by one.", Attributes: map[string]schema.Attribute{
			"days":   schema.Int64Attribute{Required: true, Description: "Keep every backup this many days, 1 to 3650."},
			"weeks":  kept("Keep the first backup of each week this many weeks, up to 520."),
			"months": kept("Keep the first backup of each month this many months, up to 120."),
			"years":  kept("Keep the first backup of each year this many years, up to 10."),
		}},
		"continuous_window_days": schema.Int64Attribute{Optional: true, Description: "Back up continuously too, to restore any time in the last 1 to 35 days, for resources whose type supports it."},
		"restore_test":           schema.SingleNestedAttribute{Optional: true, Description: "When to test a restore: the newest backup is restored into a temporary resource, which is then deleted.", Attributes: schedule},
		"expire_recovery_points": schema.BoolAttribute{Optional: true, Description: "Allows a change, or destroying the plan, to make recovery points expire sooner. They stay for at least 7 days. Without it, a shorter retention or window, a resource taken out, and destroying a plan that has a good recovery point are refused, with how many it's about. Apply it before destroying."},
		"status":                 schema.StringAttribute{Computed: true, Description: "active or paused. Terraform never pauses or resumes a plan."},
	}}
}
func (r *planResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}

func (*planResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var ids, kinds types.Set
	var tags types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("resource_ids"), &ids)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("resource_types"), &kinds)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("resource_tags"), &tags)...)
	switch {
	case ids.IsNull() && kinds.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("resource_ids"), "Nothing to back up", "Set resource_ids or resource_types.")
	case known(ids) && known(kinds):
		resp.Diagnostics.AddAttributeError(path.Root("resource_types"), "Two selections", "Set resource_ids or resource_types, not both.")
	case !tags.IsNull() && kinds.IsNull():
		resp.Diagnostics.AddAttributeError(path.Root("resource_tags"), "resource_tags needs resource_types", "Tags choose among the resources of resource_types.")
	}
}

// ModifyPlan warns when a change keeps backups for less time, for existing ones expire sooner too.
func (*planResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	for _, unit := range []string{"days", "weeks", "months", "years"} {
		var to, from types.Int64
		at := path.Root("retention").AtName(unit)
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, at, &to)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, at, &from)...)
		if known(to) && to.ValueInt64() < from.ValueInt64() {
			resp.Diagnostics.AddAttributeWarning(at, "Backups kept for less time", "The new retention applies to the plan's existing recovery points too: those past it stay for 7 more days. Needs expire_recovery_points = true when there are any.")
			return
		}
	}
}

func (r *planResource) path(m planModel) string {
	return client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "plans", m.ID.ValueString())
}

func scheduleBody(s *scheduleModel) any {
	if s == nil {
		return nil
	}
	return scheduleView{s.Cron.ValueString(), s.TimeZone.ValueString()}
}

// body is the plan as POST /plans takes it, vaultId aside; PATCH takes the fields that changed.
func (m planModel) body(ctx context.Context) (map[string]any, diag.Diagnostics) {
	tags, d := stringMap(ctx, m.Tags)
	var selection map[string]any
	if m.ResourceTypes.IsNull() {
		var ids []string
		d.Append(m.ResourceIDs.ElementsAs(ctx, &ids, false)...)
		slices.Sort(ids) // a set has no order, so its change is only in what it holds
		selection = map[string]any{"resources": ids}
	} else {
		var kinds []string
		d.Append(m.ResourceTypes.ElementsAs(ctx, &kinds, false)...)
		slices.Sort(kinds)
		match, md := stringMap(ctx, m.ResourceTags)
		d.Append(md...)
		selection = map[string]any{"all": map[string]any{"types": kinds, "tags": match}}
	}
	var continuous any
	if !m.ContinuousWindowDays.IsNull() {
		continuous = map[string]any{"windowDays": m.ContinuousWindowDays.ValueInt64()}
	}
	r := m.Retention
	return map[string]any{"name": m.Name.ValueString(), "tags": tags, "selection": selection, "schedule": scheduleBody(m.Schedule),
		"retention":  retentionView{r.Days.ValueInt64(), r.Weeks.ValueInt64(), r.Months.ValueInt64(), r.Years.ValueInt64()},
		"continuous": continuous, "restoreTest": scheduleBody(m.RestoreTest)}, d
}

func (r *planResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m planModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	body, d := m.body(ctx)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	body["vaultId"] = m.VaultID.ValueString()
	out, err := write(ctx, r.client.WithTimeout(slowTimeout), "POST", client.ProjectPath(r.client.OrganizationID, m.ProjectID.ValueString(), "plans"), body)
	if err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	if err = m.decode(ctx, out, r.client.OrganizationID); err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	warnRefused(&resp.Diagnostics, out)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// warnRefused says what a saved plan's recovery points will be missing.
func warnRefused(d *diag.Diagnostics, out *client.Response) {
	var v planView
	if out.Decode(&v) != nil || len(v.RefusedChildren) == 0 {
		return
	}
	detail := "The recovery points that need them are incomplete until you may back them up and save the plan's selection again."
	for _, c := range v.RefusedChildren {
		detail += fmt.Sprintf("\n%s (%s), which %s depends on: %s (%s)", c.ID, c.Type, c.ParentID, c.Message, c.Code)
	}
	d.AddWarning("Plan "+v.Slug+" doesn't back up everything its resources depend on", detail)
}

func (m *planModel) decode(ctx context.Context, out *client.Response, org string) error {
	var v planView
	if err := out.Decode(&v); err != nil {
		return err
	}
	m.ID, m.OrganizationID, m.ResourceName = types.StringValue(v.Slug), types.StringValue(org), types.StringValue(v.ResourceName)
	m.Name, m.Tags, m.Status, m.VaultID = types.StringValue(v.Name), mapValue(ctx, v.Tags), types.StringValue(v.Status), types.StringValue(v.VaultID)
	noTags := !m.ResourceTags.IsNull() && len(m.ResourceTags.Elements()) == 0
	m.ResourceIDs, m.ResourceTypes, m.ResourceTags = types.SetNull(types.StringType), types.SetNull(types.StringType), types.MapNull(types.StringType)
	if all := v.Selection.All; all != nil {
		m.ResourceTypes, _ = types.SetValueFrom(ctx, types.StringType, all.Types)
		if len(all.Tags) > 0 || noTags { // {} and no tags are the same to the API
			m.ResourceTags = mapValue(ctx, all.Tags)
		}
	} else {
		m.ResourceIDs, _ = types.SetValueFrom(ctx, types.StringType, v.Selection.Resources)
	}
	schedule := func(s scheduleView) *scheduleModel {
		return &scheduleModel{types.StringValue(s.Cron), types.StringValue(s.TimeZone)}
	}
	m.Schedule, m.RestoreTest = schedule(v.Schedule), nil
	if v.RestoreTest != nil {
		m.RestoreTest = schedule(*v.RestoreTest)
	}
	k := v.Retention
	m.Retention = &retentionModel{types.Int64Value(k.Days), types.Int64Value(k.Weeks), types.Int64Value(k.Months), types.Int64Value(k.Years)}
	m.ContinuousWindowDays = types.Int64Null()
	if v.Continuous != nil {
		m.ContinuousWindowDays = types.Int64Value(v.Continuous.WindowDays)
	}
	return nil
}

func (r *planResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m planModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	out, err := r.client.Do(ctx, service, "GET", r.path(m), nil)
	if err != nil {
		missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err)
		if missing {
			resp.State.RemoveResource(ctx)
			return
		}
		apiError(&resp.Diagnostics, requestFailed, e)
		return
	}
	if err = m.decode(ctx, out, r.client.OrganizationID); err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *planResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old planModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	body, d := m.body(ctx)
	resp.Diagnostics.Append(d...)
	before, d := old.body(ctx)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	for k, v := range before {
		if reflect.DeepEqual(body[k], v) {
			delete(body, k)
		}
	}
	if len(body) == 0 { // resource_tags = {} and none are the same to the API
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	sent := maps.Clone(body)
	if m.ExpireRecoveryPoints.ValueBool() {
		sent["expireRecoveryPoints"] = true
	}
	out, err := write(ctx, r.client.WithTimeout(slowTimeout), "PATCH", r.path(m), sent)
	if unanswered(err) {
		if now, readErr := r.client.Do(ctx, service, "GET", r.path(m), nil); readErr == nil && m.applied(ctx, now, r.client.OrganizationID, body) {
			out, err = now, nil
		}
	}
	if err != nil {
		planError(&resp.Diagnostics, err)
		return
	}
	if err = m.decode(ctx, out, r.client.OrganizationID); err != nil {
		apiError(&resp.Diagnostics, requestFailed, err)
		return
	}
	warnRefused(&resp.Diagnostics, out)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// planError says which attribute allows a change that the API refuses for the recovery points it lets go.
func planError(d *diag.Diagnostics, err error) {
	var e *client.Error
	if errors.As(err, &e) && e.Code == "recovery_points_expire" {
		d.AddAttributeError(path.Root("expire_recovery_points"), "Recovery points would expire sooner",
			fmt.Sprintf("%s of the plan's recovery points would expire sooner, the first at %s. Nothing was changed. To go on, set expire_recovery_points = true, and apply it before destroying the plan.", e.Details["recoveryPoints"], e.Details["firstExpiresAt"]))
		return
	}
	apiError(d, requestFailed, err)
}

// applied is whether the plan read back after a change whose answer was lost has all of body's fields.
func (m planModel) applied(ctx context.Context, out *client.Response, org string, body map[string]any) bool {
	if m.decode(ctx, out, org) != nil {
		return false
	}
	now, d := m.body(ctx)
	for k, v := range body {
		if !reflect.DeepEqual(now[k], v) {
			return false
		}
	}
	return !d.HasError()
}

func (r *planResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m planModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || !validateOrg(m.OrganizationID, r.client, &resp.Diagnostics) {
		return
	}
	target := r.path(m)
	if m.ExpireRecoveryPoints.ValueBool() {
		target += "?expireRecoveryPoints=true"
	}
	if _, err := write(ctx, r.client, "DELETE", target, nil); err != nil {
		if missing, e := confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err); !missing {
			planError(&resp.Diagnostics, e)
		}
	}
}
func (r *planResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importState(ctx, r.client, "bkp_", req, resp)
}
