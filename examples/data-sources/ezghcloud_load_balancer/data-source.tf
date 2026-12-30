data "ezghcloud_load_balancer" "internal" {
  project_id = var.app_project_id
  id         = var.load_balancer_id
}

output "load_balancer_dns" {
  value = data.ezghcloud_load_balancer.internal.private_dns_name
}
