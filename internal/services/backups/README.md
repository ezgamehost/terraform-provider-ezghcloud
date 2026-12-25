# Backups lifecycle

The schemas were checked against backups-stack's OpenAPI at `6561433` on 2026-12-24, with a fake
server. They haven't run against the live API. They are served only with `EZGHCLOUD_PREVIEW_BACKUPS=1`.
Terraform IDs are the slug (`bkv_`, `bkp_`); import takes `organization_id/project_id/<ID>`.

Recovery points and restores are actions, so there is no resource for them: use the console, `ezgh backups` or the API.

| Resource / field | Behavior |
| --- | --- |
| Vault `project_id`, every `s3` field but the credentials, adding or removing `s3` | Replace the vault |
| Vault create with `s3` | The API tests the bucket first: `vault_unreachable` fails the apply and nothing is created |
| Vault `name`, `tags` | One `PATCH` in place |
| Vault `s3.secret_access_key` | Write-only: read from the configuration, never in the plan or state. Sent at create, and when `access_key_id` or `secret_access_key_version` changes. After an import, the first apply sends it when `secret_access_key_version` is set |
| Vault `minimum_retention_days` | Raised in place; lowering or removing it is an error at plan, and again at apply for a value unknown at plan |
| Vault destroy | The API refuses it while protection still keeps a recovery point or a plan uses the vault; the vault stays in state. Destroying a protected vault warns at plan. While the vault is still being created or deleted, the destroy waits for that operation and asks again |
| Vault `keep_data` | Only in the state, with `s3`: destroying the vault sends `keepData=true`, which leaves its objects in the bucket and also works for a vault that is `degraded` |
| Creating or changing a vault or a plan | Waits 130 s for an answer, because the API may take 120. A lost answer is sent again with the same `Idempotency-Key`; a change still unanswered is read back, and fails only if it isn't there. A new secret access key without a new `access_key_id` can't be read back, so it fails and the next apply sends it again |
| Plan `project_id`, `vault_id` | Replace the plan; its recovery points stay in the old vault |
| Plan other settings | One `PATCH` with what changed. Lowering `retention` warns at plan: existing recovery points expire sooner |
| Plan `expire_recovery_points` | Sent with a change and with the destroy. Without it the API refuses either with `recovery_points_expire` when recovery points would expire sooner, which includes destroying any plan with a good recovery point; nothing changes, and the plan stays in state |
| Plan `refusedChildren` | A warning when the plan is created or changed; not an attribute |
| Plan `status` | Read only. Terraform never pauses or resumes a plan |
