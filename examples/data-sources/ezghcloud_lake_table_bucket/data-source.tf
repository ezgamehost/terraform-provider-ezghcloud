data "ezghcloud_lake_table_bucket" "example" {
  project_id = var.project_id
  id         = var.table_bucket_id
}
