resource "ezghcloud_dns_private_record_set" "orders" {
  project_id = var.owner_project_id
  zone_id    = ezghcloud_dns_private_zone.corp.id
  name       = "orders"
  type       = "A"
  ttl        = 60
  values     = ["10.40.1.18", "10.40.1.19"]
}
