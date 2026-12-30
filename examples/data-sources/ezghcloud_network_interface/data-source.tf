data "ezghcloud_network_interface" "app" {
  project_id = var.app_project_id
  id         = var.interface_id
}

output "app_instance_dns" {
  value = data.ezghcloud_network_interface.app.instance_dns_name
}
