resource "ezghcloud_dns_private_zone" "corp" {
  project_id = var.owner_project_id
  domain     = "corp.internal"
  tags       = { team = "platform" }
}
