package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

func pipelineSchema(t *testing.T) *tfprotov6.GetProviderSchemaResponse {
	t.Helper()
	srv := providerserver.NewProtocol6(New("test")())()
	out, err := srv.GetProviderSchema(t.Context(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(out.Diagnostics) > 0 {
		t.Fatalf("protocol schema: %v %v", err, out.Diagnostics)
	}
	return out
}

func TestLakeTableWriterFields(t *testing.T) {
	s := pipelineSchema(t)
	for _, table := range []*tfprotov6.Schema{s.ResourceSchemas["ezghcloud_lake_table"], s.DataSourceSchemas["ezghcloud_lake_table"]} {
		attrs := map[string]bool{}
		for _, a := range table.Block.Attributes {
			attrs[a.Name] = true
		}
		for _, key := range []string{"write_policy", "writer_pipeline_id", "writer_status", "writer_generation"} {
			if !attrs[key] {
				t.Errorf("table is missing %s", key)
			}
		}
	}
}

func checkPipelineResource(t *testing.T, name string, private ...string) {
	t.Helper()
	s := pipelineSchema(t)
	r, d := s.ResourceSchemas["ezghcloud_"+name], s.DataSourceSchemas["ezghcloud_"+name]
	if r == nil || d == nil {
		t.Fatalf("missing %s resource or lookup", name)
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

func TestLakePipelineConnectionSchema(t *testing.T) {
	checkPipelineResource(t, "lake_pipeline_connection", "selector", "start", "format", "required_fields", "options")
}

func TestLakePipelineDraftSchema(t *testing.T) {
	checkPipelineResource(t, "lake_pipeline", "definition", "definition_file")
}

func TestLakePipelineReviewSchema(t *testing.T) {
	s := pipelineSchema(t)
	for _, kind := range []string{"plan", "version", "run", "activation"} {
		name := "ezghcloud_lake_pipeline_" + kind
		r, d := s.ResourceSchemas[name], s.DataSourceSchemas[name]
		if (r != nil) != (kind == "activation") || (d != nil) != (kind != "activation") {
			t.Errorf("%s: unexpected resource or data source exposure", name)
		}
	}
	for _, kind := range []string{"run", "preview", "backfill", "rebootstrap", "adoption"} {
		if s.ResourceSchemas["ezghcloud_lake_pipeline_"+kind] != nil {
			t.Errorf("provider must never run %s on apply", kind)
		}
	}
}

func TestWarehouseExecutionProfileSchema(t *testing.T) {
	checkPipelineResource(t, "warehouse_execution_profile", "user", "secret_id", "secret_version", "secret_field", "connections", "objects")
}

func TestLakePipelineListSchema(t *testing.T) {
	s := pipelineSchema(t)
	if s.DataSourceSchemas["ezghcloud_lake_pipelines"] == nil || s.ResourceSchemas["ezghcloud_lake_pipelines"] != nil {
		t.Error("expected the pipeline list only as a data source")
	}
}
