package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type autoModeModel struct {
	NodeBot            types.String `tfsdk:"node_bot"`
	WorkerLimit        types.Int64  `tfsdk:"worker_limit"`
	AppliedDeferral    types.String `tfsdk:"applied_defer_minor_until"`
	DeferMinorUntil    types.String `tfsdk:"defer_minor_until"`
	CurrentVersion     types.String `tfsdk:"current_version"`
	Status             types.String `tfsdk:"status"`
	Generation         types.Int64  `tfsdk:"generation"`
	ObservedGeneration types.Int64  `tfsdk:"observed_generation"`
	ETag               types.String `tfsdk:"etag"`
	Pools              types.Map    `tfsdk:"pools"`
}

var poolType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"node_group_id": types.StringType, "auto_scaling_group_id": types.StringType,
	"instance_type": types.StringType, "min_size": types.Int64Type, "max_size": types.Int64Type,
}}

func autoModeBlock() schema.SingleNestedBlock {
	return schema.SingleNestedBlock{
		Description: "Opt in to managed worker pools, repairs and upgrades when creating the cluster. Two general workers start immediately. Release Auto Mode explicitly before removing the block or destroying the cluster. The cluster and workers can still incur charges after release.",
		Attributes: map[string]schema.Attribute{
			"node_bot":                  schema.StringAttribute{Optional: true, Description: "Required when this block is present. Worker Bot (bot_). The caller and cluster Bot need bots.pass on it. Fixed at creation."},
			"worker_limit":              schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(5), Description: "Total worker ceiling, including one replacement slot, from 5 to 201. Defaults to 5. Changes in place."},
			"applied_defer_minor_until": schema.StringAttribute{Computed: true, Description: "Last deferral read from Auto Mode, in UTC. Check this value and the policy ETag if applying a deferral during creation reports a warning."},
			"defer_minor_until":         schema.StringAttribute{Optional: true, Description: "Defer an automatic minor upgrade until an RFC 3339 instant within this version's support period. Use a future instant when creating the cluster. An elapsed deferral remains in configuration but no longer delays upgrades. Omit to clear. Changes in place."},
			"status":                    schema.StringAttribute{Computed: true, Description: "Current Auto Mode readiness."},
			"current_version":           schema.StringAttribute{Computed: true, Description: "Running Kubernetes minor version, including automatic upgrades."},
			"generation":                schema.Int64Attribute{Computed: true, Description: "Requested policy generation."},
			"observed_generation":       schema.Int64Attribute{Computed: true, Description: "Policy generation observed by Kubernetes."},
			"etag":                      schema.StringAttribute{Computed: true, Description: "Policy ETag used for conditional updates. Replan after a concurrent policy change."},
			"pools":                     schema.MapAttribute{Computed: true, ElementType: poolType, Description: "Managed worker pools keyed by general and large. Each includes node_group_id, auto_scaling_group_id, instance_type, min_size and max_size. Auto Mode owns worker counts."},
		},
	}
}

func validatePolicy(m *autoModeModel, d *diag.Diagnostics) {
	if m == nil {
		return
	}
	root := path.Root("auto_mode")
	if !m.NodeBot.IsUnknown() && !autoID(m.NodeBot.ValueString(), "bot_") {
		d.AddAttributeError(root.AtName("node_bot"), "Invalid node Bot", "Set node_bot to a prefixed bot_ ID.")
	}
	if known(m.WorkerLimit) && (m.WorkerLimit.ValueInt64() < 5 || m.WorkerLimit.ValueInt64() > 201) {
		d.AddAttributeError(root.AtName("worker_limit"), "Invalid worker limit", "Choose a worker_limit between 5 and 201 including one replacement slot.")
	}
	if known(m.DeferMinorUntil) {
		if _, err := deferral(m.DeferMinorUntil.ValueString()); err != nil {
			d.AddAttributeError(root.AtName("defer_minor_until"), "Invalid minor deferral", err.Error())
		}
	}
}

// Check a new cluster before POST and again before the follow-up PUT. A
// historical setting on an existing cluster must not prevent refresh.
func checkNewDeferral(m *autoModeModel, d *diag.Diagnostics) {
	if m != nil && expiredDeferral(m.DeferMinorUntil) {
		d.AddAttributeError(path.Root("auto_mode").AtName("defer_minor_until"), "Deferral must be in the future", "Set a future time within the version's support period or omit defer_minor_until.")
	}
}

func expiredDeferral(v types.String) bool {
	if !known(v) {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, v.ValueString())
	return err == nil && !at.After(time.Now())
}

func deferral(raw string) (string, error) {
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.Nanosecond()%int(time.Millisecond) != 0 {
		return "", errors.New("use an RFC 3339 time with at most millisecond precision")
	}
	return at.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

func (*clusterResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg clusterModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if !resp.Diagnostics.HasError() {
		validatePolicy(cfg.AutoMode, &resp.Diagnostics)
	}
}

func checkAutoChange(old, plan *autoModeModel, d *diag.Diagnostics) {
	switch {
	case old != nil && plan == nil:
		d.AddAttributeError(path.Root("auto_mode"), "Release Auto Mode first", "Unlink delivery bindings, review retained workers and charges, and run ezgh kubernetes auto-mode release --cluster <cluster> --wait. Refresh before removing auto_mode. Remove retained node groups before destroying the cluster.")
	case old == nil && plan != nil:
		d.AddAttributeError(path.Root("auto_mode"), "Auto Mode requires a new cluster", "An existing Standard cluster cannot be enrolled. Remove the auto_mode block or create a separate cluster.")
	case old != nil && !old.NodeBot.Equal(plan.NodeBot):
		d.AddAttributeError(path.Root("auto_mode").AtName("node_bot"), "node_bot can't change", "The worker Bot is fixed at creation. Create a separate cluster to change it.")
	}
}

type autoModeView struct {
	Status, NodeBot                             string
	Generation, ObservedGeneration, WorkerLimit int64
	DeferMinorUntil                             *string
	Pools                                       []struct {
		Name, NodeGroup, InstanceType string
		ASG                           *string
		MinSize, MaxSize              *int64
	}
	Conditions []struct{ Message, Remedy string }
}

func autoID(s, prefix string) bool { return strings.HasPrefix(s, prefix) && prefixedID.MatchString(s) }

func (v *autoModeView) model(tag, version string, prior *autoModeModel, d *diag.Diagnostics) *autoModeModel {
	switch v.Status {
	case "ready", "degraded", "settingUp", "releasing":
	default:
		d.AddError("Invalid Auto Mode response", "The response did not identify a managed policy. Refresh before making a change.")
		return nil
	}
	if !autoID(v.NodeBot, "bot_") || v.Generation < 1 || v.ObservedGeneration < 0 || v.ObservedGeneration > v.Generation || v.WorkerLimit < 5 || v.WorkerLimit > 201 || len(v.Pools) != 2 {
		d.AddError("Incomplete Auto Mode policy", "Check the policy generation, worker Bot, limit and both managed pools before retrying.")
		return nil
	}
	m := &autoModeModel{
		ETag: types.StringValue(tag), Status: types.StringValue(v.Status), CurrentVersion: types.StringValue(version),
		NodeBot: types.StringValue(v.NodeBot), WorkerLimit: types.Int64Value(v.WorkerLimit),
		Generation: types.Int64Value(v.Generation), ObservedGeneration: types.Int64Value(v.ObservedGeneration),
		DeferMinorUntil: types.StringPointerValue(v.DeferMinorUntil), AppliedDeferral: types.StringPointerValue(v.DeferMinorUntil),
	}
	if v.DeferMinorUntil == nil && prior != nil && expiredDeferral(prior.DeferMinorUntil) {
		// Upgrades clear elapsed deadlines. Keep the configured spelling so
		// Terraform won't try to reinstate it. AppliedDeferral stays null.
		m.DeferMinorUntil = prior.DeferMinorUntil
	}
	if v.DeferMinorUntil != nil {
		next, err := deferral(*v.DeferMinorUntil)
		if err != nil {
			d.AddError("Invalid Auto Mode deferral", err.Error())
			return nil
		}
		if prior != nil && known(prior.DeferMinorUntil) {
			// Keep equivalent RFC 3339 spellings stable across UTC normalization.
			old, err := deferral(prior.DeferMinorUntil.ValueString())
			if err == nil && old == next {
				m.DeferMinorUntil = prior.DeferMinorUntil
			}
		}
	}
	pools := make(map[string]attr.Value, 2)
	for _, pool := range v.Pools {
		if (pool.Name != "general" && pool.Name != "large") || pools[pool.Name] != nil || !autoID(pool.NodeGroup, "kng_") || pool.InstanceType == "" || pool.ASG != nil && !autoID(*pool.ASG, "asg_") || pool.MinSize == nil || pool.MaxSize == nil || *pool.MinSize < 0 || *pool.MaxSize < *pool.MinSize {
			d.AddError("Invalid managed worker pool", "Expected both the general and large node groups with valid bounds.")
			return nil
		}
		value, diags := types.ObjectValue(poolType.AttrTypes, map[string]attr.Value{
			"node_group_id": types.StringValue(pool.NodeGroup), "auto_scaling_group_id": types.StringPointerValue(pool.ASG),
			"instance_type": types.StringValue(pool.InstanceType), "min_size": types.Int64PointerValue(pool.MinSize), "max_size": types.Int64PointerValue(pool.MaxSize),
		})
		d.Append(diags...)
		pools[pool.Name] = value
	}
	var diags diag.Diagnostics
	m.Pools, diags = types.MapValue(poolType, pools)
	d.Append(diags...)
	return m
}

// Read status only while actively waiting for a requested operation. Normal
// refresh reads once. Never infer a handoff from missing fields or a 404.
func (r *clusterResource) readAuto(ctx context.Context, m *clusterModel, v clusterView, wait bool, d *diag.Diagnostics) {
	requested := m.AutoMode
	if requested == nil && (v.AutoMode == nil || !*v.AutoMode) {
		return
	}
	p := clusterPath(r.client, m.ProjectID.ValueString(), m.ID.ValueString(), "auto-mode")
	for {
		var view autoModeView
		tag, err := readDocument(ctx, r.client, p, &view)
		if err != nil {
			if wait && ctx.Err() != nil && m.AutoMode != nil && known(m.AutoMode.ETag) {
				autoWaitWarning(m, "", d)
				return
			}
			apiError(d, err)
			return
		}
		if view.Status == "standard" && v.AutoMode != nil && !*v.AutoMode && !wait {
			m.AutoMode = nil
			return
		}
		if v.AutoMode == nil || !*v.AutoMode || view.Status == "standard" {
			d.AddError("Inconsistent Auto Mode state", "The cluster and policy do not confirm the same management mode. Refresh before retrying.")
			return
		}
		policy := view.model(tag, v.Version, requested, d)
		if d.HasError() {
			return
		}
		m.AutoMode = policy
		if !wait || view.Status == "ready" && view.ObservedGeneration == view.Generation {
			return
		}
		remedy := ""
		if len(view.Conditions) > 0 {
			remedy = view.Conditions[0].Message + " " + view.Conditions[0].Remedy
		}
		if view.Status == "releasing" {
			autoWaitWarning(m, remedy, d)
			return
		}
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			autoWaitWarning(m, remedy, d)
			return
		}
	}
}

func autoWaitWarning(m *clusterModel, remedy string, d *diag.Diagnostics) {
	d.AddWarning("Auto Mode is not ready", fmt.Sprintf("Cluster %s exists and workers can incur charges. %s Check ezgh kubernetes auto-mode get --cluster %s before placing workloads.", m.ID.ValueString(), remedy, m.ID.ValueString()))
}

func (r *clusterResource) changePolicy(ctx context.Context, m *clusterModel, prior *autoModeModel, state *tfsdk.State, d *diag.Diagnostics) {
	desired := m.AutoMode
	if desired == nil || prior == nil {
		return
	}
	var until any
	if known(desired.DeferMinorUntil) && !expiredDeferral(desired.DeferMinorUntil) {
		canonical, err := deferral(desired.DeferMinorUntil.ValueString())
		if err != nil {
			apiError(d, err)
			return
		}
		until = canonical
	}
	body := map[string]any{"workerLimit": desired.WorkerLimit.ValueInt64(), "deferMinorUntil": until}
	p := clusterPath(r.client, m.ProjectID.ValueString(), m.ID.ValueString(), "auto-mode")
	out, err := changeDocument(ctx, r.client, http.MethodPut, p, body, prior.ETag.ValueString())
	if err != nil {
		apiError(d, err)
		return
	}
	m.OperationID = operationID(out)
	d.Append(setKnown(ctx, state, m)...)
	if !d.HasError() && finish(ctx, r.client, out, m.ID.ValueString(), m.OperationID.ValueString(), "Auto Mode", d) {
		r.refresh(ctx, m, state, d, true)
	}
}

// finishAutoCreate runs only after the control-plane operation succeeded and
// its ID was saved. Failing a later policy read or write must not taint that
// cluster. Keep the last observed policy and recover in place on the next plan.
func (r *clusterResource) finishAutoCreate(ctx context.Context, m *clusterModel, resp *resource.CreateResponse) {
	wanted := m.AutoMode
	var follow diag.Diagnostics
	// Keep intermediate writes separate from the saved cluster identity.
	scratch := tfsdk.State{Schema: resp.State.Schema}
	readCtx, cancel := timeoutContext(ctx, m.OperationTimeout, clusterTimeout, &follow)
	r.refresh(readCtx, m, &scratch, &follow, true)
	cancel()
	if !follow.HasError() {
		observed := m.AutoMode
		switch {
		case observed == nil || !observed.WorkerLimit.Equal(wanted.WorkerLimit) || !observed.NodeBot.Equal(wanted.NodeBot) || observed.Generation.ValueInt64() != 1:
			follow.AddWarning("Auto Mode changed during creation", "Review the current worker limit and any deferral before applying another change.")
		case !known(wanted.DeferMinorUntil):
			// No further policy change requested.
		case ctx.Err() != nil:
			follow.AddWarning("Deferral pending", "The create request ended before the deferral was applied.")
		case observed.Status.ValueString() != "ready" || !observed.ObservedGeneration.Equal(observed.Generation) || follow.WarningsCount() != 0:
			follow.AddWarning("Deferral pending", "The initial policy is not ready. Refresh and apply the deferral after the workers become ready.")
		default:
			checkNewDeferral(wanted, &follow)
			if !follow.HasError() {
				// The policy operation has its own timeout, starting now.
				changeCtx, stop := timeoutContext(ctx, m.OperationTimeout, clusterTimeout, &follow)
				desired := *observed
				desired.DeferMinorUntil = wanted.DeferMinorUntil
				m.AutoMode = &desired
				r.changePolicy(changeCtx, m, observed, &scratch, &follow)
				stop()
			}
		}
	}
	for _, message := range follow {
		resp.Diagnostics.AddWarning(message.Summary(), fmt.Sprintf("Cluster %s was created. %s Check the observed policy and refresh the plan before retrying.", m.ID.ValueString(), message.Detail()))
	}
	if len(follow) > 0 && m.AutoMode != nil {
		// Terraform requires configured arguments to agree with the plan
		// on a successful create. Keep observed fields and the actual applied
		// deferral separate. Read reconciles arguments on the next refresh.
		m.AutoMode.NodeBot = wanted.NodeBot
		m.AutoMode.WorkerLimit = wanted.WorkerLimit
		m.AutoMode.DeferMinorUntil = wanted.DeferMinorUntil
	}
	resp.Diagnostics.Append(setKnown(ctx, &resp.State, m)...)
}
