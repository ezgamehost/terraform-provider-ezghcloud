package lake_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use exactly the checked-in modules with a local provider override and
// fixture endpoints. Never initialize against a registry or a real project.
func TestLakePipelinePreviewExample(t *testing.T) {
	for _, driver := range []struct{ tool, gate string }{{"terraform", "TF_ACC"}, {"tofu", "TOFU_ACC"}} {
		t.Run(driver.tool, func(t *testing.T) {
			if os.Getenv(driver.gate) != "1" {
				t.Skip("set " + driver.gate + "=1 to exercise the example")
			}
			cli := newPreviewCLI(t, driver.tool)
			f, provider := newReview(t)
			f.Lock()
			f.live = nil
			f.Unlock()
			put := func(name string, content []byte) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(cli.dir, name), content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			module := func(name string) {
				t.Helper()
				b, err := os.ReadFile(filepath.Join("../../../examples/lake-pipelines-preview", name, "main.tf"))
				if err != nil {
					t.Fatal(err)
				}
				put("main.tf", b)
				cli.run(t, "fmt", "-check", "main.tf")
				cli.run(t, "validate", "-no-color")
			}
			put("fixture.tf", []byte(provider))
			module("prerequisites")
			_, raw := example(t, "daily-sales")
			put("daily-sales.json", raw)
			module(".")
			t.Setenv("TF_VAR_project_id", project)
			cli.run(t, "apply", "-auto-approve", "-input=false")
			cli.run(t, "plan", "-detailed-exitcode", "-input=false")
			if digest := cli.run(t, "output", "-raw", "plan_digest"); !strings.Contains(digest, hash([]byte("plan1"))) {
				t.Fatal("missing plan digest for review")
			}
			f.Lock()
			if !bytes.Equal(f.document, raw) || f.activations != 0 {
				t.Error("example did not preserve the draft for explicit review")
			}
			f.Unlock()
			t.Setenv("TF_VAR_approved_plan_digest", hash([]byte("plan1")))
			cli.run(t, "apply", "-auto-approve", "-input=false")
			// Active version and checkpoint changes affect future digests.
			// A plan lookup must never approve a new version on its own.
			f.Lock()
			f.plan["planDigest"] = hash([]byte("post-activation"))
			f.Unlock()
			cli.run(t, "apply", "-auto-approve", "-input=false")
			cli.run(t, "plan", "-detailed-exitcode", "-input=false")
			if s := cli.run(t, "state", "pull"); strings.Contains(s, "sensitive SQL") || strings.Contains(s, "SELECT ") || strings.Contains(s, "approve_daily_sales") {
				t.Fatal("example persisted private SQL or free-form diagnostics")
			}
			cli.run(t, "destroy", "-auto-approve", "-input=false")
			f.Lock()
			defer f.Unlock()
			if f.live != nil || f.activations != 1 {
				t.Fatalf("example requested unexpected changes %v", f.changes)
			}
		})
	}
}
