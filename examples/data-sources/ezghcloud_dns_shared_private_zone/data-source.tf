data "ezghcloud_dns_shared_private_zone" "corp" {
  project_id = var.app_project_id
  id         = var.private_zone_id
}
