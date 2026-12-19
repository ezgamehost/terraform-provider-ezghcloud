package lake

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	lookup "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func runSchema(a map[string]lookup.Attribute) {
	a["id"] = lookup.StringAttribute{Required: true, Description: "Existing run ID (lpr_)."}
	a["version"] = lookup.Int64Attribute{Computed: true, Description: "Pipeline version, when this run used an active version."}
	a["definition_digest"] = readString("Digest of the definition used by the run.")
	a["kind"] = readString("How the run was started.")
	a["status"] = readString("Run status.")
	a["parent_run_id"] = readString("Original run ID for a retry.")
	a["backfill_id"] = readString("Owning backfill, if any.")
	a["created_at"] = readString("Creation time.")
	a["started_at"] = readString("Start time, if started.")
	a["completed_at"] = readString("Completion time, if completed.")
	a["deadline"] = readString("Run deadline.")
	a["blocking_code"] = readString("Reason the run is blocked.")
	a["scanned_bytes"] = readString("Scanned bytes as a decimal string.")
	a["staged_bytes"] = readString("Staged bytes as a decimal string.")
	a["captured_bytes"] = readString("Captured bytes as a decimal string.")
	snapshots := stringFields("table_id", "snapshot_id")
	snapshots["revision"] = types.Int64Type
	a["inputs"] = readList("Input table revisions and snapshots.", snapshots)
	a["outputs"] = readList("Published table revisions and snapshots.", snapshots)
	steps := map[string]lookup.Attribute{"attempt": lookup.Int64Attribute{Computed: true}}
	for _, k := range []string{"node_id", "kind", "status", "started_at", "completed_at", "code", "rows", "bytes", "recovery_action"} {
		steps[k] = lookup.StringAttribute{Computed: true}
	}
	for _, k := range []string{"warehouse_id", "warehouse_query_id", "workflow_app_id", "workflow_run_id", "from_position", "until_position"} {
		steps[k] = lookup.StringAttribute{Computed: true, Sensitive: true}
	}
	a["steps"] = lookup.ListNestedAttribute{Computed: true, NestedObject: lookup.NestedAttributeObject{Attributes: steps}, Description: "Step attempts and recovery hints. Diagnostic IDs and decimal batch boundaries may be withheld by Lake."}
	a["checks"] = readList("Check outcomes and decimal counts, excluding review rows.", stringFields("node_id", "rule", "severity", "status", "checked", "rejected"))
}

type runSnapshot struct {
	TableID    string  `tfsdk:"table_id"`
	Revision   int64   `tfsdk:"revision"`
	SnapshotID *string `tfsdk:"snapshot_id"`
}

type runView struct {
	ProjectID        string        `json:"-" tfsdk:"project_id"`
	ID               string        `tfsdk:"id"`
	PipelineID       string        `tfsdk:"pipeline_id"`
	Version          *int64        `tfsdk:"version"`
	DefinitionDigest string        `tfsdk:"definition_digest"`
	Kind             string        `tfsdk:"kind"`
	Status           string        `tfsdk:"status"`
	ParentRunID      *string       `tfsdk:"parent_run_id"`
	BackfillID       *string       `tfsdk:"backfill_id"`
	CreatedAt        string        `tfsdk:"created_at"`
	StartedAt        *string       `tfsdk:"started_at"`
	CompletedAt      *string       `tfsdk:"completed_at"`
	Deadline         string        `tfsdk:"deadline"`
	BlockingCode     *string       `tfsdk:"blocking_code"`
	ScannedBytes     string        `tfsdk:"scanned_bytes"`
	StagedBytes      string        `tfsdk:"staged_bytes"`
	CapturedBytes    string        `tfsdk:"captured_bytes"`
	Inputs           []runSnapshot `tfsdk:"inputs"`
	Outputs          []runSnapshot `tfsdk:"outputs"`
	Steps            []stepView    `json:"-" tfsdk:"steps"`
	Checks           []checkView   `json:"-" tfsdk:"checks"`
}

type stepView struct {
	NodeID           string  `tfsdk:"node_id"`
	Kind             string  `tfsdk:"kind"`
	Status           string  `tfsdk:"status"`
	Attempt          int64   `tfsdk:"attempt"`
	StartedAt        *string `tfsdk:"started_at"`
	CompletedAt      *string `tfsdk:"completed_at"`
	Code             *string `tfsdk:"code"`
	Rows             *string `tfsdk:"rows"`
	Bytes            *string `tfsdk:"bytes"`
	WarehouseID      *string `tfsdk:"warehouse_id"`
	WarehouseQueryID *string `tfsdk:"warehouse_query_id"`
	WorkflowAppID    *string `tfsdk:"workflow_app_id"`
	WorkflowRunID    *string `tfsdk:"workflow_run_id"`
	FromPosition     *string `tfsdk:"from_position"`
	UntilPosition    *string `tfsdk:"until_position"`
	RecoveryAction   *string `tfsdk:"recovery_action"`
}

type checkView struct {
	NodeID   string  `tfsdk:"node_id"`
	Rule     string  `tfsdk:"rule"`
	Severity string  `tfsdk:"severity"`
	Status   string  `tfsdk:"status"`
	Checked  *string `tfsdk:"checked"`
	Rejected *string `tfsdk:"rejected"`
}

// Keep the shared list client's signed cursor handling and project only the
// known metadata fields from every page. No review endpoint is involved.
func runItems[T any](ctx context.Context, c *client.Client, route string) ([]T, error) {
	rows, err := c.List(ctx, service, route)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []T{}, nil
	}
	var items []T
	data, err := json.Marshal(rows)
	if err != nil || json.Unmarshal(data, &items) != nil {
		return nil, errors.New("the Lake API returned invalid run details")
	}
	return items, nil
}

func getRun(ctx context.Context, c *client.Client, b identity, id string) (*runView, error) {
	if !validID(id, "lpr") {
		return nil, errors.New("use an existing run ID (lpr_)")
	}
	route := b.item(c, pipelineKind, "runs", id)
	out, err := c.Do(ctx, service, "GET", route, nil)
	if err != nil {
		return nil, err
	}
	v := &runView{ProjectID: b.Project.ValueString()}
	if out.StatusCode != 200 || out.Decode(v) != nil || v.ID != id || v.PipelineID != b.ID.ValueString() ||
		!digestPattern.MatchString(v.DefinitionDigest) || v.Status == "" || v.Kind == "" || v.CreatedAt == "" || v.Deadline == "" ||
		v.Version != nil && *v.Version <= 0 || v.Inputs == nil || v.Outputs == nil ||
		!decimalValues(&v.ScannedBytes, &v.StagedBytes, &v.CapturedBytes) {
		return nil, errors.New("the Lake API returned invalid or mismatched run metadata")
	}
	v.Steps, err = runItems[stepView](ctx, c, route+"/steps")
	if err != nil {
		return nil, err
	}
	for _, step := range v.Steps {
		if step.NodeID == "" || step.Kind == "" || step.Status == "" || step.Attempt < 0 ||
			!decimalValues(step.Rows, step.Bytes, step.FromPosition, step.UntilPosition) {
			return nil, errors.New("the Lake API returned invalid step metadata")
		}
	}
	v.Checks, err = runItems[checkView](ctx, c, route+"/checks")
	if err != nil {
		return nil, err
	}
	for _, check := range v.Checks {
		if check.NodeID == "" || check.Rule == "" || check.Status == "" || !decimalValues(check.Checked, check.Rejected) {
			return nil, errors.New("the Lake API returned invalid check metadata")
		}
	}
	return v, nil
}
