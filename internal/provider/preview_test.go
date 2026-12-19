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
