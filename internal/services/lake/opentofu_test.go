package lake_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Terraform test harness injects legacy registry.terraform.io addresses
// that OpenTofu rejects. Run the real plugin against the same local fixtures.
// Set TOFU_ACC=1 with tofu on PATH. Neither init nor a registry is needed.
type previewCLI struct {
	dir    string
	binary string
}

func newTofu(t *testing.T) previewCLI {
	t.Helper()
	if os.Getenv("TOFU_ACC") != "1" {
		t.Skip("set TOFU_ACC=1 for local OpenTofu lifecycle tests")
	}
	return newPreviewCLI(t, "tofu")
}

func newPreviewCLI(t *testing.T, tool string) previewCLI {
	t.Helper()
	exe, err := exec.LookPath(tool)
	if err != nil {
		t.Fatal(err)
	}
	// Go's test cache can't see what the build below reads. main.go is all of it that isn't in this
	// test binary too: reading it makes it an input of the result.
	if _, err := os.ReadFile("../../../main.go"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", filepath.Join(bin, "terraform-provider-ezghcloud"), "../../..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build provider: %v\n%s", err, out)
	}
	cfg := filepath.Join(dir, "tofu.tfrc")
	text := fmt.Sprintf(`provider_installation {
  dev_overrides {
    "tf.ezghcloud.com/ezgamehost/ezghcloud" = %q
  }
}
`, bin)
	if err := os.WriteFile(cfg, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CLI_CONFIG_FILE", cfg)
	t.Setenv("CHECKPOINT_DISABLE", "1")
	t.Setenv("TF_IN_AUTOMATION", "1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	return previewCLI{dir, exe}
}

func (cli previewCLI) write(t *testing.T, config string) {
	t.Helper()
	const header = `terraform {
  required_providers {
    ezghcloud = {
      source = "tf.ezghcloud.com/ezgamehost/ezghcloud"
    }
  }
}
`
	if err := os.WriteFile(filepath.Join(cli.dir, "main.tf"), []byte(header+config), 0600); err != nil {
		t.Fatal(err)
	}
}

func (cli previewCLI) run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), cli.binary, args...)
	cmd.Dir = cli.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", filepath.Base(cli.binary), args[0], err, out)
	}
	return string(out)
}

func TestOpenTofuLakeTablePolicy(t *testing.T) {
	cli := newTofu(t)
	f, cfg := setup(t)
	f.writePolicy = object{"mode": "replaceAll"}
	cfg = strings.Replace(cfg, "history_hours = 72", "history_hours = 72\n  write_policy = {mode = \"replaceAll\"}", 1)
	cli.write(t, cfg)
	cli.run(t, "validate")
	cli.run(t, "apply", "-auto-approve", "-input=false")
	cli.run(t, "plan", "-detailed-exitcode", "-input=false")
	cli.run(t, "state", "rm", tableResource)
	cli.run(t, "import", "-input=false", tableResource, org+"/"+project+"/"+tableID)
	cli.run(t, "plan", "-detailed-exitcode", "-input=false")
	cli.run(t, "plan", "-destroy", "-out=delete.tfplan", "-input=false")
	// Another pipeline can take and release this target before apply.
	f.Lock()
	f.objects[table]["writerGeneration"] = 3
	f.Unlock()
	cli.refuses(t, "writer generation changed", "apply", "-no-color", "delete.tfplan")
	writer := func(owner any, generation int) {
		f.Lock()
		defer f.Unlock()
		o := f.objects[table]
		o["writerStatus"], o["writerPipelineId"], o["writerGeneration"] = "unmaintained", owner, generation
		if owner != nil {
			o["writerStatus"] = "managed"
		}
	}
	// Releasing the planned owner is expected. A second owner claiming,
	// publishing and releasing the table also leaves it unmaintained.
	writer(pipelineID, 3)
	cli.run(t, "plan", "-destroy", "-out=changed.tfplan", "-input=false")
	writer(nil, 5)
	cli.refuses(t, "writer generation changed", "apply", "-no-color", "changed.tfplan")
	writer(pipelineID, 5)
	cli.run(t, "plan", "-destroy", "-out=released.tfplan", "-input=false")
	writer(nil, 6)
	cli.run(t, "apply", "-input=false", "released.tfplan")
}
