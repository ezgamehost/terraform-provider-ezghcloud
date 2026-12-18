data "ezghcloud_lake_table" "example" {
  project_id = var.project_id
  id         = var.table_id
}
