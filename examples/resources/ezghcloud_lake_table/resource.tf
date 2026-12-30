resource "ezghcloud_lake_table" "example" {
  project_id   = var.project_id
  namespace_id = ezghcloud_lake_namespace.example.id
  name         = "orders"
  # New tables default to v3. Uncomment before creation for writers that require v2.
  # format_version = 2

  columns = [
    { name = "event_time", type = "timestamptz", required = true },
    { name = "event_id", type = "string", required = true },
    { name = "amount", type = "decimal(12,2)" },
  ]

  partition_by_day = "event_time"
  history_hours    = 72
}
