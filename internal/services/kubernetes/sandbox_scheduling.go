package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Scheduling belongs to the cluster. Taking it under management and
// releasing it never creates or deletes a cluster or a profile.
type sandboxSchedulingResource struct{ client *client.Client }

type sandboxSchedulingModel struct {
	ID                    types.String `tfsdk:"id"`
	OrganizationID        types.String `tfsdk:"organization_id"`
	ProjectID             types.String `tfsdk:"project_id"`
	ClusterID             types.String `tfsdk:"cluster_id"`
	Mode                  types.String `tfsdk:"mode"`
	Status                types.String `tfsdk:"status"`
	Reason                types.String `tfsdk:"reason"`
	Generation            types.Int64  `tfsdk:"generation"`
	ETag                  types.String `tfsdk:"etag"`
	Eligible              types.Bool   `tfsdk:"eligible"`
	EligibilityReason     types.String `tfsdk:"eligibility_reason"`
	DefaultEligible       types.Bool   `tfsdk:"default_eligible"`
	DefaultReason         types.String `tfsdk:"default_reason"`
	ImpactAvailable       types.Bool   `tfsdk:"impact_available"`
	AffectedWorkloads     types.List   `tfsdk:"affected_workloads"`
	PreservedStatefulSets types.List   `tfsdk:"preserved_stateful_sets"`
	OperationID           types.String `tfsdk:"operation_id"`
	OperationTimeout      types.String `tfsdk:"operation_timeout"`
}

type schedulingView struct {
	Mode, Status                               string
	Reason, EligibilityReason, DefaultReason   *string
	Generation                                 int64
	Eligible, DefaultEligible, ImpactAvailable bool
	AffectedWorkloads, PreservedStatefulSets   []string
}

func (s schedulingView) impact() string {
	if !s.ImpactAvailable {
		return "Cluster workload impact is unavailable. Review your workload templates before proceeding."
	}
	names := func(values []string) string {
		if len(values) == 0 {
			return "none"
		}
		return strings.Join(values, ", ")
	}
	return fmt.Sprintf("Affected workloads in the cluster include %s. StatefulSets keeping their placement include %s.", names(s.AffectedWorkloads), names(s.PreservedStatefulSets))
}

func (*sandboxSchedulingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_kubernetes_sandbox_scheduling"
}

func (*sandboxSchedulingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := sandboxAttributes()
	attrs["id"] = schema.StringAttribute{Computed: true, Description: "Cluster ID (kcl_). Manage scheduling once per cluster.", PlanModifiers: keepString}
	attrs["mode"] = schema.StringAttribute{Required: true, Description: "OptIn selects Pods naming the ezgh-sandbox scheduler. Default also selects new application Pods using the default scheduler, including replacements from existing templates. Existing Pods stay in place."}
	attrs["eligible"] = schema.BoolAttribute{Computed: true, Description: "Whether the cluster supports Sandbox profiles. IAM, quotas and spend are checked separately."}
	attrs["eligibility_reason"] = schema.StringAttribute{Computed: true, Description: "Reason the cluster cannot use profiles, if any."}
	attrs["default_eligible"] = schema.BoolAttribute{Computed: true, Description: "Whether the cluster meets the prerequisites for Default scheduling."}
	attrs["default_reason"] = schema.StringAttribute{Computed: true, Description: "Reason Default is unavailable, if any."}
	attrs["impact_available"] = schema.BoolAttribute{Computed: true, Description: "Whether Kubernetes could inspect current workload placement. When false, empty lists do not indicate an absence of impact."}
	attrs["affected_workloads"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Affected workload templates, each given as namespace/kind/name."}
	attrs["preserved_stateful_sets"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "StatefulSets keeping their existing placement, each given as namespace/kind/name."}
	resp.Schema = schema.Schema{Description: "Manage the cluster's Sandbox scheduling mode. Default requires an active, enabled Cluster profile. Use depends_on to create the profile first and remove it last. Destroy restores OptIn without deleting the cluster, profiles or volumes.", Attributes: attrs}
}

func (r *sandboxSchedulingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}

func (*sandboxSchedulingResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m sandboxSchedulingModel
	d := &resp.Diagnostics
	d.Append(req.Config.Get(ctx, &m)...)
	if d.HasError() {
		return
	}
	sandboxValidateID(d, "cluster_id", "kcl_", m.ClusterID)
	sandboxValidateTimeout(d, m.OperationTimeout)
	if mode := m.Mode.ValueString(); known(m.Mode) && mode != "OptIn" && mode != "Default" {
		d.AddAttributeError(path.Root("mode"), "Invalid Sandbox scheduling mode", "Use OptIn or Default.")
	}
}

func readScheduling(ctx context.Context, c *client.Client, project, cluster string) (schedulingView, string, error) {
	var v schedulingView
	tag, err := readDocument(ctx, c, clusterPath(c, project, cluster, "sandbox-scheduling"), &v)
	if err == nil && (v.Mode != "OptIn" && v.Mode != "Default" || v.Status == "" || v.ImpactAvailable && (v.AffectedWorkloads == nil || v.PreservedStatefulSets == nil)) {
		err = errors.New("the Kubernetes response has incomplete Sandbox scheduling settings")
	}
	if !v.ImpactAvailable {
		v.AffectedWorkloads, v.PreservedStatefulSets = nil, nil
	}
	return v, tag, err
}

func (m *sandboxSchedulingModel) fill(ctx context.Context, c *client.Client, v schedulingView, tag string) {
	m.ID, m.OrganizationID = m.ClusterID, types.StringValue(c.OrganizationID)
	m.Mode, m.Status, m.Reason = types.StringValue(v.Mode), types.StringValue(v.Status), types.StringPointerValue(v.Reason)
	m.Generation, m.ETag = types.Int64Value(v.Generation), types.StringValue(tag)
	m.Eligible, m.EligibilityReason = types.BoolValue(v.Eligible), types.StringPointerValue(v.EligibilityReason)
	m.DefaultEligible, m.DefaultReason = types.BoolValue(v.DefaultEligible), types.StringPointerValue(v.DefaultReason)
	m.ImpactAvailable = types.BoolValue(v.ImpactAvailable)
	m.AffectedWorkloads, m.PreservedStatefulSets = listValue(ctx, v.AffectedWorkloads), listValue(ctx, v.PreservedStatefulSets)
	if !known(m.OperationID) {
		m.OperationID = types.StringValue("")
	}
	if !known(m.OperationTimeout) {
		m.OperationTimeout = types.StringValue(sandboxTimeout)
	}
}

func (r *sandboxSchedulingResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var old, m sandboxSchedulingModel
	d := &resp.Diagnostics
	if !req.State.Raw.IsNull() {
		d.Append(req.State.Get(ctx, &old)...)
	}
	if req.Plan.Raw.IsNull() {
		m = old
		m.Mode = types.StringValue("OptIn")
	} else {
		d.Append(req.Plan.Get(ctx, &m)...)
	}
	if d.HasError() || !known(m.Mode) || old.Mode.Equal(m.Mode) && m.ClusterID.Equal(old.ClusterID) && m.ProjectID.Equal(old.ProjectID) {
		return
	}
	if !known(m.ClusterID) || !known(m.ProjectID) || r.client == nil {
		if m.Mode.ValueString() == "Default" {
			d.AddWarning("Review Default scheduling", "The cluster is unknown until apply. Review existing workload templates before enabling automatic, billable Sandbox placement.")
		}
		return
	}
	current, _, err := readScheduling(ctx, r.client, m.ProjectID.ValueString(), m.ClusterID.ValueString())
	if err != nil {
		apiError(d, err)
		return
	}
	if current.Mode == m.Mode.ValueString() {
		return
	}
	detail := current.impact()
	if m.Mode.ValueString() == "Default" {
		detail = "New Pods from existing templates can start billable Sandboxes. A paused or full profile queues starts and replacements. " + detail
		if !current.DefaultEligible && current.DefaultReason != nil {
			detail += " " + *current.DefaultReason
		}
	}
	d.AddWarning("Changing Sandbox scheduling to "+m.Mode.ValueString(), detail)
}

func (r *sandboxSchedulingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m sandboxSchedulingModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	if d.HasError() || !validateOrg(m.OrganizationID, r.client, d) {
		return
	}
	r.apply(ctx, &m, nil, &resp.State, d)
}

func (r *sandboxSchedulingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m sandboxSchedulingModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if d.HasError() || !validateOrg(m.OrganizationID, r.client, d) {
		return
	}
	if r.refresh(ctx, &m, &resp.State, d, true) && waitMoving(ctx, r.client, m.Status.ValueString(), m.OperationID, m.OperationTimeout, sandboxTimeout, d) {
		r.refresh(ctx, &m, &resp.State, d, true)
	}
}

// The scheduling endpoint is a singleton. A 404 from an older service
// alone cannot establish that the cluster has gone away.
func (r *sandboxSchedulingResource) gone(ctx context.Context, m *sandboxSchedulingModel, err error) (bool, error) {
	return missingSandboxCluster(ctx, r.client, m.ProjectID.ValueString(), m.ClusterID.ValueString(), err)
}

func missingSandboxCluster(ctx context.Context, c *client.Client, project, cluster string, err error) (bool, error) {
	if !isNotFound(err) {
		return false, err
	}
	_, parentErr := c.Do(ctx, service, http.MethodGet, clusterPath(c, project, cluster), nil)
	if parentErr == nil {
		return false, err
	}
	return confirmedMissing(ctx, c, project, parentErr)
}

func (r *sandboxSchedulingResource) refresh(ctx context.Context, m *sandboxSchedulingModel, state *tfsdk.State, d *diag.Diagnostics, forget bool) bool {
	current, tag, err := readScheduling(ctx, r.client, m.ProjectID.ValueString(), m.ClusterID.ValueString())
	if err != nil {
		if forget {
			var missing bool
			if missing, err = r.gone(ctx, m, err); missing {
				state.RemoveResource(ctx)
				return false
			}
		}
		apiError(d, err)
		return false
	}
	m.fill(ctx, r.client, current, tag)
	d.Append(state.Set(ctx, m)...)
	return !d.HasError()
}

func (r *sandboxSchedulingResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old sandboxSchedulingModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	d.Append(req.State.Get(ctx, &old)...)
	if d.HasError() || !validateOrg(old.OrganizationID, r.client, d) {
		return
	}
	m.OperationID = old.OperationID
	r.apply(ctx, &m, &old.ETag, &resp.State, d)
}

// Only initial adoption has no prior state. A missing token on an existing
// resource is a lost precondition, even if the current GET has a valid tag.
func (r *sandboxSchedulingResource) apply(ctx context.Context, m *sandboxSchedulingModel, expected *types.String, state *tfsdk.State, d *diag.Diagnostics) {
	waitCtx, cancel := timeoutContext(ctx, m.OperationTimeout, sandboxTimeout, d)
	defer cancel()
	if d.HasError() {
		return
	}
	project, cluster := m.ProjectID.ValueString(), m.ClusterID.ValueString()
	current, tag, err := readScheduling(waitCtx, r.client, project, cluster)
	if err != nil {
		apiError(d, err)
		return
	}
	if expected != nil && expected.ValueString() != tag {
		d.AddError("Sandbox scheduling changed", "Refresh and review the cluster's current workload impact in a new plan.")
		return
	}
	mode := m.Mode.ValueString()
	if current.Mode == mode && current.Status == "active" {
		m.fill(ctx, r.client, current, tag)
		d.Append(state.Set(ctx, m)...)
		return
	}
	if mode == "Default" && !current.ImpactAvailable {
		d.AddError("Sandbox workload impact unavailable", "Wait for Kubernetes to report affected workloads and preserved StatefulSets before switching to Default.")
		return
	}
	if mode == "Default" && !current.DefaultEligible {
		detail := "Check the cluster's eligibility and enable admission on an active Cluster profile."
		if current.DefaultReason != nil {
			detail = *current.DefaultReason
		}
		d.AddError("Default scheduling unavailable", detail)
		return
	}
	out, err := changeDocument(waitCtx, r.client, http.MethodPatch, clusterPath(r.client, project, cluster, "sandbox-scheduling"), map[string]any{"mode": mode}, tag)
	if err != nil {
		apiError(d, err)
		return
	}
	m.ID, m.OrganizationID = m.ClusterID, types.StringValue(r.client.OrganizationID)
	m.OperationID, m.Status, m.ETag = operationID(out), types.StringValue("updating"), types.StringNull()
	d.Append(setKnown(ctx, state, m)...)
	if d.HasError() {
		return
	}
	succeeded := finish(waitCtx, r.client, out, cluster, m.OperationID.ValueString(), "Sandbox scheduling", d)
	if !succeeded && !d.HasError() {
		return // Still in progress. Keep the operation for the next refresh.
	}
	if r.refresh(ctx, m, state, d, false) && (m.Mode.ValueString() != mode || m.Status.ValueString() != "active") {
		d.AddError("Kubernetes has not confirmed "+mode, "Review the current scheduling status and reason before retrying.")
	}
}

func (r *sandboxSchedulingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m sandboxSchedulingModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if d.HasError() || !validateOrg(m.OrganizationID, r.client, d) {
		return
	}
	ctx, cancel := timeoutContext(ctx, m.OperationTimeout, sandboxTimeout, d)
	defer cancel()
	if d.HasError() {
		return
	}
	project, cluster := m.ProjectID.ValueString(), m.ClusterID.ValueString()
	current, tag, err := readScheduling(ctx, r.client, project, cluster)
	if err != nil {
		if missing, checkErr := r.gone(ctx, &m, err); !missing {
			apiError(d, checkErr)
		}
		return
	}
	if current.Mode == "OptIn" && current.Status == "active" {
		return
	}
	if tag != m.ETag.ValueString() {
		d.AddError("Sandbox scheduling changed", "Refresh and review a new plan before restoring OptIn.")
		return
	}
	out, err := changeDocument(ctx, r.client, http.MethodPatch, clusterPath(r.client, project, cluster, "sandbox-scheduling"), map[string]any{"mode": "OptIn"}, tag)
	if err != nil {
		apiError(d, err)
		return
	}
	if err = waitResponse(ctx, r.client, out); err != nil {
		apiError(d, fmt.Errorf("restoring OptIn, operation %s: %w", operationID(out).ValueString(), err))
		var failure *client.OperationError
		if errors.As(err, &failure) {
			m.OperationID = operationID(out)
			r.refresh(ctx, &m, &resp.State, d, false)
		}
		return
	}
	current, _, err = readScheduling(ctx, r.client, project, cluster)
	if err != nil {
		apiError(d, err)
		return
	}
	if current.Mode != "OptIn" || current.Status != "active" {
		d.AddError("Kubernetes has not confirmed OptIn", "Refresh and retry once Sandbox scheduling is active in OptIn mode.")
	}
}

func (r *sandboxSchedulingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importIDs(ctx, req, resp, r.client, []string{"cluster_id"}, []string{"kcl_"})
}
