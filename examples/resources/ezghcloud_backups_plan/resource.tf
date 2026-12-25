# Every volume tagged env=production, each night: 30 days of backups and 12 monthly ones.
resource "ezghcloud_backups_plan" "example" {
  project_id     = ezghcloud_project.example.id
  name           = "nightly"
  vault_id       = ezghcloud_backups_vault.example.id
  resource_types = ["blockstore.volume"]
  resource_tags  = { env = "production" }
  schedule       = { cron = "0 3 * * *", time_zone = "America/Los_Angeles" }
  retention      = { days = 30, months = 12 }
}
