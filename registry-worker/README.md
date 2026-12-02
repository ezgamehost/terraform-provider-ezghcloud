# EZGH Cloud Terraform / OpenTofu Provider Registry Worker

Cloudflare Worker serving the [Provider Registry Protocol v1](https://opentofu.org/docs/internals/provider-registry-protocol/) at `https://tf.ezghcloud.com` for `tf.ezghcloud.com/ezgamehost/ezghcloud`, backed directly by `ezgamehost/terraform-provider-ezghcloud` GitHub Releases.

## Endpoints

- `GET /.well-known/terraform.json` — service discovery (`{"providers.v1": "/v1/providers/"}`)
- `GET /v1/providers/ezgamehost/ezghcloud/versions` — lists published non-draft GitHub releases, platforms, and protocol versions (cached 5 minutes in `caches.default`)
- `GET /v1/providers/ezgamehost/ezghcloud/:version/download/:os/:arch` — resolves the exact `shasum` from `SHA256SUMS` and returns release download URLs and the signing key from [`../keys/release-signing.asc`](../keys/release-signing.asc) (cached 24 hours in `caches.default`)
- `GET /health` — health check

## Usage

```hcl
terraform {
  required_providers {
    ezghcloud = {
      source  = "tf.ezghcloud.com/ezgamehost/ezghcloud"
      version = "~> 0.15.0"
    }
  }
}
```

## Development & deployment

```sh
bun install
bun run types
bun run typecheck
bun test
bun run deploy
```
