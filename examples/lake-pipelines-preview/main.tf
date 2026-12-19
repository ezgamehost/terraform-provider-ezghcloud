# Local preview only. Use a development build with EZGHCLOUD_LAKE_PIPELINES_PREVIEW=1.
terraform {
  required_providers {
    ezghcloud = {
      source = "tf.ezghcloud.com/ezgamehost/ezghcloud"
    }
  }
}

variable "project_id" {
  type        = string
  description = "Project containing the source, destination, bot, profile and Workflow app."
}

variable "definition_file" {
  type        = string
  default     = null
  description = "Path to a reviewed JSON definition. The example defaults to daily-sales.json."
}

variable "approved_plan_digest" {
  type        = string
  default     = null
  description = "Leave null for the first apply. Pin the digest from a separate review to activate."
}

locals {
  definition_file = coalesce(var.definition_file, "${path.module}/daily-sales.json")
}

resource "ezghcloud_lake_pipeline" "sales" {
  project_id        = var.project_id
  definition_file   = local.definition_file
  definition_sha256 = filesha256(local.definition_file)
}

data "ezghcloud_lake_pipeline_plan" "review" {
  project_id  = var.project_id
  pipeline_id = ezghcloud_lake_pipeline.sales.id

  # Read the updated draft even if its ID did not change.
  depends_on = [ezghcloud_lake_pipeline.sales]
}

resource "ezghcloud_lake_pipeline_activation" "approved" {
  count = var.approved_plan_digest == null ? 0 : 1

  project_id  = var.project_id
  pipeline_id = ezghcloud_lake_pipeline.sales.id
  plan_digest = var.approved_plan_digest
}

output "pipeline_id" {
  value = ezghcloud_lake_pipeline.sales.id
}

output "plan_digest" {
  value = data.ezghcloud_lake_pipeline_plan.review.plan_digest
}

output "review" {
  value = {
    definition_digest   = data.ezghcloud_lake_pipeline_plan.review.definition_digest
    run_as_bot_id       = data.ezghcloud_lake_pipeline_plan.review.run_as_bot_id
    ready               = data.ezghcloud_lake_pipeline_plan.review.ready
    compatible          = data.ezghcloud_lake_pipeline_plan.review.compatible
    issues              = data.ezghcloud_lake_pipeline_plan.review.issues
    permissions         = data.ezghcloud_lake_pipeline_plan.review.permissions
    added_permissions   = data.ezghcloud_lake_pipeline_plan.review.added_permissions
    removed_permissions = data.ezghcloud_lake_pipeline_plan.review.removed_permissions
    destinations        = data.ezghcloud_lake_pipeline_plan.review.destinations
    transfers           = data.ezghcloud_lake_pipeline_plan.review.transfers
    limits              = data.ezghcloud_lake_pipeline_plan.review.limits
    bootstrap           = data.ezghcloud_lake_pipeline_plan.review.bootstrap
    estimated_slices    = data.ezghcloud_lake_pipeline_plan.review.estimated_slices
    scan_bytes          = data.ezghcloud_lake_pipeline_plan.review.scan_bytes
    staged_bytes        = data.ezghcloud_lake_pipeline_plan.review.staged_bytes
    overlap             = data.ezghcloud_lake_pipeline_plan.review.overlap
  }
}

output "bounds" {
  sensitive = true
  value     = data.ezghcloud_lake_pipeline_plan.review.bounds
}

output "approved_version" {
  value = one(ezghcloud_lake_pipeline_activation.approved[*].version)
}
