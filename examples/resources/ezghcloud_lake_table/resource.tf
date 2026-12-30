resource "ezghcloud_lake_table" "example" {
  project_id   = var.project_id
  namespace_id = ezghcloud_lake_namespace.example.id
  name         = "orders"
  # format_version = 3 # Enable row lineage if your project and clients support v3.

  columns = [
    { name = "event_time", type = "timestamptz", required = true },
    { name = "event_id", type = "string", required = true },
    { name = "amount", type = "decimal(12,2)" },
  ]

  partition_by_day = "event_time"
  history_hours    = 72
}
