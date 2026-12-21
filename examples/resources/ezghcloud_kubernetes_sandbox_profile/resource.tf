# Apply once while paused. Grant the cluster Bot launch on the returned
# resource_name and network.subnets.get on the subnet before enabling admission.
# Keep firewall.firewalls.attach on the node firewall.
resource "ezghcloud_kubernetes_sandbox_profile" "example" {
  project_id                      = var.project_id
  cluster_id                      = var.cluster_id
  name                            = "transcode"
  scope                           = "Namespace"
  namespace                       = "media"
  match_labels                    = { workload = "transcode" }
  subnet_id                       = var.subnet_id
  image_pull_bot_id               = var.image_pull_bot_id
  max_pods                        = 4
  completed_pod_retention_seconds = 60
  admission_enabled               = false
}
