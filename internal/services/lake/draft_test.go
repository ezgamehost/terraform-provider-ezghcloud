package lake_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

const (
	draftResource = "ezghcloud_lake_pipeline.sales"
	draftConfig   = `
resource "ezghcloud_lake_pipeline" "sales" {
  project_id = "prj_222222222222"
  definition_file = %q
  definition_sha256 = %q
}
data "ezghcloud_lake_pipeline" "sales" {
  project_id = "prj_222222222222"
  id = ezghcloud_lake_pipeline.sales.id
  depends_on = [ezghcloud_lake_pipeline.sales]
}
`
)

func example(t *testing.T, name string) (string, []byte) {
	t.Helper()
	filename, err := filepath.Abs(filepath.Join("../../../examples/lake-pipelines", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	return filename, raw
}

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

type draftFixture struct {
	previewAPI
	live      object
	document  []byte
	tag       string
	reads     int
	rejectPUT bool
	extra     func(http.ResponseWriter, *http.Request, []byte) bool
}

func newDraft(t *testing.T) (*draftFixture, string) {
	t.Helper()
	f := new(draftFixture)
	f.route = f.draftRoute
	cfg := previewServer(t, &f.previewAPI)
	return f, cfg
}

func (f *draftFixture) saveDefinition(raw []byte) bool {
	var def struct {
		Name          string
		FormatVersion int
		RunAsBotID    string
		Nodes         []object
	}
	if json.Unmarshal(raw, &def) != nil || def.FormatVersion != 1 || def.Name == "" || len(def.Nodes) == 0 || def.RunAsBotID == "" {
		return false
	}
	if f.live == nil {
		f.live = publicItem(pipelineID, def.Name, "draft")
		for _, key := range []string{"activeVersion", "activeDigest", "trigger", "runAsBotId", "lastRunId", "lastRunStatus", "nextRunAt", "checkpoint", "blockingCode", "lastPublishedAt", "oldestPendingAt"} {
			f.live[key] = nil
		}
		f.live["engines"], f.live["sources"] = []string{"lakeSql", "warehouseSql", "workflow"}, []string{"lakeTable"}
		f.live["pending"] = false
	}
	if f.live["name"] != def.Name {
		return false
	}
	f.document = bytes.Clone(raw)
	// The service's semantic digest differs from a file checksum. ETags
	// are opaque, never reconstructed from either digest.
	f.live["draftDigest"] = hash(append([]byte("semantic:"), raw...))
	f.tag = fmt.Sprintf(`"revision-%d"`, len(f.changes))
	return true
}
func (f *draftFixture) draftRoute(w http.ResponseWriter, r *http.Request, raw []byte) bool {
	switch r.Method + " " + r.URL.Path {
	case "POST " + root + "/pipelines":
		if f.live != nil || !f.saveDefinition(raw) {
			return false
		}
		writeAPI(w, 201, f.live)
	case "GET " + pipelinePath:
		if f.live == nil {
			writeAPI(w, 404, object{"error": object{"code": "not_found", "message": "gone"}})
			return true
		}
		writeAPI(w, 200, f.live)
	case "GET " + pipelinePath + "/draft":
		f.reads++
		w.Header().Set("ETag", f.tag)
		writeAPI(w, 200, json.RawMessage(f.document))
	case "PUT " + pipelinePath + "/draft":
		if f.tag == "" || r.Header.Get("If-Match") != f.tag {
			return false
		}
		if f.rejectPUT {
			writeAPI(w, 412, object{"error": object{"code": "precondition_failed", "message": "sensitive SQL must stay hidden"}})
			return true
		}
		if !f.saveDefinition(raw) {
			return false
		}
		w.Header().Set("ETag", f.tag)
		writeAPI(w, 200, json.RawMessage(f.document))
	case "DELETE " + pipelinePath:
		if f.live == nil {
			return false
		}
		f.live = nil
		f.accept(w, pipelineID, "pipeline", "DeletePipeline")
	default:
		return f.extra != nil && f.extra(w, r, raw)
	}
	return true
}

func TestAccLakePipelineDraft(t *testing.T) {
	t.Parallel()
	f, base := newDraft(t)
	file, raw := example(t, "daily-sales")
	cfg := base + fmt.Sprintf(draftConfig, file, hash(raw))
	next := bytes.Replace(raw, []byte("0 6 * * *"), []byte("0 8 * * *"), 1)
	v2 := filepath.Join(t.TempDir(), "sales.json")
	if err := os.WriteFile(v2, next, 0600); err != nil {
		t.Fatal(err)
	}
	updated := base + fmt.Sprintf(draftConfig, v2, hash(next))
	other, another := example(t, "order-topic")
	change := func(fn func()) func() { return func() { f.Lock(); defer f.Unlock(); fn() } }
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: base + fmt.Sprintf(draftConfig, file, hash(next)), PlanOnly: true, ExpectError: regexp.MustCompile("SHA-256")},
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(draftResource, "id", pipelineID),
			resource.TestCheckResourceAttr(draftResource, "name", "daily-sales"),
			resource.TestCheckResourceAttr(draftResource, "status", "draft"),
			resource.TestCheckResourceAttr("data."+draftResource, "engines.1", "warehouseSql"),
			resource.TestCheckResourceAttr("data."+draftResource, "sources.0", "lakeTable"),
			resource.TestCheckNoResourceAttr(draftResource, "definition"))},
		{Config: cfg, ConfigPlanChecks: empty},
		{Config: cfg, ResourceName: draftResource, ImportState: true, ImportStateId: org + "/" + project + "/" + pipelineID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"definition_file", "definition_sha256"}},
		{Config: base + fmt.Sprintf(draftConfig, other, hash(another)), PlanOnly: true, ExpectError: regexp.MustCompile("name is immutable")},
		{Config: updated, PreConfig: change(func() {
			if !bytes.Equal(f.document, raw) {
				t.Error("file bytes changed")
			}
		}), Check: resource.TestCheckResourceAttr(draftResource, "draft_digest", hash(append([]byte("semantic:"), next...)))},
		{Config: updated, ConfigPlanChecks: empty},
		{Config: updated, PreConfig: change(func() {
			// A concurrent edit is visible in the next plan instead of
			// leaving yesterday's file associated with someone else's draft.
			f.saveDefinition(raw)
		}), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(draftResource, plancheck.ResourceActionUpdate)}}},
		{Config: updated, ConfigPlanChecks: empty},
	}})
	f.Lock()
	defer f.Unlock()
	if !bytes.Equal(f.document, next) || !reflect.DeepEqual(f.changes, []string{"POST " + root + "/pipelines", "PUT " + pipelinePath + "/draft", "PUT " + pipelinePath + "/draft", "DELETE " + pipelinePath}) {
		t.Fatalf("unexpected document or mutations %v", f.changes)
	}
}

func TestAccLakePipelineInline(t *testing.T) {
	t.Parallel()
	f, base := newDraft(t)
	_, raw := example(t, "order-drops")
	cfg := base + `resource "ezghcloud_lake_pipeline" "sales" {
  project_id = "prj_222222222222"
  definition = <<JSON
` + string(raw) + "JSON\n}\n"
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: strings.Replace(cfg, `"kind":`, `"options":{"client_secret":"sensitive SQL"}, "kind":`, 1), PlanOnly: true, ExpectError: regexp.MustCompile("Remove credential fields")},
		{Config: strings.Replace(cfg, `"formatVersion": 1`, `"formatVersion": 1, "formatVersion": 1`, 1), PlanOnly: true, ExpectError: regexp.MustCompile("Invalid pipeline definition")},
		{Config: strings.Replace(cfg, "  definition =", "  definition_file = \"input.json\"\n  definition =", 1), PlanOnly: true, ExpectError: regexp.MustCompile("Choose one")},
		{Config: cfg, Check: resource.TestCheckResourceAttr(draftResource, "name", "order-drops")},
		{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
	f.Lock()
	defer f.Unlock()
	if !bytes.Equal(raw, f.document) {
		t.Fatal("changed inline bytes")
	}
}

func (cli previewCLI) refuses(t *testing.T, reason string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), cli.binary, args...)
	cmd.Dir = cli.dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), reason) || bytes.Contains(out, []byte("sensitive SQL")) || bytes.Contains(out, []byte("SELECT o.order_id")) {
		t.Fatalf("expected safe refusal for %s: %v\n%s", reason, err, out)
	}
}

func TestOpenTofuLakeDraftFences(t *testing.T) {
	cli := newTofu(t)
	f, base := newDraft(t)
	_, raw := example(t, "daily-sales")
	file := filepath.Join(cli.dir, "private.json")
	configure := func(contents []byte) {
		if err := os.WriteFile(file, contents, 0600); err != nil {
			t.Fatal(err)
		}
		cli.write(t, base+fmt.Sprintf(draftConfig, file, hash(contents)))
	}
	configure(bytes.Replace(raw, []byte(`"kind":`), []byte(`"options":{"passWord":"sensitive SQL"}, "kind":`), 1))
	cli.refuses(t, "Remove credential fields", "plan", "-no-color")
	configure(raw)
	cli.run(t, "plan", "-out=create.tfplan")
	next := bytes.Replace(raw, []byte("0 6 * * *"), []byte("0 9 * * *"), 1)
	if err := os.WriteFile(file, next, 0600); err != nil {
		t.Fatal(err)
	}
	cli.refuses(t, "SHA-256", "apply", "-no-color", "create.tfplan")
	configure(raw)
	cli.run(t, "apply", "-auto-approve")
	if s := cli.run(t, "state", "pull"); strings.Contains(s, "SELECT") || strings.Contains(s, "input.orders") || strings.Contains(s, "approve_daily_sales") {
		t.Fatal("artifact content leaked to state")
	}
	cli.run(t, "state", "rm", draftResource)
	cli.run(t, "import", "-input=false", draftResource, org+"/"+project+"/"+pipelineID)
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	configure(next)
	cli.run(t, "plan", "-out=update.tfplan")
	f.Lock()
	f.saveDefinition(bytes.Replace(raw, []byte("0 6 * * *"), []byte("0 7 * * *"), 1))
	f.Unlock()
	cli.refuses(t, "changed after planning", "apply", "-no-color", "update.tfplan")
	// Node-order edits can leave Lake's semantic digest unchanged.
	// They still have a different wire representation and strong ETag.
	cli.run(t, "plan", "-out=tag.tfplan")
	f.Lock()
	f.tag = `"order-edited"`
	f.Unlock()
	cli.refuses(t, "changed after planning", "apply", "-no-color", "tag.tfplan")
	f.Lock()
	f.tag = `W/"weak"`
	f.Unlock()
	cli.refuses(t, "strong ETag", "apply", "-no-color", "-auto-approve")
	f.Lock()
	f.tag = `"exact"`
	f.rejectPUT = true
	f.Unlock()
	cli.refuses(t, "precondition_failed", "apply", "-no-color", "-auto-approve")
	f.Lock()
	if !reflect.DeepEqual(f.changes, []string{"POST " + root + "/pipelines", "PUT " + pipelinePath + "/draft"}) {
		t.Errorf("an unsafe write or retry occurred %v", f.changes)
	}
	f.rejectPUT = false
	f.Unlock()
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	cli.run(t, "destroy", "-auto-approve")
}

func TestAccLakePipelineSourceDrafts(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"customer-mirror", "order-topic"} {
		t.Run(name, func(t *testing.T) {
			f, base := newDraft(t)
			file, raw := example(t, name)
			cfg := base + fmt.Sprintf(draftConfig, file, hash(raw))
			resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
				{Config: cfg, Check: resource.TestCheckResourceAttr(draftResource, "name", name)},
				{Config: cfg, PreConfig: func() {
					f.Lock()
					defer f.Unlock()
					for _, k := range []string{"engines", "sources", "lastPublishedAt", "oldestPendingAt"} {
						delete(f.live, k)
					}
				}, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
			}})
			f.Lock()
			defer f.Unlock()
			if !bytes.Equal(f.document, raw) {
				t.Fatal("draft was rewritten")
			}
		})
	}
}

func TestOpenTofuLakeMetadataOnly(t *testing.T) {
	cli := newTofu(t)
	f, base := newDraft(t)
	_, raw := example(t, "daily-sales")
	f.Lock()
	f.saveDefinition(raw)
	f.Unlock()
	cli.write(t, base+`
resource "ezghcloud_lake_pipeline" "sales" {
  project_id = "prj_222222222222"
}
data "ezghcloud_lake_pipeline" "metadata" {
  project_id = "prj_222222222222"
  id = "lpl_p1p2p3p4p5p6"
}
`)
	cli.run(t, "import", "-input=false", draftResource, org+"/"+project+"/"+pipelineID)
	cli.run(t, "plan", "-detailed-exitcode")
	cli.run(t, "destroy", "-auto-approve")
	f.Lock()
	defer f.Unlock()
	if f.reads != 0 || !reflect.DeepEqual(f.changes, []string{"DELETE " + pipelinePath}) {
		t.Fatal("metadata management requested the draft or made unplanned changes")
	}
}

func TestOpenTofuLakeDraftOrder(t *testing.T) {
	cli := newTofu(t)
	f, base := newDraft(t)
	file, raw := example(t, "daily-sales")
	first := base + fmt.Sprintf(draftConfig, file, hash(raw))
	cli.write(t, first)
	cli.run(t, "apply", "-auto-approve")
	var original object
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	nodes := original["nodes"].([]any)
	nodes[0], nodes[1] = nodes[1], nodes[0]
	reordered, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	reorder := func() {
		// Lake hashes nodes by ID but preserves their editable order.
		f.Lock()
		defer f.Unlock()
		f.document = reordered
		f.tag = `"different-order"`
	}
	next := bytes.Replace(raw, []byte("0 6 * * *"), []byte("0 9 * * *"), 1)
	v2 := filepath.Join(cli.dir, "next.json")
	if err := os.WriteFile(v2, next, 0600); err != nil {
		t.Fatal(err)
	}
	cli.write(t, base+fmt.Sprintf(draftConfig, v2, hash(next)))
	cli.run(t, "plan", "-refresh=false", "-out=edit.tfplan")
	reorder()
	cli.refuses(t, "changed after planning", "apply", "-no-color", "edit.tfplan")
	cli.write(t, first)
	cli.run(t, "apply", "-auto-approve")
	cli.run(t, "plan", "-detailed-exitcode")
	f.Lock()
	if !bytes.Equal(f.document, raw) || !reflect.DeepEqual(f.changes, []string{"POST " + root + "/pipelines", "PUT " + pipelinePath + "/draft"}) {
		t.Errorf("expected a single explicit reconciliation of node order, got %v", f.changes)
	}
	f.Unlock()
	cli.run(t, "plan", "-destroy", "-out=destroy.tfplan")
	reorder()
	cli.refuses(t, "changed after planning", "apply", "-no-color", "destroy.tfplan")
	cli.run(t, "destroy", "-auto-approve")
}
