# Private DNS lifecycle

The private zone API belongs to DNS. The VPC owner creates and removes associations through Network. Keep the project on each resource explicit so a configuration can use different owner and recipient projects. Use the provider's organization and check it on import and refresh.

| Resource | Inputs and replacement | Read-only state |
| --- | --- | --- |
| `dns_private_zone` | Replace on `project_id` or `domain`. Tags are set at creation. Refuse tag edits in place to avoid destroying records. | `id`, `organization_id`, `resource_name`, `record_set_count`, `status`, `revision` and `delivery_status`. |
| `dns_private_record_set` | Replace on `project_id`, `zone_id`, `name` or `type`. Update `ttl` and `values` together. Default TTL is 60 seconds, valid range 5–86400. | `id` is `zone_id/name/TYPE`. State holds only the managed set. |
| `dns_private_zone_share` | Replace on `project_id`, `zone_id` or `recipient_project_id`. Revocation withdraws that recipient's associations. | `id` is `zone_id/recipient_project_id`. Read `status` and `created_at` from the owner’s shares. |
| `vpc_private_zone_association` | Replace on `project_id`, `vpc_id` or `private_zone_id`. The selected project owns the VPC. | Save `id` and `operation_id` before waiting. Read `domain`, `region`, `resource_name`, `status` and applied `revision` from Network. |

All four import IDs start with `organization_id/project_id/` followed by the resource ID above. A 404 alone cannot establish absence. If a zone's records or shares return 404, verify that the owner project's private zone list no longer includes the zone. If a VPC's association list returns 404, verify that the VPC project no longer lists that VPC. Preserve state on inaccessible, malformed or incomplete lists. Do not search other projects.

For records, read the current set and strong ETag before each change, requesting 100 sets per page. Check that the planned prior set still matches the server and refuse to adopt an existing set on create. A change sends only one upsert or delete and requires the same ETag. If a revision change invalidates the cursor or the conditional write, restart the scan once and repeat the prior-state check. Never overwrite a competing edit to the same set.

Share withdrawal and association operations must complete on their originating API before Terraform reports success. Retry a transient DNS delete failure with the original idempotency key. A later destroy can resume an active share withdrawal using the operation ID from the conflict response. Verify the operation type and zone before waiting.

The managed-name data sources use only each caller's requested interface or load balancer read. Absent and null names both mean unavailable. Neither resource names nor addresses are used to construct a DNS name.
