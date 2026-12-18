resource "ezghcloud_lake_table_bucket" "example" {
  project_id = var.project_id
  name       = "events"
}

# To keep table files in an existing EZGH Object Storage bucket instead,
# set storage_mode = "customer" and bucket_id to its bkt_ identifier.
