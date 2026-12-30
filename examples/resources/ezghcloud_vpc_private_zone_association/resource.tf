# Referencing the grant orders creation after sharing and removal before revocation.
resource "ezghcloud_vpc_private_zone_association" "app" {
  project_id      = var.app_project_id
  vpc_id          = var.vpc_id
  private_zone_id = ezghcloud_dns_private_zone_share.app.zone_id
  depends_on      = [ezghcloud_dns_private_record_set.orders]
}
