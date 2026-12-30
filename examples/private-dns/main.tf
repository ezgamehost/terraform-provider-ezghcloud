terraform {
  required_providers {
    ezghcloud = {
      source  = "tf.ezghcloud.com/ezgamehost/ezghcloud"
      version = "~> 0.25.0"
    }
  }
}

# Set EZGHCLOUD_API_TOKEN and EZGHCLOUD_ORGANIZATION_ID for both projects.
provider "ezghcloud" {}

variable "owner_project_id" {
  type        = string
  description = "Project creating the zone and records."
}

variable "app_project_id" {
  type        = string
  description = "Another project in the same organization, owning the VPC."
}

variable "vpc_id" {
  type        = string
  description = "Existing VPC for the application. This private zone takes precedence over public answers."
}

resource "ezghcloud_dns_private_zone" "corp" {
  project_id = var.owner_project_id
  domain     = "corp.internal"
  tags       = { team = "platform" }
}

resource "ezghcloud_dns_private_record_set" "orders" {
  project_id = var.owner_project_id
  zone_id    = ezghcloud_dns_private_zone.corp.id
  name       = "orders"
  type       = "A"
  ttl        = 60
  values     = ["10.40.1.18", "10.40.1.19"]
}

resource "ezghcloud_dns_private_zone_share" "app" {
  project_id           = var.owner_project_id
  zone_id              = ezghcloud_dns_private_zone.corp.id
  recipient_project_id = var.app_project_id
}

# Referencing the grant orders creation after sharing and removal before revocation.
resource "ezghcloud_vpc_private_zone_association" "app" {
  project_id      = var.app_project_id
  vpc_id          = var.vpc_id
  private_zone_id = ezghcloud_dns_private_zone_share.app.zone_id
  depends_on      = [ezghcloud_dns_private_record_set.orders]
}

output "applied_revision" {
  value = ezghcloud_vpc_private_zone_association.app.revision
}
