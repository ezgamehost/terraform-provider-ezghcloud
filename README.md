# Terraform Provider for EZGH Cloud

Manage EZGH Cloud infrastructure with Terraform.

Install the signed provider from the [EZGH registry](registry-worker/README.md).
For a new configuration, use the full source address shown below.

```hcl
terraform {
  required_providers {
    ezghcloud = {
      source  = "tf.ezghcloud.com/ezgamehost/ezghcloud"
      version = "~> 0.26.0"
    }
  }
}
```

Run `terraform init` or `tofu init` in the configuration directory. The
[database](examples/databases), [Lake](examples/lake), [Lake Pipelines](examples/lake-pipelines), [Warehouse](examples/warehouse),
and [private DNS](examples/private-dns) examples use this source.
Existing workspaces
should keep their current source address until any state migration is planned.
For local examples that use the shorthand `ezgamehost/ezghcloud`, use the
development override below. The shorthand resolves through the tool's default
registry.

The provider covers projects, VPCs, network gateways, NAT gateways, route tables, subnets, firewalls, SSH keys,
instances, volumes, databases with backups, branches, read replicas, connection pooling,
IAM users and query budgets, caches with their users, and file systems with their mount targets
and access points, Lake table buckets, namespaces and Iceberg tables, public and private DNS zones and record sets,
private zone shares and VPC associations,
Web Certificates domain authorizations and certificates, Kubernetes clusters with their node groups, add-ons, access entries and pod
identity associations, WAFs and their load balancer attachments, CDN distributions, plus IAM bots, groups, policies, memberships, policy
attachments, API keys, invitations, and federation configuration, with import and
lookup data sources where supported.

See the [provider design](docs/superpowers/specs/2026-11-01-terraform-provider-design.md).

## Private DNS

Provider v0.25.0 adds support for private DNS. The [example](examples/private-dns)
creates a zone, adds a record, shares the zone with a second project and
associates the recipient's VPC.
A private zone takes precedence over public answers for its domain, even for
missing names. Choose a narrow domain and populate the records before association.
Sharing and association do not grant network connectivity.

Manage the [zone](docs/resources/dns_private_zone.md),
[records](docs/resources/dns_private_record_set.md) and
[share](docs/resources/dns_private_zone_share.md) in the owner project. Manage the
[association](docs/resources/vpc_private_zone_association.md) in the VPC project.
For independent configurations, look up an [owned zone](docs/data-sources/dns_private_zone.md)
or a [shared zone](docs/data-sources/dns_shared_private_zone.md) by ID or domain.
Use the [network interface](docs/data-sources/network_interface.md) and
[load balancer](docs/data-sources/load_balancer.md) data sources to read their
private DNS names when available.

## Kubernetes Auto Mode

Starting with v0.24.0, you can add an [Auto Mode block](docs/resources/kubernetes_cluster.md)
when creating a cluster on a supported Kubernetes version in an eligible project.

Set `auto_mode.node_bot` to a worker Bot and give the cluster Bot permission to pass it.
A default limit of five includes three general slots, one large slot and a replacement slot.
Two general workers start immediately. Leave the public endpoint closed by default or set
`public_access_cidrs` to an explicit list of trusted addresses. Review the plan and charges
before applying. Keep the provider's node group resources separate from managed pools.

Use `auto_mode.pools` for node group IDs, scaling group IDs and bounds. Read
`auto_mode.current_version` for the running minor version. The resource's `version` is the
starting version while management is active. Change the worker limit or a minor upgrade
deferral in place. A concurrent change requires a fresh plan. The provider refuses a
rename or project change while Auto Mode manages the cluster.

Use a future instant for a new cluster's deferral. The provider applies it after the initial
policy is ready. On an existing cluster, an elapsed deadline stays in configuration even
after an upgrade clears the applied deferral. Increasing the worker limit then sends no
deferral. Only creation and changes to Auto Mode policy wait for the workers to be ready.
If a policy read or update fails after creation, the cluster stays in state.
Check `auto_mode.applied_defer_minor_until` and the policy ETag, refresh and review a new
plan to retry the change in place.

To return to Standard, unlink any Git delivery bindings and use
`ezgh kubernetes auto-mode release --cluster <cluster> --wait` to review and accept the
handoff. After the handoff, remove the block, set the cluster version to its current minor
and refresh the plan. Workers stay in your account and charges continue until you remove them.
Delete retained node groups before destroying the cluster.

## Kubernetes Sandbox profiles

Starting with v0.23.0, use [Sandbox profiles](docs/resources/kubernetes_sandbox_profile.md)
and [cluster scheduling](docs/resources/kubernetes_sandbox_scheduling.md) on eligible
Kubernetes 1.38 clusters. A Cluster profile covers current and future application namespaces.
Keep at least one node group for system workloads.

Create a paused profile first. Grant the cluster Bot `kubernetes.sandboxProfiles.launch` on
the new profile's `resource_name` and `network.subnets.get` on its subnet. Keep
`firewall.firewalls.attach` on the node firewall. Restrict the image pull Bot to repositories
workload authors may use. Apply `admission_enabled = true` to admit
new starts. A Namespace profile takes precedence over a Cluster profile even when paused or
full. Set `completed_pod_retention_seconds` explicitly. Retained Pods hold slots and incur
charges. Use zero to skip retention.

In OptIn mode, Pods request `schedulerName: ezgh-sandbox`. To switch to Default, enable a
Cluster profile, review the workload impact in a fresh plan and manage scheduling once per
cluster. Make scheduling depend on that profile so destruction restores OptIn first. Drain
the profile before removing or replacing it. Existing Pods keep their placement.

StatefulSets keep their placement across scheduling mode changes and scale-down to zero.
Sandbox Pods have temporary storage. Use node groups for DaemonSets and workloads that
require persistent volumes.

## Development

Requires Go 1.27.1 or newer. The provider uses HashiCorp's Terraform Plugin Framework
and plugin protocol 6. Tests exercise Terraform 1.17.1.

```sh
go build -o bin/terraform-provider-ezghcloud .
go test -race ./...
go vet ./...
```

Configure a Terraform CLI development override in a local CLI configuration file,
replacing the path with the absolute path to this checkout's `bin` directory:

```hcl
provider_installation {
  dev_overrides {
    "ezgamehost/ezghcloud" = "/absolute/path/to/terraform-provider-ezghcloud/bin"
  }
  direct {}
}
```

Set `TF_CLI_CONFIG_FILE` to that file. With a development override, run `terraform
validate`, `plan`, and `apply` directly; `terraform init` still tries to install a
published provider. See [provider configuration](docs/index.md),
[infrastructure examples](examples/compute), [network examples](examples/network),
[database examples](examples/databases), [Hosted Queues examples](examples/hosted-queues),
[Warehouse examples](examples/warehouse), [Lake examples](examples/lake) and [IAM examples](examples/iam).

```sh
export EZGHCLOUD_API_TOKEN='your-bearer-credential'
export EZGHCLOUD_ORGANIZATION_ID='your-organization-id'
```

Use API or bot keys for ordinary infrastructure management. Creating API keys
requires a user OAuth bearer credential and the required IAM permissions. The
provider accepts a user access token but does not log in or refresh OAuth tokens.

## State and resource ownership

API key tokens and instance user data are sensitive attributes, but Terraform state
still stores them. Protect your state backend and access to saved plans. SSH key
resources upload public keys; they do not generate private keys. Imported API keys
cannot recover their original token.

Firewall rules belong to the firewall resource as one complete collection. IAM
membership and policy attachment resources each manage a single relationship.
Instance launch topology changes require replacement. Independently managed volumes
remain independent when attached to an instance. See the generated
[resource references](docs/resources) for each schema and its import syntax.

API responses have both UUID identifiers and prefixed identifiers. IAM and project
resources expose the API's ID plus a separate `slug`; compute, storage and network
resources expose their prefixed identifier. Use resource attribute references rather
than constructing or converting identifiers yourself.

### Lake

The [Lake example](examples/lake) creates a managed table bucket, namespace
and UTC day-partitioned Iceberg table. Set `bucket_id` to attach a compatible
existing EZGH Object Storage bucket instead. Choose the storage mode before
creating the table. Changing it requires replacement. Use a prefixed project
ID (`prj_`) in both the configuration and import command.

Lake creates Iceberg v2 tables by default. Starting with provider v0.26.0,
set `format_version = 3` on a new [table](docs/resources/lake_table.md) for
row lineage. Confirm your readers and writers support v3 first. Both table
formats support pipeline write policies. Keep `"formatVersion": 1` in the
pipeline definition.

Omit `format_version` to keep the current version on import or refresh.
Terraform reports the version on the resource and data source. To upgrade
an existing v2 table, make an explicit Iceberg `upgrade-format-version`
commit, then set `format_version = 3` and run a fresh plan. A replacement
creates a new table, which defaults to v2 if the setting is omitted.
The upgrade is permanent. A conflicting setting stops the plan without
replacing the table.

Append nullable columns at the end of `columns` and adjust maintenance in
place. Use the API or CLI for ingestion and queries. The provider keeps
table definitions in state and never fetches rows or file credentials.
If the provider warns about maintenance or refresh after creating a table,
run a fresh plan with refresh enabled to reconcile the table in place.

To query a Lake table from a warehouse in the same project and region,
set [`ezghcloud_warehouse_connection`](docs/resources/warehouse_connection.md)
to `type = "lake"`, `target_id = ezghcloud_lake_table.orders.id` and
`access = "read"`. Choose `readWrite` to let a publish pipeline append rows.
The [Warehouse example](examples/warehouse) accepts the Lake example's
`table_id` output as `lake_table_id`. Use a dedicated bot API key for automation.
Lake checks the granting credential and permissions on every use. If the credential
expires or is revoked, renew the connection before the next query or refresh.

Destroy deletes managed tables or detaches customer tables, leaving customer
files in place. To retain the metadata location for a customer table, destroy
the table first, save its handoff with `ezgh lake table-buckets handoffs <table-bucket-id>`, then
remove the remaining resources. Neither a namespace nor a table bucket can
be deleted while it contains children. See the [Lake lifecycle](internal/services/lake)
for import and replacement behavior.

### Lake Pipelines

Use the [pipeline example](examples/lake-pipelines) to save a draft from a
reviewed file and read its plan. The file digest detects changes between
plan and apply. Inline definitions can contain SQL and remain in state.
Keep credentials out of both forms.

To activate a version, review the exact plan, then pass the approved digest
as a separate input to [the activation resource](docs/resources/lake_pipeline_activation.md).
A schedule can start work once activated. Removing the activation from state
leaves the selected version in place. The provider can inspect an existing
run, but it never requests a run or a backfill on apply.

The [table resource](docs/resources/lake_table.md) defaults to append.
Choose a write policy when creating a derived table. Replacing a table with
a pipeline writer requires releasing that writer first. Pausing leaves the
writer assigned.

## Verification

```sh
# Includes real Terraform plan/apply/import/update/destroy against local API fixtures.
TF_ACC=1 go test -race -timeout 7m ./...

# Regenerate schema reference documentation; requires Terraform on PATH.
go tool tfplugindocs generate --provider-name ezghcloud
```

Default tests and acceptance fixtures create no real cloud resources. The live test, `TestLiveDatabaseLifecycle`,
passed against production on 2026-11-03 (create, resize 20 to 30 GiB, destroy; 244 s). Do not point fixture tests at a live endpoint.

On 2026-12-17, OpenTofu 1.13.2 installed the signed 0.19.0 release from the
EZGH registry and validated the database example. A separate check with the
same binary read a disposable branch and its pooled parent, created an IAM
user, updated and cleared its query budget, and removed the user. Each apply
left a clean plan.

## Releases

Push a `vMAJOR.MINOR.PATCH` tag or manually run the Release workflow with a version.
The workflow runs the full CI suite, builds Linux, macOS and Windows binaries for
amd64 and arm64, verifies signed checksums, and publishes a GitHub release. Manual
runs create the version tag from main after verification. Published versions are
immutable; prereleases do not replace the latest stable version.

Check Git tags and GitHub releases for version conflicts. Wait until the release is
public before requesting download metadata from the EZGH registry. An early request
can cache a 404 for the shared checksum file and block downloads for every platform
at that edge.

Repository signing secrets are configured. The public key is in
[keys/release-signing.asc](keys/release-signing.asc). The EZGH registry serves
signed GitHub releases. Public Terraform Registry onboarding
requires adding that key and registering the provider once; subsequent GitHub
releases are picked up by the Registry webhook. See [releasing](docs/releasing.md)
for release commands, verification, and onboarding. Private signing material is
kept outside the repository.

Licensed under [MPL-2.0](LICENSE).
