package lake_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ezgamehost/terraform-provider-ezghcloud/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

func previewFactories(t *testing.T) map[string]func() (tfprotov6.ProviderServer, error) {
	t.Helper()
	return map[string]func() (tfprotov6.ProviderServer, error){"ezghcloud": providerserver.NewProtocol6WithError(provider.New("test")())}
}

func TestAccLakeTableWritePolicy(t *testing.T) {
	t.Parallel()
	f, base := setup(t)
	f.writePolicy = object{"mode": "replaceDays", "dayColumn": "ts"}
	makePolicy := func(policy string) string {
		return strings.Replace(base, "history_hours = 72", "history_hours = 72\n  write_policy = { "+policy+" }", 1)
	}
	cfg := makePolicy(`mode = "replaceDays", day_column = "ts"`)
	empty := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: makePolicy(`mode = "merge", key = ["ts"]`), PlanOnly: true, ExpectError: regexp.MustCompile("unpartitioned")},
		{Config: strings.Replace(makePolicy(`mode = "merge", key = ["id"]`), `partition_by_day = "ts"`, "", 1), PlanOnly: true, ExpectError: regexp.MustCompile("distinct required")},
		{Config: makePolicy(`mode = "replaceDays", day_column = "id"`), PlanOnly: true, ExpectError: regexp.MustCompile("partition_by_day")},
		{Config: makePolicy(`mode = "replaceAll", day_column = "ts"`), PlanOnly: true, ExpectError: regexp.MustCompile("day_column")},
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "write_policy.mode", "replaceDays"),
			resource.TestCheckResourceAttr("data."+tableResource, "write_policy.day_column", "ts"),
			resource.TestCheckResourceAttr("data."+tableResource, "writer_status", "unmaintained"))},
		{Config: cfg, ResourceName: tableResource, ImportState: true, ImportStateId: org + "/" + project + "/" + tableID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: cfg, ConfigPlanChecks: empty},
		{Config: base, ConfigPlanChecks: empty},
		{Config: makePolicy(`mode = "append"`), PlanOnly: true, ExpectError: regexp.MustCompile("immutable")},
		{Config: strings.Replace(cfg, `name = "orders"`, `name = "different"`, 1), PlanOnly: true, PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			o := f.objects[table]
			o["writerStatus"], o["writerPipelineId"], o["writerGeneration"] = "managed", "lpl_777777777777", 3
		}, ExpectError: regexp.MustCompile("writer")},
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "writer_pipeline_id", "lpl_777777777777"),
			resource.TestCheckResourceAttr("data."+tableResource, "writer_generation", "3"))},
		{Config: cfg, PreConfig: func() {
			f.Lock()
			defer f.Unlock()
			o := f.objects[table]
			o["writerStatus"], o["writerPipelineId"] = "unmaintained", nil
		}, ConfigPlanChecks: empty},
	}})
}

func TestAccLakeMergeTable(t *testing.T) {
	t.Parallel()
	f, base := setup(t)
	f.writePolicy = object{"mode": "merge", "key": []any{"id"}}
	f.formatVersion = 3
	cfg := strings.Replace(base, `{ name = "id", type = "long" }`, `{ name = "id", type = "long", required = true }`, 1)
	cfg = strings.Replace(cfg, `partition_by_day = "ts"`, `write_policy = {mode = "merge", key = ["id"]}`, 1)
	cfg = strings.Replace(cfg, `name = "orders"`, `name = "unpartitioned"`, 1)
	v3 := strings.Replace(cfg, "history_hours = 72", "history_hours = 72\n  format_version = 3", 1)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: v3, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "write_policy.key.0", "id"),
			resource.TestCheckResourceAttr(tableResource, "format_version", "3"),
			resource.TestCheckResourceAttr("data."+tableResource, "format_version", "3"))},
		{Config: v3, ResourceName: tableResource, ImportState: true, ImportStateId: org + "/" + project + "/" + tableID, ImportStateVerify: true, ImportStateVerifyIgnore: []string{"operation_id"}},
		{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
}

func TestAccLakePolicyLegacyAppend(t *testing.T) {
	t.Parallel()
	_, cfg := setup(t)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: previewFactories(t), Steps: []resource.TestStep{
		{Config: cfg, Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(tableResource, "write_policy.mode", "append"),
			resource.TestCheckResourceAttr("data."+tableResource, "writer_status", "open"))},
		{Config: cfg, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
	}})
}
