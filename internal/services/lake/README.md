# Lake catalog lifecycle

The base resource matrix follows the Lake API in us-west-1, checked against
the deployed OpenAPI document and handlers on 2026-12-18. The additional
Iceberg layouts below target the matching Lake service revision. The three IDs are
`tbk_`, `lns_` and `ltb_`. Each data source reads one object by project
and ID. Use the same prefixed project ID (`prj_`) in configuration and
in `organization_id/project_id/id` imports. This avoids replacing resources
when an identifier changes form.

| Object and field | Behavior |
| --- | --- |
| All resources, `name`, `project_id` | Replace. To protect important tables, use Terraform's `lifecycle { prevent_destroy = true }`. |
| Table bucket, `region`, `storage_mode`, `bucket_id` | Replace. Customer mode attaches a compatible, existing EZGH Object Storage bucket. Revocation surfaces in status. Terraform never restores access automatically. |
| Namespace, `table_bucket_id` | Replace. |
| Table, `namespace_id`, `partition_by_day`, `partition_by` | Replace. Day tables retain their original state shape. Use `partition_by` for year, month, hour or bucket transforms. Omit both settings for an unpartitioned table. |
| Table, `format_version` | Optional on creation, 2 or 3. The provider plans v3 on creation and replacement when omitted, and sends the chosen version explicitly. Omission preserves existing tables on updates. Import and refresh read the current format, including after an external Iceberg upgrade. A conflicting setting blocks the plan. Refresh before retrying changes if an upgrade races with apply. |
| Table, `columns` | Create in order, then append nullable columns in place. Refuse drops, renames, type changes, required additions and reordering. Preserve assigned field IDs, including gaps between top-level IDs for nested fields. |
| Table, `history_hours`, `target_file_size_mib` | Change in place. Omitted values keep the current settings. Lake starts at 24 hours and 128 MiB. |
| Table data source, `snapshot_id`, `metadata_revision`, `format_version` | Read only. Older table responses without a format version imply v2 on both the data source and resource. |
| Table bucket and table, `operation_timeout` | Local wait bound. The resource keeps the assigned ID and operation ID if the wait is interrupted. |

Nested columns and partitions other than day require the append policy.
Pipelines and Warehouse still require flat schemas. Upgrade the provider
before adding nested columns outside Terraform, then include the new
columns in the configuration to avoid planning an unsupported drop.

If a create completes and a subsequent maintenance or refresh call fails,
the provider keeps the resource and reports a warning. Run a new plan with
refresh enabled to read the current policy and retry changes in place.

Schema and maintenance updates each compare the live document against the
planned base and use its ETag. A conflict requires a fresh plan. Destroy
deletes managed tables and detaches individual customer tables. Customer
files remain in Object Storage. Save the handoff before deleting the table
bucket if you need to locate the final metadata from Lake later. Neither
deleting a namespace nor deleting a table bucket removes children.

Rows, SQL, results, file credentials and one-off operations such as export
stay outside state. Use the Lake CLI or API for those workflows.
