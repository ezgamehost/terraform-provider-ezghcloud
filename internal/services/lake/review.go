package lake

import (
	"context"
	"errors"
	"strconv"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	lookup "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Read-only projections use an allowlist. Never copy a free-form issue
// message, SQL, arbitrary JSON or a review sample into a plan or state.
type pipelineInspector struct {
	view   string
	client *client.Client
}

func (l *pipelineInspector) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_lake_pipeline_" + l.view
}

func (l *pipelineInspector) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	configure(req.ProviderData, &l.client, &resp.Diagnostics)
}

func readString(desc string) lookup.StringAttribute {
	return lookup.StringAttribute{Computed: true, Description: desc}
}

func stringFields(names ...string) map[string]attr.Type {
	fields := make(map[string]attr.Type, len(names))
	for _, name := range names {
		fields[name] = types.StringType
	}
	return fields
}

func readList(desc string, fields map[string]attr.Type) lookup.ListAttribute {
	return lookup.ListAttribute{Computed: true, ElementType: types.ObjectType{AttrTypes: fields}, Description: desc}
}

func (l *pipelineInspector) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	a := map[string]lookup.Attribute{
		"project_id":  lookup.StringAttribute{Required: true, Description: "Project ID (prj_)."},
		"pipeline_id": lookup.StringAttribute{Required: true, Description: "Pipeline ID (lpl_)."},
	}
	resp.Schema.Attributes = a
	switch l.view {
	case "run":
		resp.Schema.Description = "Read an existing run, its steps and its checks using lake.pipelines.get. This never starts work or retrieves samples."
		runSchema(a)
	case "version":
		resp.Schema.Description = "Metadata for one immutable version. Requires lake.pipelines.get. Does not fetch its definition."
		a["version"] = lookup.Int64Attribute{Required: true, Description: "Positive version number."}
		a["definition_digest"] = readString("Digest of the frozen definition.")
		a["plan_digest"] = readString("Plan digest accepted at activation.")
		a["run_as_bot_id"] = readString("Bot bound to this version.")
		a["trigger"] = readString("Trigger kind.")
		a["status"] = readString("Version status.")
		a["created_at"] = readString("Creation time.")
	case "plan":
		resp.Schema.Description = "Plan the current Lake draft for review. Requires lake.pipelines.plan and lake.pipelines.readDefinition. This does not activate the pipeline or execute work."
		a["definition_digest"] = readString("Digest of the planned draft.")
		a["plan_digest"] = readString("Review this digest before supplying it to an activation.")
		a["run_as_bot_id"] = readString("Proposed bot. Activation requires bots.pass on this exact bot.")
		a["checkpoint"] = readString("Opaque progress digest, if available.")
		a["ready"] = lookup.BoolAttribute{Computed: true, Description: "Whether the plan is ready for activation."}
		a["compatible"] = lookup.BoolAttribute{Computed: true, Description: "Whether progress can be reused. Incompatible progress needs separate intervention before runs can start."}
		a["overlap"] = lookup.BoolAttribute{Computed: true, Description: "Whether input ranges overlap, if known."}
		a["scan_bytes"] = readString("Estimated scan bytes as a decimal string, if known.")
		a["staged_bytes"] = readString("Estimated staged bytes as a decimal string, if known.")
		a["estimated_slices"] = lookup.Int64Attribute{Computed: true, Description: "Estimated number of bootstrap slices, if known."}
		for key, desc := range map[string]string{"order": "Topological step order.", "transfers": "Proposed data transfers.", "destinations": "Proposed destinations."} {
			a[key] = lookup.ListAttribute{Computed: true, ElementType: types.StringType, Description: desc}
		}
		for key, desc := range map[string]string{"permissions": "Permissions needed for this plan.", "added_permissions": "Permissions added since the active version.", "removed_permissions": "Permissions removed since the active version."} {
			a[key] = readList(desc, stringFields("action", "resource_name"))
		}
		a["issues"] = readList("Issue codes and affected steps.", stringFields("node_id", "code"))
		bounds := readList("Authorized batch or revision boundaries with optional estimates.", stringFields("node_id", "resource_id", "from_position", "until_position", "known_bytes", "retention_seconds"))
		bounds.Sensitive = true
		a["bounds"] = bounds
		limits := stringFields("max_scan_bytes", "max_staged_bytes")
		limits["timeout_seconds"] = types.Int64Type
		a["limits"] = lookup.ObjectAttribute{Computed: true, AttributeTypes: limits, Description: "Recurring scan, stage and wall-clock limits."}
		a["bootstrap"] = lookup.ObjectAttribute{Computed: true, AttributeTypes: limits, Description: "Cumulative limits for the initial baseline."}
	}
}

func (l *pipelineInspector) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	d := &resp.Diagnostics
	var b identity
	d.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &b.Project)...)
	d.Append(req.Config.GetAttribute(ctx, path.Root("pipeline_id"), &b.ID)...)
	if d.HasError() {
		return
	}
	if err := b.validate(l.client, false); err != nil {
		d.AddError("Invalid Lake scope", err.Error())
		return
	}
	if !validID(b.ID.ValueString(), "lpl") {
		d.AddAttributeError(path.Root("pipeline_id"), "Invalid pipeline ID", "Use a pipeline ID (lpl_).")
		return
	}
	var m any
	var err error
	switch l.view {
	case "run":
		var id types.String
		d.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
		if d.HasError() {
			return
		}
		m, err = getRun(ctx, l.client, b, id.ValueString())
	case "version":
		var n types.Int64
		d.Append(req.Config.GetAttribute(ctx, path.Root("version"), &n)...)
		if d.HasError() {
			return
		}
		m, err = getVersion(ctx, l.client, b, n.ValueInt64())
	case "plan":
		m, err = getPlan(ctx, l.client, b)
	}
	if err != nil {
		report(d, err)
		return
	}
	d.Append(resp.State.Set(ctx, m)...)
}

type versionView struct {
	ProjectID        string `json:"-" tfsdk:"project_id"`
	PipelineID       string `tfsdk:"pipeline_id"`
	Version          int64  `tfsdk:"version"`
	DefinitionDigest string `tfsdk:"definition_digest"`
	PlanDigest       string `tfsdk:"plan_digest"`
	RunAsBotID       string `tfsdk:"run_as_bot_id"`
	Trigger          string `tfsdk:"trigger"`
	Status           string `tfsdk:"status"`
	CreatedAt        string `tfsdk:"created_at"`
}

func getVersion(ctx context.Context, c *client.Client, b identity, n int64) (*versionView, error) {
	if n <= 0 {
		return nil, errors.New("use a positive pipeline version")
	}
	out, err := c.Do(ctx, service, "GET", b.item(c, pipelineKind, "versions", strconv.FormatInt(n, 10)), nil)
	if err != nil {
		return nil, err
	}
	v := &versionView{ProjectID: b.Project.ValueString()}
	if out.StatusCode != 200 || out.Decode(v) != nil || v.PipelineID != b.ID.ValueString() || v.Version != n ||
		!digestPattern.MatchString(v.DefinitionDigest) || !digestPattern.MatchString(v.PlanDigest) ||
		!validID(v.RunAsBotID, "bot") || v.Trigger == "" || v.Status == "" || v.CreatedAt == "" {
		return nil, errors.New("the Lake API returned an invalid or mismatched pipeline version")
	}
	return v, nil
}

type planLimit struct {
	MaxScanBytes   string `tfsdk:"max_scan_bytes"`
	MaxStagedBytes string `tfsdk:"max_staged_bytes"`
	TimeoutSeconds int64  `tfsdk:"timeout_seconds"`
}

func (l planLimit) valid() bool {
	return counter.MatchString(l.MaxScanBytes) && counter.MatchString(l.MaxStagedBytes) && l.TimeoutSeconds > 0
}

type permission struct {
	Action       string `tfsdk:"action"`
	ResourceName string `tfsdk:"resource_name"`
}
type issue struct {
	NodeID *string `tfsdk:"node_id"`
	Code   string  `tfsdk:"code"`
}
type bound struct {
	NodeID           string  `tfsdk:"node_id"`
	ResourceID       string  `tfsdk:"resource_id"`
	FromPosition     *string `tfsdk:"from_position"`
	UntilPosition    *string `tfsdk:"until_position"`
	KnownBytes       *string `tfsdk:"known_bytes"`
	RetentionSeconds *string `tfsdk:"retention_seconds"`
}

type reviewPlan struct {
	ProjectID          string       `json:"-" tfsdk:"project_id"`
	PipelineID         string       `tfsdk:"pipeline_id"`
	DefinitionDigest   string       `tfsdk:"definition_digest"`
	PlanDigest         string       `tfsdk:"plan_digest"`
	RunAsBotID         string       `tfsdk:"run_as_bot_id"`
	Checkpoint         *string      `tfsdk:"checkpoint"`
	Ready              *bool        `tfsdk:"ready"`
	Compatible         *bool        `tfsdk:"compatible"`
	Overlap            *bool        `tfsdk:"overlap"`
	ScanBytes          *string      `tfsdk:"scan_bytes"`
	StagedBytes        *string      `tfsdk:"staged_bytes"`
	EstimatedSlices    *int64       `tfsdk:"estimated_slices"`
	Limits             planLimit    `tfsdk:"limits"`
	Bootstrap          planLimit    `tfsdk:"bootstrap"`
	Order              []string     `tfsdk:"order"`
	Transfers          []string     `tfsdk:"transfers"`
	Destinations       []string     `tfsdk:"destinations"`
	Permissions        []permission `tfsdk:"permissions"`
	AddedPermissions   []permission `tfsdk:"added_permissions"`
	RemovedPermissions []permission `tfsdk:"removed_permissions"`
	Issues             []issue      `tfsdk:"issues"`
	Bounds             []bound      `tfsdk:"bounds"`
}

func decimalValues(values ...*string) bool {
	for _, v := range values {
		if v != nil && !counter.MatchString(*v) {
			return false
		}
	}
	return true
}

func getPlan(ctx context.Context, c *client.Client, b identity) (*reviewPlan, error) {
	out, err := c.Do(ctx, service, "POST", b.item(c, pipelineKind, "plan"), struct{}{})
	if err != nil {
		return nil, err
	}
	// The optional operator fields were added after the original plan.
	v := &reviewPlan{ProjectID: b.Project.ValueString(), Destinations: []string{}, Bounds: []bound{}, AddedPermissions: []permission{}, RemovedPermissions: []permission{}}
	if out.StatusCode != 200 || out.Decode(v) != nil || v.PipelineID != b.ID.ValueString() ||
		!digestPattern.MatchString(v.PlanDigest) || !digestPattern.MatchString(v.DefinitionDigest) ||
		!validID(v.RunAsBotID, "bot") || v.Ready == nil || v.Compatible == nil ||
		!v.Limits.valid() || !v.Bootstrap.valid() || !decimalValues(v.ScanBytes, v.StagedBytes) ||
		v.Order == nil || v.Permissions == nil || v.Transfers == nil || v.Issues == nil {
		return nil, errors.New("the Lake API returned an invalid or mismatched pipeline plan")
	}
	for _, b := range v.Bounds {
		if !decimalValues(b.FromPosition, b.UntilPosition, b.KnownBytes, b.RetentionSeconds) {
			return nil, errors.New("the Lake API returned invalid pipeline plan boundaries")
		}
	}
	return v, nil
}
