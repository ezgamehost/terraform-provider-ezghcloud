# Optional prerequisites. It creates no pipeline and launches no work.
terraform {
  required_providers {
    ezghcloud = {
      source  = "tf.ezghcloud.com/ezgamehost/ezghcloud"
      version = "~> 0.22.0"
    }
  }
}

variable "project_id" {
  type = string
}

variable "namespace_id" {
  type = string
}

variable "bucket_id" {
  type        = string
  description = "Private, versioned Object Storage bucket with the orders/inbox/ prefix."
}

variable "warehouse_id" {
  type        = string
  description = "Warehouse with a shop connection and managed SQL user."
}

variable "warehouse_user" {
  type      = string
  sensitive = true
}

variable "secret_id" {
  type        = string
  sensitive   = true
  description = "Secret ID for the managed SQL user."
}

variable "secret_version" {
  type      = number
  sensitive = true
}

variable "transfer_consent" {
  type        = bool
  description = "Allow staged imports visible to Warehouse administrators. Daily Sales requires this consent."
}

locals {
  order_fields = {
    order_id    = "long"
    event_no    = "long"
    customer_id = "long"
    placed_at   = "timestamptz"
    amount      = "decimal(18,2)"
    cancelled   = "boolean"
  }
}

resource "ezghcloud_lake_pipeline_connection" "drops" {
  project_id      = var.project_id
  name            = "order-drops"
  producer        = "objects"
  resource_id     = var.bucket_id
  selector        = "orders/inbox/"
  start           = "existingAndFuture"
  format          = "jsonLines"
  required_fields = local.order_fields
}

resource "ezghcloud_lake_table" "orders" {
  project_id       = var.project_id
  namespace_id     = var.namespace_id
  name             = "orders"
  partition_by_day = "placed_at"
  write_policy     = { mode = "append" }
  columns = [
    for name in ["order_id", "event_no", "customer_id", "placed_at", "amount", "cancelled"] :
    { name = name, type = local.order_fields[name], required = true }
  ]
}

resource "ezghcloud_lake_table" "daily_sales" {
  project_id       = var.project_id
  namespace_id     = var.namespace_id
  name             = "daily_sales"
  partition_by_day = "day_start"
  write_policy     = { mode = "replaceDays", day_column = "day_start" }
  columns = [
    { name = "day_start", type = "timestamptz", required = true },
    { name = "segment", type = "string", required = true },
    { name = "sales_usd", type = "decimal(38,2)", required = true },
  ]
}

resource "ezghcloud_warehouse_execution_profile" "sales" {
  project_id       = var.project_id
  warehouse_id     = var.warehouse_id
  name             = "daily_sales"
  user             = var.warehouse_user
  secret_id        = var.secret_id
  secret_version   = var.secret_version
  secret_field     = "password"
  connections      = [{ name = "shop", tables = ["customers"] }]
  objects          = []
  transfer_consent = var.transfer_consent
  staging_enabled  = var.transfer_consent
}

output "definition_ids" {
  value = {
    connection_id        = ezghcloud_lake_pipeline_connection.drops.id
    orders_table_id      = ezghcloud_lake_table.orders.id
    daily_sales_table_id = ezghcloud_lake_table.daily_sales.id
    warehouse_id         = var.warehouse_id
    execution_profile_id = ezghcloud_warehouse_execution_profile.sales.id
  }
}
