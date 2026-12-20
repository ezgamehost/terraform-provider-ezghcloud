# Lake Pipelines

Use the provider from the EZGH registry. The main module saves a draft, reads its plan and supports a separate activation. The optional prerequisites module manages the source connection. Review the plan before enabling activation.

Run the example against local fixtures from the provider repository with Terraform and OpenTofu on PATH.

```sh
TF_ACC=1 TOFU_ACC=1 go test -count=1 ./internal/services/lake -run '^TestLakePipelineExample$'
```

The test builds the plugin, supplies a development override for `tf.ezghcloud.com/ezgamehost/ezghcloud` and uses loopback endpoints. It needs no registry initialization, cloud credentials or release.

## Review a definition

1. The optional `prerequisites` module demonstrates a scoped object connection, the orders and daily sales tables, and a Warehouse execution profile. It assumes an existing project, namespace, private versioned bucket, managed SQL user, pinned Secret and `shop` database connection. Grant transfer consent only if Warehouse administrators may access the staged data.
2. Use a reviewed copy of a JSON file. The IDs in the examples are illustrative. Substitute the relevant `definition_ids` outputs, bot, Workflow app and any other source or destination IDs in the copy. Point `definition_file` at that copy. The module uses `filesha256` to bind the file to the Terraform plan. Keep the same bytes available through apply.
3. Supply `project_id` and leave `approved_plan_digest` null. The first apply saves an inactive draft and requests its Lake plan. Check the bot, permissions, transfers, destinations, source bounds, limits, issue codes and progress compatibility. Optional bounds are sensitive. The file checksum, semantic definition digest and Lake plan digest serve different purposes.
4. After review, pin `approved_plan_digest` to that exact `plan_digest` as an input. Keep the approved value until the next explicit review. Do not wire the plan output directly to the activation. Activation requires `bots.pass` on the exact bot, `lake.pipelines.activate`, `lake.pipelines.readDefinition` and setup consent. It can enable scheduling. The provider never requests a run, preview, backfill, writer adoption or progress reset. Removing only the activation forgets the receipt and leaves the selected version in place.

The main example uses `daily-sales.json`. The other files illustrate object drops, Kafka and a database mirror. Each definition belongs to its own pipeline. Keep credentials and samples out of definitions. Inline `definition` retains SQL in state. Sensitive configuration and authorized diagnostics may also be retained in state, so protect plans, state and backups.

## Inspect existing pipelines

Use `data.ezghcloud_lake_pipelines` with a project ID and optional `engine` and `source` values, for example `warehouseSql` and `objectDrops`. Both filters apply locally across all pages. The list requires `lake.pipelines.list`. Use `data.ezghcloud_lake_pipeline`, `data.ezghcloud_lake_pipeline_version` and `data.ezghcloud_lake_pipeline_run` with `lake.pipelines.get` to inspect metadata, steps and checks. These lookups never request definitions or review samples.

## Import existing resources

Use slash-separated IDs. Omit the private creation scope when importing a Lake connection. A pipeline can be imported with only `project_id` for metadata management.

| Resource | Import ID |
| --- | --- |
| `ezghcloud_lake_table` | `org_…/prj_…/ltb_…` |
| `ezghcloud_lake_pipeline_connection` | `org_…/prj_…/lpc_…` |
| `ezghcloud_warehouse_execution_profile` | `org_…/prj_…/whs_…/wep_…` |
| `ezghcloud_lake_pipeline` | `org_…/prj_…/lpl_…` |
| `ezghcloud_lake_pipeline_activation` | `org_…/prj_…/lpl_…/1` |

For a pipeline that already has an active version, import its activation receipt before changing the digest. Rotate a profile by changing its pinned Secret reference. A new profile revision takes effect for a pipeline only after a separate reviewed activation. Increment `renewal_generation` by one only for an explicit renewal of an unchanged Lake connection.
