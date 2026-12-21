package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type sandboxProfileResource struct{ client *client.Client }

type sandboxProfileModel struct {
	ID                           types.String `tfsdk:"id"`
	OrganizationID               types.String `tfsdk:"organization_id"`
	ProjectID                    types.String `tfsdk:"project_id"`
	ClusterID                    types.String `tfsdk:"cluster_id"`
	ResourceName                 types.String `tfsdk:"resource_name"`
	Name                         types.String `tfsdk:"name"`
	Scope                        types.String `tfsdk:"scope"`
	Namespace                    types.String `tfsdk:"namespace"`
	NamespaceUID                 types.String `tfsdk:"namespace_uid"`
	MatchLabels                  types.Map    `tfsdk:"match_labels"`
	SubnetID                     types.String `tfsdk:"subnet_id"`
	ImagePullBotID               types.String `tfsdk:"image_pull_bot_id"`
	MaxPods                      types.Int64  `tfsdk:"max_pods"`
	CompletedPodRetentionSeconds types.Int64  `tfsdk:"completed_pod_retention_seconds"`
	AdmissionEnabled             types.Bool   `tfsdk:"admission_enabled"`
	Tags                         types.Map    `tfsdk:"tags"`
	ActivePods                   types.Int64  `tfsdk:"active_pods"`
	Status                       types.String `tfsdk:"status"`
	Reason                       types.String `tfsdk:"reason"`
	Generation                   types.Int64  `tfsdk:"generation"`
	ETag                         types.String `tfsdk:"etag"`
	OperationID                  types.String `tfsdk:"operation_id"`
	OperationTimeout             types.String `tfsdk:"operation_timeout"`
}

type sandboxProfileView struct {
	Slug, ResourceName, Cluster, Name, Scope, Subnet, ImagePullBot, Status string
	Namespace, NamespaceUID, Reason                                        *string
	MatchLabels, Tags                                                      map[string]string
	MaxPods, CompletedPodRetentionSeconds, ActivePods, Generation          int64
	AdmissionEnabled                                                       bool
}

func (*sandboxProfileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_kubernetes_sandbox_profile"
}

func (*sandboxProfileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := sandboxAttributes()
	empty := mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{}))
	attrs["id"] = schema.StringAttribute{Computed: true, Description: "Sandbox profile ID (ksp_).", PlanModifiers: keepString}
	attrs["resource_name"] = schema.StringAttribute{Computed: true, Description: "IAM resource name for the cluster Bot's kubernetes.sandboxProfiles.launch grant.", PlanModifiers: keepString}
	attrs["name"] = schema.StringAttribute{Required: true, Description: "Profile name, 1–100 characters. Changing it replaces the profile.", PlanModifiers: replace}
	attrs["scope"] = schema.StringAttribute{Required: true, Description: "Cluster covers all application namespaces, including future ones. Namespace overrides it for matching Pods. Changing scope replaces the profile.", PlanModifiers: replace}
	attrs["namespace"] = schema.StringAttribute{Optional: true, Description: "Existing application namespace. Required for Namespace scope and omitted for Cluster. Changing it replaces the profile.", PlanModifiers: replace}
	attrs["namespace_uid"] = schema.StringAttribute{Computed: true, Description: "Bound namespace UID. Replace the profile if its namespace is recreated.", PlanModifiers: keepString}
	attrs["match_labels"] = schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType, Default: empty, Description: "Up to 50 literal label equalities. All must match. Empty selects the entire namespace and is required for Cluster scope. Changing the selector replaces the profile.", PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()}}
	attrs["subnet_id"] = schema.StringAttribute{Required: true, Description: "Subnet ID (sbn_) in the cluster VPC. Changing it replaces the profile.", PlanModifiers: replace}
	attrs["image_pull_bot_id"] = schema.StringAttribute{Required: true, Description: "Registry image pull Bot (bot_). Limit access to repositories safe for anyone creating workloads in scope. Changing it replaces the profile.", PlanModifiers: replace}
	attrs["max_pods"] = schema.Int64Attribute{Required: true, Description: "Maximum concurrent claims, 1–300. The cluster also counts managed node group maxima toward its limit."}
	attrs["completed_pod_retention_seconds"] = schema.Int64Attribute{Required: true, Description: "Retain completed Pods for 0–3600 seconds. Retention holds a slot and incurs Sandbox charges. Use zero to skip retention. Changes apply to new Pods."}
	attrs["admission_enabled"] = schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false), Description: "Defaults to false. Create or replace the profile with admission disabled. Enable it in a later apply after granting the cluster Bot kubernetes.sandboxProfiles.launch on the new profile, network.subnets.get on the subnet and firewall.firewalls.attach on the node firewall."}
	attrs["tags"] = schema.MapAttribute{Optional: true, Computed: true, ElementType: types.StringType, Default: empty, Description: "Resource tags."}
	attrs["active_pods"] = schema.Int64Attribute{Computed: true, Description: "Claims occupying slots, including Pods starting, retaining logs or waiting for a safe stop. For a Pod waiting on a previous volume attachment, check its SandboxPending condition and Events in Kubernetes."}
	resp.Schema = schema.Schema{Description: "Run each selected Pod in a managed Sandbox. A matching namespace override still takes precedence when full or paused. Pausing queues new starts and leaves running Pods alone. Drain before replacement or deletion. Retained volumes are billed separately.", Attributes: attrs}
}

func (r *sandboxProfileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	configure(req.ProviderData, &resp.Diagnostics, &r.client)
}

var sandboxNamespace = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
var sandboxLabelName = regexp.MustCompile(`^([A-Za-z0-9][-A-Za-z0-9_.]{0,61})?[A-Za-z0-9]$`)

func sandboxLabelKey(key string) bool {
	prefix, name, qualified := strings.Cut(key, "/")
	if !qualified {
		return sandboxLabelName.MatchString(key)
	}
	if len(prefix) > 253 || !sandboxLabelName.MatchString(name) {
		return false
	}
	for part := range strings.SplitSeq(prefix, ".") {
		if !sandboxNamespace.MatchString(part) {
			return false
		}
	}
	return true
}

func (*sandboxProfileResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m sandboxProfileModel
	d := &resp.Diagnostics
	d.Append(req.Config.Get(ctx, &m)...)
	if d.HasError() {
		return
	}
	sandboxValidateID(d, "cluster_id", "kcl_", m.ClusterID)
	sandboxValidateID(d, "subnet_id", "sbn_", m.SubnetID)
	sandboxValidateID(d, "image_pull_bot_id", "bot_", m.ImagePullBotID)
	sandboxValidateTimeout(d, m.OperationTimeout)
	if name := m.Name.ValueString(); known(m.Name) && (name == "" || name != strings.TrimSpace(name) || utf8.RuneCountInString(name) > 100 || strings.IndexFunc(name, unicode.IsControl) >= 0) {
		d.AddAttributeError(path.Root("name"), "Invalid Sandbox profile name", "Use 1–100 characters without surrounding whitespace or control characters.")
	}
	if known(m.Scope) {
		switch m.Scope.ValueString() {
		case "Cluster":
			if known(m.Namespace) || len(m.MatchLabels.Elements()) > 0 {
				d.AddAttributeError(path.Root("scope"), "Cluster scope covers all application namespaces", "Omit namespace and leave match_labels empty.")
			}
		case "Namespace":
			if ns := m.Namespace.ValueString(); !m.Namespace.IsUnknown() && (!sandboxNamespace.MatchString(ns) || strings.HasPrefix(ns, "kube-")) {
				d.AddAttributeError(path.Root("namespace"), "Namespace scope requires an application namespace", "Use the existing namespace name with 1–63 lowercase letters, digits or interior dashes.")
			}
		default:
			d.AddAttributeError(path.Root("scope"), "Invalid Sandbox profile scope", "Use Cluster or Namespace.")
		}
	}
	if len(m.MatchLabels.Elements()) > 50 {
		d.AddAttributeError(path.Root("match_labels"), "Too many match labels", "Supply at most 50 label equalities.")
	}
	for key, attr := range m.MatchLabels.Elements() {
		value := attr.(types.String)
		if !sandboxLabelKey(key) || value.IsNull() || known(value) && value.ValueString() != "" && !sandboxLabelName.MatchString(value.ValueString()) {
			d.AddAttributeError(path.Root("match_labels").AtMapKey(key), "Invalid Sandbox match label", "Use a Kubernetes label key and a literal string value. An empty string matches an empty label.")
		}
	}
	if n := m.MaxPods.ValueInt64(); known(m.MaxPods) && (n < 1 || n > 300) {
		d.AddAttributeError(path.Root("max_pods"), "Invalid Sandbox Pod limit", "Use a limit between 1 and 300.")
	}
	if n := m.CompletedPodRetentionSeconds.ValueInt64(); known(m.CompletedPodRetentionSeconds) && (n < 0 || n > 3600) {
		d.AddAttributeError(path.Root("completed_pod_retention_seconds"), "Invalid Pod retention", "Use a retention between 0 and 3600 seconds.")
	}
}

func requirePausedProfile(d *diag.Diagnostics, plan sandboxProfileModel) {
	if plan.AdmissionEnabled.ValueBool() {
		d.AddError("Create a paused Sandbox profile", "Set admission_enabled = false for creation or replacement. Apply, grant the cluster Bot kubernetes.sandboxProfiles.launch on the new resource_name, then enable admission in a separate apply.")
	}
}

func (r *sandboxProfileResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var old, plan sandboxProfileModel
	d := &resp.Diagnostics
	if !req.State.Raw.IsNull() {
		d.Append(req.State.Get(ctx, &old)...)
	}
	if !req.Plan.Raw.IsNull() {
		d.Append(req.Plan.Get(ctx, &plan)...)
	}
	if d.HasError() {
		return
	}
	if !req.Plan.Raw.IsNull() && (req.State.Raw.IsNull() || len(resp.RequiresReplace) > 0) {
		requirePausedProfile(d, plan)
	}
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || len(resp.RequiresReplace) > 0 {
		if old.ActivePods.ValueInt64() > 0 {
			d.AddWarning("Drain the Sandbox profile before removal", fmt.Sprintf("%d claims still hold slots. Pause new starts and wait for Pods, storage and pending handoffs to finish. Retained volumes continue to incur charges.", old.ActivePods.ValueInt64()))
		}
		return
	}
	if plan.AdmissionEnabled.ValueBool() && !old.AdmissionEnabled.ValueBool() {
		d.AddWarning("Enabling Sandbox admission", "Anyone who can create workloads in scope can spend this budget and use images accessible to the image pull Bot. Check the cluster Bot's kubernetes.sandboxProfiles.launch, network.subnets.get and firewall.firewalls.attach grants.")
	}
	if known(plan.MaxPods) && plan.MaxPods.ValueInt64() < old.ActivePods.ValueInt64() {
		d.AddWarning("Drain the Sandbox profile before reducing its limit", fmt.Sprintf("%d slots are occupied. Wait for Pods, retention and storage handoffs to finish before lowering max_pods to %d.", old.ActivePods.ValueInt64(), plan.MaxPods.ValueInt64()))
	}
	if known(plan.AdmissionEnabled) && !plan.AdmissionEnabled.ValueBool() && old.AdmissionEnabled.ValueBool() && r.client != nil {
		s, _, err := readScheduling(ctx, r.client, old.ProjectID.ValueString(), old.ClusterID.ValueString())
		if err != nil {
			apiError(d, err)
			return
		}
		if s.Mode == "Default" {
			d.AddWarning("Pausing a Sandbox profile in Default mode", "Matching starts and replacements queue until admission resumes. "+s.impact())
		}
	}
}

func (r *sandboxProfileResource) path(m *sandboxProfileModel, id ...string) string {
	return clusterPath(r.client, m.ProjectID.ValueString(), m.ClusterID.ValueString(), append([]string{"sandbox-profiles"}, id...)...)
}

func (r *sandboxProfileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m sandboxProfileModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	// An unknown value at plan time may resolve to true during apply.
	requirePausedProfile(d, m)
	if d.HasError() || !validateOrg(m.OrganizationID, r.client, d) {
		return
	}
	createCtx, cancel := timeoutContext(ctx, m.OperationTimeout, sandboxTimeout, d)
	defer cancel()
	body := map[string]any{
		"name": m.Name.ValueString(), "scope": m.Scope.ValueString(), "namespace": m.Namespace.ValueStringPointer(),
		"matchLabels": stringMap(ctx, m.MatchLabels, d), "subnet": m.SubnetID.ValueString(), "imagePullBot": m.ImagePullBotID.ValueString(),
		"maxPods": m.MaxPods.ValueInt64(), "completedPodRetentionSeconds": m.CompletedPodRetentionSeconds.ValueInt64(), "tags": stringMap(ctx, m.Tags, d),
	}
	if d.HasError() {
		return
	}
	m.Status, m.OrganizationID = types.StringValue("creating"), types.StringValue(r.client.OrganizationID)
	if !startAsync(createCtx, r.client, r.path(&m), body, &m.ID, &m.OperationID, &resp.State, &m, "Sandbox profile", d) {
		if d.HasError() && strings.HasPrefix(m.ID.ValueString(), "ksp_") {
			r.refresh(ctx, &m, &resp.State, d, false)
		}
		return
	}
	r.refresh(ctx, &m, &resp.State, d, false)
}

func (r *sandboxProfileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m sandboxProfileModel
	d := &resp.Diagnostics
	d.Append(req.State.Get(ctx, &m)...)
	if d.HasError() || !validateOrg(m.OrganizationID, r.client, d) {
		return
	}
	if r.refresh(ctx, &m, &resp.State, d, true) && waitMoving(ctx, r.client, m.Status.ValueString(), m.OperationID, m.OperationTimeout, sandboxTimeout, d) {
		r.refresh(ctx, &m, &resp.State, d, true)
	}
}

// A service rollback can remove the route while the profile still exists.
// Keep the ID and its grants unless the API identifies the missing resource
// or the parent cluster is itself gone from an accessible project.
func (r *sandboxProfileResource) gone(ctx context.Context, m *sandboxProfileModel, err error) (bool, error) {
	var e *client.Error
	if errors.As(err, &e) && e.StatusCode == http.StatusNotFound && e.Code == "not_found" && e.Message == "Sandbox profile not found" {
		return confirmedMissing(ctx, r.client, m.ProjectID.ValueString(), err)
	}
	return missingSandboxCluster(ctx, r.client, m.ProjectID.ValueString(), m.ClusterID.ValueString(), err)
}

func (r *sandboxProfileResource) refresh(ctx context.Context, m *sandboxProfileModel, state *tfsdk.State, d *diag.Diagnostics, forget bool) bool {
	var v sandboxProfileView
	tag, err := readDocument(ctx, r.client, r.path(m, m.ID.ValueString()), &v)
	if err != nil {
		if forget && isNotFound(err) {
			if missing, e := r.gone(ctx, m, err); missing {
				state.RemoveResource(ctx)
				return false
			} else {
				err = e
			}
		}
		apiError(d, err)
		return false
	}
	if !strings.HasPrefix(v.Slug, "ksp_") || !prefixedID.MatchString(v.Slug) || v.Slug != m.ID.ValueString() || v.Cluster != m.ClusterID.ValueString() ||
		v.Generation < 1 || v.Status == "" || v.ResourceName == "" || v.Name == "" || v.MaxPods < 1 || v.MatchLabels == nil || v.Tags == nil ||
		v.Subnet == "" || v.ImagePullBot == "" || v.Scope == "" || v.Scope == "Namespace" && (v.Namespace == nil || v.NamespaceUID == nil) {
		d.AddError("Invalid Sandbox profile response", "Kubernetes returned incomplete profile metadata or an unexpected profile or cluster ID.")
		return false
	}
	m.OrganizationID, m.ResourceName = types.StringValue(r.client.OrganizationID), types.StringValue(v.ResourceName)
	m.Name, m.Scope = types.StringValue(v.Name), types.StringValue(v.Scope)
	m.Namespace, m.NamespaceUID = types.StringPointerValue(v.Namespace), types.StringPointerValue(v.NamespaceUID)
	m.MatchLabels, m.Tags = mapValue(ctx, v.MatchLabels), mapValue(ctx, v.Tags)
	m.SubnetID, m.ImagePullBotID = types.StringValue(v.Subnet), types.StringValue(v.ImagePullBot)
	m.MaxPods, m.CompletedPodRetentionSeconds = types.Int64Value(v.MaxPods), types.Int64Value(v.CompletedPodRetentionSeconds)
	m.AdmissionEnabled, m.ActivePods = types.BoolValue(v.AdmissionEnabled), types.Int64Value(v.ActivePods)
	m.Status, m.Reason = types.StringValue(v.Status), types.StringPointerValue(v.Reason)
	m.Generation, m.ETag = types.Int64Value(v.Generation), types.StringValue(tag)
	if !known(m.OperationID) {
		m.OperationID = types.StringValue("")
	}
	if !known(m.OperationTimeout) {
		m.OperationTimeout = types.StringValue(sandboxTimeout)
	}
	d.Append(state.Set(ctx, m)...)
	return !d.HasError()
}

func (r *sandboxProfileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old sandboxProfileModel
	d := &resp.Diagnostics
	d.Append(req.Plan.Get(ctx, &m)...)
	d.Append(req.State.Get(ctx, &old)...)
	if d.HasError() || !validateOrg(old.OrganizationID, r.client, d) {
		return
	}
	body := map[string]any{}
	if !m.AdmissionEnabled.Equal(old.AdmissionEnabled) {
		body["admissionEnabled"] = m.AdmissionEnabled.ValueBool()
	}
	if !m.MaxPods.Equal(old.MaxPods) {
		body["maxPods"] = m.MaxPods.ValueInt64()
	}
	if !m.CompletedPodRetentionSeconds.Equal(old.CompletedPodRetentionSeconds) {
		body["completedPodRetentionSeconds"] = m.CompletedPodRetentionSeconds.ValueInt64()
	}
	if !m.Tags.Equal(old.Tags) {
		body["tags"] = stringMap(ctx, m.Tags, d)
	}
	if d.HasError() {
		return
	}
	if len(body) == 0 {
		m.OperationID = old.OperationID
		r.refresh(ctx, &m, &resp.State, d, false)
		return
	}
	r.patch(ctx, &m, body, old.ETag.ValueString(), &resp.State, d)
}

func (r *sandboxProfileResource) patch(ctx context.Context, m *sandboxProfileModel, body map[string]any, etag string, state *tfsdk.State, d *diag.Diagnostics) {
	waitCtx, cancel := timeoutContext(ctx, m.OperationTimeout, sandboxTimeout, d)
	defer cancel()
	if d.HasError() {
		return
	}
	out, err := changeDocument(waitCtx, r.client, http.MethodPatch, r.path(m, m.ID.ValueString()), body, etag)
	if err != nil {
		apiError(d, err)
		return
	}
	m.OperationID, m.Status, m.ETag = operationID(out), types.StringValue("updating"), types.StringNull()
	d.Append(setKnown(ctx, state, m)...)
	if d.HasError() {
		return
	}
	// Rollback can restore the previous limits and close admission under
	// another generation. Save the actual result even on operation failure.
	succeeded := finish(waitCtx, r.client, out, m.ID.ValueString(), m.OperationID.ValueString(), "Sandbox profile", d)
	if succeeded || d.HasError() {
		r.refresh(ctx, m, state, d, false)
	}
}

func (r *sandboxProfileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m sandboxProfileModel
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
	p := r.path(&m, m.ID.ValueString())
	if m.Status.ValueString() != "deleting" {
		out, err := changeDocument(ctx, r.client, http.MethodDelete, p, nil, m.ETag.ValueString())
		var e *client.Error
		switch {
		case err == nil:
			if err = waitResponse(ctx, r.client, out); err != nil {
				apiError(d, err)
				var failure *client.OperationError
				if errors.As(err, &failure) {
					m.OperationID = operationID(out)
					r.refresh(ctx, &m, &resp.State, d, false)
				}
				return
			}
		case errors.As(err, &e) && e.StatusCode == 409 && e.Code == "operation_in_progress":
		default:
			if missing, checkErr := r.gone(ctx, &m, err); !missing {
				apiError(d, checkErr)
			}
			return
		}
	}
	if err := waitForMissing(ctx, r.client, p); err != nil {
		if missing, checkErr := r.gone(ctx, &m, err); !missing {
			apiError(d, checkErr)
		}
	}
}

func (r *sandboxProfileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importIDs(ctx, req, resp, r.client, []string{"cluster_id", "id"}, []string{"kcl_", "ksp_"})
}
