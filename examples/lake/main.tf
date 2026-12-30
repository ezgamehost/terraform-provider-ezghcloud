terraform {
  required_providers {
    ezghcloud = {
      source  = "tf.ezghcloud.com/ezgamehost/ezghcloud"
      version = "~> 0.27.0"
    }
  }
}

# Supply EZGHCLOUD_API_TOKEN and EZGHCLOUD_ORGANIZATION_ID in the environment.
provider "ezghcloud" {}

variable "project_id" {
  type        = string
  description = "Existing project ID."
}

variable "bucket_id" {
  type        = string
  default     = null
  description = "Existing compatible EZGH Object Storage bucket ID for customer storage. Leave unset for managed storage."
}

resource "ezghcloud_lake_table_bucket" "events" {
  project_id   = var.project_id
  name         = "events"
  region       = "us-west-1"
  storage_mode = var.bucket_id == null ? "managed" : "customer"
  bucket_id    = var.bucket_id
}

resource "ezghcloud_lake_namespace" "app" {
  project_id      = var.project_id
  table_bucket_id = ezghcloud_lake_table_bucket.events.id
  name            = "app"
}

resource "ezghcloud_lake_table" "orders" {
  project_id   = var.project_id
  namespace_id = ezghcloud_lake_namespace.app.id
  name         = "orders"

  # New tables default to v3. Uncomment before creation for writers that require v2.
  # format_version = 2

  columns = [
    { name = "event_id", type = "string", required = true },
    { name = "event_time", type = "timestamptz", required = true },
    { name = "amount", type = "decimal(12,2)" },
  ]

  partition_by_day     = "event_time"
  history_hours        = 72
  target_file_size_mib = 128
}

output "table_bucket_id" {
  value = ezghcloud_lake_table_bucket.events.id
}

output "namespace_id" {
  value = ezghcloud_lake_namespace.app.id
}

output "table_id" {
  value = ezghcloud_lake_table.orders.id
}
