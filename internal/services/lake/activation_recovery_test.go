package lake

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestRecoverPendingActivation(t *testing.T) {
	t.Parallel()
	// A terminal operation failure can leave a selected, failed enrollment.
	// Recover only a matching receipt, without issuing another activation.
	const id, bot = "lpl_111111111111", "bot_333333333333"
	projectPath := client.ProjectPath(testOrg, testProject, "pipelines", id)
	digest, plan := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, scenario := range []string{"failed", "expired", "superseded", "denied"} {
		t.Run(scenario, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method != "GET" {
					t.Errorf("retried activation: %s", req.Method)
					w.WriteHeader(400)
					return
				}
				switch req.URL.Path {
				case client.OrgPath(testOrg, "operations", testOp):
					switch scenario {
					case "expired":
						w.WriteHeader(404)
						_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
					case "denied":
						w.WriteHeader(403)
						_, _ = w.Write([]byte(`{"error":{"code":"access_denied"}}`))
					default:
						_, _ = w.Write([]byte(`{"status":"failed","error":{"code":"activation_incomplete","message":"private output"}}`))
					}
				case projectPath:
					if scenario == "denied" {
						t.Error("ignored operation access denial")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": id, "slug": id, "name": "orders", "organizationId": testOrg, "projectId": testProject,
						"resourceName": "ezgh:us-west-1:" + testOrg + ":" + testProject + ":" + id, "region": "us-west-1",
						"status": "failed", "createdAt": "2026-12-18T06:30:00.000Z", "updatedAt": "2026-12-18T06:30:00.000Z",
						"draftDigest": digest, "activeVersion": 2, "activeDigest": digest, "runAsBotId": bot, "pending": false,
					})
				case projectPath + "/versions/2":
					selected := plan
					if scenario == "superseded" {
						selected = strings.Repeat("c", 64)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"version": 2, "pipelineId": id, "definitionDigest": digest, "planDigest": selected, "runAsBotId": bot, "trigger": "manual", "status": "failed", "createdAt": "2026-12-18T06:30:00.000Z"})
				default:
					t.Errorf("unexpected lookup: %s", req.URL.Path)
					w.WriteHeader(400)
				}
			})
			ctx := t.Context()
			r := activationResource{client: c}
			var schema resource.SchemaResponse
			r.Schema(ctx, resource.SchemaRequest{}, &schema)
			state := tfsdk.State{Schema: schema.Schema}
			var m activationModel
			m.Org, m.Project, m.ID = types.StringValue(testOrg), types.StringValue(testProject), types.StringValue(id)
			m.PipelineID, m.PlanDigest, m.DefinitionDigest, m.Bot = m.ID, types.StringValue(plan), types.StringValue(digest), types.StringValue(bot)
			m.OperationID, m.Status = types.StringValue(testOp), types.StringValue("activating")
			if d := state.Set(ctx, m); d.HasError() {
				t.Fatal(d)
			}
			resp := resource.ReadResponse{State: state}
			r.Read(ctx, resource.ReadRequest{State: state}, &resp)
			if scenario == "superseded" || scenario == "denied" {
				if !resp.Diagnostics.HasError() || !resp.State.Raw.Equal(state.Raw) {
					t.Fatal("replaced the pending approval")
				}
				return
			}
			if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 || strings.Contains(resp.Diagnostics[0].Detail(), "private output") {
				t.Fatalf("cannot safely confirm the pending selection: %v", resp.Diagnostics)
			}
			if d := resp.State.Get(ctx, &m); d.HasError() || m.Version.ValueInt64() != 2 || !m.Active.ValueBool() || m.Status.ValueString() != "failed" {
				t.Fatalf("did not recover selected failed version: %v", d)
			}
		})
	}
}
