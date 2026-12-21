# Grant the cluster Bot launch on this profile and network.subnets.get on
# its subnet before setting admission_enabled to true.
# Keep firewall.firewalls.attach on the node firewall.
resource "ezghcloud_kubernetes_sandbox_profile" "cluster" {
  project_id                      = var.project_id
  cluster_id                      = var.cluster_id
  name                            = "applications"
  scope                           = "Cluster"
  subnet_id                       = var.subnet_id
  image_pull_bot_id               = var.image_pull_bot_id
  max_pods                        = 4
  completed_pod_retention_seconds = 0
  admission_enabled               = false
}

# Keep OptIn until admission is enabled. Review the workload impact before
# changing mode to Default in a separate apply.
resource "ezghcloud_kubernetes_sandbox_scheduling" "example" {
  project_id = var.project_id
  cluster_id = var.cluster_id
  mode       = "OptIn"

  # Restore OptIn before destroying the Cluster profile.
  depends_on = [ezghcloud_kubernetes_sandbox_profile.cluster]
}
