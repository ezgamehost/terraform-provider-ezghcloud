package lake

import (
	"context"
	"errors"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	pipelineKind  = kind{"pipeline", "pipelines", "lpl", "A Lake pipeline draft. Saving a definition never activates a version or launches work. Use a separate, reviewed activation. Destroy stops scheduling and retains published output."}
	digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type pipelineView struct {
	DraftDigest                                                 string
	ActiveVersion                                               *int64
	ActiveDigest, Trigger, RunAsBotID, LastRunID, LastRunStatus *string
	NextRunAt, Checkpoint, LastPublishedAt, OldestPendingAt     *string
	Pending                                                     *bool
	Engines, Sources                                            []string
}

type pipelineFields struct {
	identity
	itemTimes
	DraftDigest     types.String `tfsdk:"draft_digest"`
	ActiveVersion   types.Int64  `tfsdk:"active_version"`
	ActiveDigest    types.String `tfsdk:"active_digest"`
	Trigger         types.String `tfsdk:"trigger"`
	RunAsBotID      types.String `tfsdk:"run_as_bot_id"`
	LastRunID       types.String `tfsdk:"last_run_id"`
	LastRunStatus   types.String `tfsdk:"last_run_status"`
	NextRunAt       types.String `tfsdk:"next_run_at"`
	Checkpoint      types.String `tfsdk:"checkpoint"`
	BlockingCode    types.String `tfsdk:"blocking_code"`
	Pending         types.Bool   `tfsdk:"pending"`
	Engines         types.List   `tfsdk:"engines"`
	Sources         types.List   `tfsdk:"sources"`
	LastPublishedAt types.String `tfsdk:"last_published_at"`
	OldestPendingAt types.String `tfsdk:"oldest_pending_at"`
}

type pipelineModel struct {
	pipelineFields
	async
	Definition types.String `tfsdk:"definition"`
	File       types.String `tfsdk:"definition_file"`
	SHA256     types.String `tfsdk:"definition_sha256"`
}

func addPipelineSchema(a map[string]schema.Attribute) {
	a["project_id"] = schema.StringAttribute{Required: true, Description: "Project ID (prj_)."}
	a["name"] = immutable("Name from the definition. It cannot change.")
	a["definition"] = schema.StringAttribute{Optional: true, Sensitive: true, Description: "Inline version 1 JSON. Terraform and OpenTofu keep inline SQL in plans and state even when sensitive. Never include credentials."}
	a["definition_file"] = schema.StringAttribute{Optional: true, Sensitive: true, Description: "Local JSON artifact path. Set definition_sha256 to bind the exact bytes without storing SQL in state."}
	a["definition_sha256"] = schema.StringAttribute{Optional: true, Description: "Lowercase SHA-256 of the exact file, checked during planning and again before writing."}
	a["created_at"] = immutable("Creation time.")
	a["updated_at"] = computed("Last change time.")
	a["draft_digest"] = computed("Lake's semantic definition digest, independent of the artifact checksum.")
	a["active_version"] = schema.Int64Attribute{Computed: true, Description: "Active version, if any."}
	a["active_digest"] = computed("Active definition digest.")
	a["trigger"] = computed("Trigger of the active version.")
	a["run_as_bot_id"] = computed("Bot bound to the active version.")
	a["last_run_id"] = computed("Most recent run ID.")
	a["last_run_status"] = computed("Most recent run status.")
	a["next_run_at"] = computed("Next scheduled start.")
	a["checkpoint"] = computed("Opaque progress digest.")
	a["blocking_code"] = computed("Reason work is blocked.")
	a["pending"] = schema.BoolAttribute{Computed: true, Description: "Whether input is waiting."}
	a["engines"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Distinct engine kinds for the active version or draft."}
	a["sources"] = schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Distinct source kinds for the active version or draft."}
	a["last_published_at"] = computed("Most recent publication time.")
	a["oldest_pending_at"] = computed("Oldest outstanding input time.")
}

func (v *record) validatePipeline() error {
	if !digestPattern.MatchString(v.DraftDigest) || v.Pending == nil || (v.ActiveVersion == nil) != (v.ActiveDigest == nil) ||
		v.ActiveVersion != nil && (*v.ActiveVersion <= 0 || !digestPattern.MatchString(*v.ActiveDigest)) ||
		v.RunAsBotID != nil && !validID(*v.RunAsBotID, "bot") ||
		v.LastRunID != nil && !validID(*v.LastRunID, "lpr") {
		return errors.New("the Lake API returned invalid pipeline metadata")
	}
	return nil
}

func (m *pipelineModel) matchesDraft(v *record) bool {
	return m.Name.ValueString() == v.Name && m.DraftDigest.ValueString() == v.DraftDigest
}

func stringValues(ctx context.Context, values []string, d *diag.Diagnostics) types.List {
	if values == nil {
		values = []string{}
	}
	l, ds := types.ListValueFrom(ctx, types.StringType, values)
	d.Append(ds...)
	return l
}

func (m *pipelineModel) unlinkArtifact(d *diag.Diagnostics) {
	if known(m.Definition) || known(m.File) {
		m.File, m.SHA256, m.Definition = types.StringNull(), types.StringNull(), types.StringNull()
		d.AddWarning("Pipeline draft changed outside Terraform", "Review the current draft and the configured definition before reconciling this change.")
	}
}

func (m *pipelineModel) readPipeline(ctx context.Context, v *record, d *diag.Diagnostics) {
	// Never recover SQL from the API into state. An out-of-band edit must
	// disassociate the old local file or inline string from the new digest
	// so Terraform shows the proposed reconciliation during the next plan.
	if known(m.DraftDigest) && m.DraftDigest.ValueString() != v.DraftDigest {
		m.unlinkArtifact(d)
	}
	m.CreatedAt, m.UpdatedAt = types.StringValue(v.CreatedAt), types.StringValue(v.UpdatedAt)
	m.DraftDigest = types.StringValue(v.DraftDigest)
	m.ActiveVersion = types.Int64PointerValue(v.ActiveVersion)
	m.ActiveDigest, m.Trigger = types.StringPointerValue(v.ActiveDigest), types.StringPointerValue(v.Trigger)
	m.RunAsBotID = types.StringPointerValue(v.RunAsBotID)
	m.LastRunID, m.LastRunStatus = types.StringPointerValue(v.LastRunID), types.StringPointerValue(v.LastRunStatus)
	m.NextRunAt = types.StringPointerValue(v.NextRunAt)
	m.Checkpoint, m.BlockingCode = types.StringPointerValue(v.Checkpoint), types.StringPointerValue(v.BlockingCode)
	m.Pending = types.BoolPointerValue(v.Pending)
	m.Engines, m.Sources = stringValues(ctx, v.Engines, d), stringValues(ctx, v.Sources, d)
	m.LastPublishedAt, m.OldestPendingAt = types.StringPointerValue(v.LastPublishedAt), types.StringPointerValue(v.OldestPendingAt)
}
