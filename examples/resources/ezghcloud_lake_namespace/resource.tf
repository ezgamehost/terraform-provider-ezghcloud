resource "ezghcloud_lake_namespace" "example" {
  project_id      = var.project_id
  table_bucket_id = ezghcloud_lake_table_bucket.example.id
  name            = "app"
}
