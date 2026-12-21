# Use an eligible subnet with a route through a Network Gateway. This cluster
# starts two workers and accepts kubectl connections from inside the VPC.
resource "ezghcloud_kubernetes_cluster" "prod" {
  project_id = "prj_2m9x0a7qpe4k"
  name       = "prod"
  version    = "1.38"
  subnet_id  = "sbn_2m9x0a7qpe4k"
  bot_id     = "bot_5t7y9u1i3oqa"

  auto_mode {
    node_bot     = "bot_3k9d0a1m2x7q"
    worker_limit = 5
  }
}

output "general_node_group" {
  value = ezghcloud_kubernetes_cluster.prod.auto_mode.pools["general"].node_group_id
}
