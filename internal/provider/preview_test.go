package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

func pipelineSchema(t *testing.T, gate string) *tfprotov6.GetProviderSchemaResponse {
	t.Helper()
	t.Setenv("EZGHCLOUD_LAKE_PIPELINES_PREVIEW", gate)
	srv := providerserver.NewProtocol6(New("test")())()
	out, err := srv.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(out.Diagnostics) > 0 {
		t.Fatalf("protocol schema: %v %v", err, out.Diagnostics)
	}
	return out
}

func TestLakeTablePreviewGate(t *testing.T) {
	for _, gate := range []string{"", "true", "1"} {
		s := pipelineSchema(t, gate)
		for _, table := range []*tfprotov6.Schema{s.ResourceSchemas["ezghcloud_lake_table"], s.DataSourceSchemas["ezghcloud_lake_table"]} {
			attrs := map[string]bool{}
			for _, a := range table.Block.Attributes {
				attrs[a.Name] = true
			}
			for _, key := range []string{"write_policy", "writer_pipeline_id", "writer_status", "writer_generation"} {
				if attrs[key] != (gate == "1") {
					t.Errorf("gate=%q: %s exposed=%v", gate, key, attrs[key])
				}
			}
		}
	}
}

func checkPreviewResource(t *testing.T, name string, private ...string) {
	t.Helper()
	for _, gate := range []string{"", "1"} {
		s := pipelineSchema(t, gate)
		r, d := s.ResourceSchemas["ezghcloud_"+name], s.DataSourceSchemas["ezghcloud_"+name]
		if gate == "" {
			if r != nil || d != nil {
				t.Fatalf("%s exposed before opt-in", name)
			}
			continue
		}
		if r == nil || d == nil {
			t.Fatalf("missing %s preview resource or lookup", name)
		}
		for _, attr := range private {
			sensitive := false
			for _, a := range r.Block.Attributes {
				if a.Name == attr {
					sensitive = a.Sensitive
				}
			}
			if !sensitive {
				t.Errorf("resource %s.%s must be sensitive", name, attr)
			}
			for _, a := range d.Block.Attributes {
				if a.Name == attr {
					t.Errorf("lookup exposes private attribute %s.%s", name, attr)
				}
			}
		}
	}
}

func TestLakePipelineConnectionPreview(t *testing.T) {
	checkPreviewResource(t, "lake_pipeline_connection", "selector", "start", "format", "required_fields", "options")
}

func TestLakePipelineDraftPreview(t *testing.T) {
	checkPreviewResource(t, "lake_pipeline", "definition", "definition_file")
}

func TestLakePipelineReviewPreview(t *testing.T) {
	for _, gate := range []string{"", "1"} {
		s := pipelineSchema(t, gate)
		for _, kind := range []string{"plan", "version", "run", "activation"} {
			name := "ezghcloud_lake_pipeline_" + kind
			r, d := s.ResourceSchemas[name], s.DataSourceSchemas[name]
			if (r != nil) != (kind == "activation" && gate == "1") || (d != nil) != (kind != "activation" && gate == "1") {
				t.Errorf("%s: unexpected resource or data source exposure with gate %q", name, gate)
			}
		}
		for _, kind := range []string{"run", "preview", "backfill", "rebootstrap", "adoption"} {
			if s.ResourceSchemas["ezghcloud_lake_pipeline_"+kind] != nil {
				t.Errorf("provider must never run %s on apply", kind)
			}
		}
	}
}

func TestWarehouseExecutionProfilePreview(t *testing.T) {
	checkPreviewResource(t, "warehouse_execution_profile", "user", "secret_id", "secret_version", "secret_field", "connections", "objects")
}

func TestLakePipelineListPreview(t *testing.T) {
	for _, gate := range []string{"", "1"} {
		s := pipelineSchema(t, gate)
		if (s.DataSourceSchemas["ezghcloud_lake_pipelines"] != nil) != (gate == "1") || s.ResourceSchemas["ezghcloud_lake_pipelines"] != nil {
			t.Errorf("pipeline list exposure with gate %q", gate)
		}
	}
}
