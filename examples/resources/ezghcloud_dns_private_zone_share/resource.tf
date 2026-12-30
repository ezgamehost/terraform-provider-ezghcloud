resource "ezghcloud_dns_private_zone_share" "app" {
  project_id           = var.owner_project_id
  zone_id              = ezghcloud_dns_private_zone.corp.id
  recipient_project_id = var.app_project_id
}
