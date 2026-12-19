# Read the Lake table in the same project and region as the warehouse.
# Use readWrite if a publish pipeline also needs to append rows.
resource "ezghcloud_warehouse_connection" "orders" {
  project_id   = ezghcloud_project.example.id
  warehouse_id = ezghcloud_warehouse.example.id
  name         = "orders"
  type         = "lake"
  target_id    = ezghcloud_lake_table.orders.id
  access       = "read"
}

# SQL reads the bucket as s3(raw, filename = 'events/*.parquet').
resource "ezghcloud_warehouse_connection" "raw" {
  project_id   = ezghcloud_project.example.id
  warehouse_id = ezghcloud_warehouse.example.id
  name         = "raw"
  type         = "bucket"
  target_id    = "bkt_7hq2m0x9ka3c"
  access       = "read"
}

# A Kafka table engine reads topics starting clicks. as ENGINE = Kafka(clicks).
resource "ezghcloud_warehouse_connection" "clicks" {
  project_id   = ezghcloud_project.example.id
  warehouse_id = ezghcloud_warehouse.example.id
  name         = "clicks"
  type         = "kafka"
  target_id    = "hqc_4k2m9x0a7qpe"
  topic_prefix = "clicks."
}
