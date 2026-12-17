# Databases lifecycle

Responses carry a UUID `id` and a prefixed `slug`; Terraform IDs are the slug (`dbi_`,
`dbb_`, `dbr_`). Each create answers `202` with an operation whose `target.resourceName` ends in the slug, so
the identity and operation ID are saved before waiting, and a failed operation leaves a refreshable
resource in state.

| Resource / field | Behavior |
| --- | --- |
| Database `project_id`, `engine`, `subnet_id`, `storage_volume_type` | Refused at plan, an unknown value too (a replaced subnet or project): nothing replaces a database, since a replacement destroys its data and restorable range. The error says to create a new database and move the data, or restore into a new one |
| Database `source_*` | Set once at create, never a replacement: removing a restore's source must never destroy the database. A later change or removal is saved to state only, with a plan warning |
| Database `branch_database_id`, `branch_mode` | Create a separate database from a parent. Returned by reads and import. Changing ancestry or mode is refused at plan. No implicit replacement |
| Database `branch_time`, `branch_expires_in_seconds`, `branch_masks` | Create-only inputs. Changing the point, deadline or masks is refused. Import omits these private inputs. Selectors and methods are sensitive in plans and retained in Terraform state |
| Database `branch_source_time`, `branch_expires_at` | Computed immutable lineage, null on earlier APIs. An expired database will be recreated on the next apply while still declared |
| Database `pooling_enabled` | PostgreSQL only. Opt in on create, change via PATCH. Omitted configuration preserves a remotely enabled pool. Set `false` to disable it |
| Database `pooled_endpoint_hostname`, `pooled_endpoint_port`, `reader_endpoint_hostname`, `reader_endpoint_port` | Computed from the published endpoints. Null while unavailable or on an older service |
| Database `engine_version` | Refused at plan: a replacement would destroy data. Major upgrades go through a blue/green deployment; its switchover keeps the `dbi_`, name and endpoint, so set the new version after it and nothing is replaced |
| Database `storage_size_gib` | Grows in place. A floor: a value below the database's size (it may have grown automatically) is a plan warning and no change, with or without `storage_max_size_gib` |
| Database `storage_max_size_gib` | Optional; grows storage automatically up to it. Removing it sends `maxSizeGiB: null`, which turns automatic growth off |
| Database `instance_type` | Changes in place, with a plan warning that a blue/green switchover to a new instance type wants the config set to it, not a resize back |
| Database `description` | `""` reads back as `""` (the API shows it as null) |
| Database `name`, `description`, `tags`, `instance_type`, `storage_iops`, `storage_throughput_mbps`, `allowed_source_cidrs`, backup and maintenance windows, `backup_retention_days`, `parameters`, `log_exports`, `deletion_protection` | One `PATCH` in place, sending only what changed beyond the row fields |
| Database `parameters` | Only configured keys are read back, so a default the API adds isn't drift; import reads none. The API takes the whole set, so an update sends the current set with the keys removed from config dropped and the configured ones laid over: keys Terraform never managed survive |
| Database `deletion_protection` | Destroy is refused while true |
| Database `final_backup_on_destroy` | Provider only, default `true`: destroy sends `finalBackup` |
| Database `admin_secret_id` | The Secret holding the admin credentials. State never holds the password |
| Backup `project_id`, `database_id` | Refused at plan, an unknown value too: a replacement would delete the backup, which outlives its database. So `-replace` or a taint of a database a backup names by attribute is refused; a backup that names a literal `dbi_` is kept |
| Read replica `project_id`, `database_id`, `region` | Refuse changes, including source replacement. Import as `organization_id/project_id/dbr_…` |
| Read replica `name`, `instance_type`, `dedicated`, `max_lag_bytes`, `tags` | Update only the changed fields. Lag and endpoints are read from the service and can be null while unhealthy |
| Read replica `status` | A failed replica gets an in-place rebuild on the next apply even with unchanged configuration. A degraded reader can recover without an update |
| Read replica promotion | Explicit CLI or console action. Remove the replica from configuration after promotion and import its new database. Leaving the old declaration in place recreates a reader on the next apply |
| Backup destroy | `DELETE` answers with the backup deleting; it has left the project's lists |

| Logical database and user `project_id`, `database_id`, `name`; user `logical_database` | Replace the object. Replacing a logical database drops its data |
| User `authentication` | Use `password` (default) or `iam`. A different authentication method needs a new user. IAM logins require a managed logical database and the `readOnly` or `readWrite` preset. |
| User `preset` | One `PATCH` in place. A grant change ends active IAM sessions. |
| User `query_budget_mode`, `statement_timeout_ms`, `max_connections` | Use `observe` or `enforce` with at least one limit. A change replaces the budget. Removing all three clears it. New PostgreSQL and MariaDB sessions can override the timeout default. Percona Server only observes duration. Connection limits apply per server, including idle pooled backends. |
| User `pool_size`, `max_pool_clients` | Set either or both for a PostgreSQL password user. The first sets backends per logical database and the second caps clients across the login. Removing both restores defaults. |
| User `secret_id` | Null for IAM. For password users this is the Secret holding `username`, `password`, `host`, `port`, `database`, `engine` and `uri`. State never holds the password, and no attribute is sensitive |
| Logical database and user `status` `missing` | Absent from the engine's latest report (dropped in SQL). The plan shows `status` going to `available`, an in-place update: a password user rotates its password, an IAM user reapplies its preset and a logical database is created again. Right after an operation succeeds, `missing` reads as `available`, since the report can trail it |
| Logical database and user `failure_code`, `failure_message` | The API's `failure`: why a create failed, or why the engine refused a user's drop. Null otherwise. A grant change clears them on success. A policy change alone preserves prior credential failures |
| Logical database and user `status` `failed` | A create that failed (a name made in SQL meanwhile, say). The plan replaces it: the API deletes a failed row at once, and the create runs again, showing the API's refusal if there is one |
| Password user with `secret_id` null and a `failure_code` | A drop the engine refused (the user is a view's or routine's definer): it stays `available` with its preset and no Secret. The plan is an in-place update with `secret_id` unknown, which rotates it for a new Secret. A destroy retries the drop |
| Logical database and user read | A `404`, a row that's `deleting`, or a name made only in SQL removes it from state |
| Logical database and user import | `organization_id/project_id/dbi_…/name`. A name made in SQL is refused: only objects created through EZGH can be imported |

The database workflows branch adds IAM, pool settings and budgets to the existing
routes, request bodies (`LogicalDatabaseCreate`, `DatabaseUserCreate`, `DatabaseUserUpdate`; rotate
takes no body), the `LogicalDatabase` and `DatabaseUser` fields and their nullability. Every change returns `202` with an operation and `Location`. A create of a managed logical database that reads
`missing` is accepted and makes it again; refusals (`409 already_exists`, `user_failed`,
`database_busy`, `logical_database_not_available`, `quota_exceeded`, …) show the API's message.

API errors add databases-api's message and its extras (`restorableRanges`, `reasons`, `issues`); an
`access_denied` names only the permission, as elsewhere in the provider.

Taint and `-replace` (or `replace_triggered_by`) of a database are explicit and still replace it,
unless a backup names it by attribute. A create whose wait ends (timeout or interrupt) while the
database is still `creating` is a warning, not an error, so it isn't tainted and destroyed by the next
apply; refresh resumes the wait. A failed create is an error and is tainted.

`operation_timeout` defaults to `60m`. Refresh resumes a `creating` database or backup through its saved operation; a `deleting` database
stays in state until it's gone. A `404` is read as gone only after the project read
succeeds. Import IDs are `organization_id/project_id/dbi_…` or `…/dbb_…`; `source_*`, `operation_id`
and `parameters` can't be recovered on import.

Firewall rules take `peer_database_id` (`{"database": "dbi_…"}` on the wire), one peer of three.

`TestLiveDatabaseLifecycle` runs only with `TF_ACC=1` and `EZGH_PROFILE=dev`, plus
`EZGHCLOUD_API_TOKEN`, `EZGHCLOUD_ORGANIZATION_ID`, `EZGHCLOUD_TEST_PROJECT_ID` and
`EZGHCLOUD_TEST_SUBNET_ID`. It checks `ezgh --profile dev orgs list` lists the organization, then
creates one `gs-1.large` database, adds a logical database and a `readWrite` user, checks the user's
Secret exists (`ezgh --profile dev secrets read … --field username`), destroys everything with no
final backup, and checks the Secret is gone.
