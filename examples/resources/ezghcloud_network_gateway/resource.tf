# Attach a network gateway to a VPC and send default internet traffic to it from a public subnet's route table.
resource "ezghcloud_network_gateway" "example" {
  project_id  = ezghcloud_project.example.id
  name        = "main"
  description = "Internet path for the application VPC"
  vpc_id      = ezghcloud_vpc.example.id
}

resource "ezghcloud_route_table" "public" {
  project_id = ezghcloud_project.example.id
  vpc_id     = ezghcloud_vpc.example.id
  name       = "public"

  routes = [
    {
      destination = "0.0.0.0/0"
      target_type = "networkGateway"
      target_id   = ezghcloud_network_gateway.example.id
    },
    {
      destination = "::/0"
      target_type = "networkGateway"
      target_id   = ezghcloud_network_gateway.example.id
    },
  ]
}
