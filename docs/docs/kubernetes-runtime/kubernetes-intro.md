# Kubernetes Runtimes

A Kubernetes Runtime represents a distinct Kubernetes cluster used as a
runtime environment for workloads.  You can deploy and utilize as many
Kubernetes Runtimes as your needs require.  Workloads that target a
Kubernetes Runtime are defined with Kubernetes resource manifests.

For more information about Kubernetes, see the official [Kubernetes
docs](https://kubernetes.io/docs/home/).

## Machine Runtimes

Threeport also supports Machine Runtimes for SSH-reachable hosts that sit
outside Kubernetes (VMs, bare-metal servers, edge devices).  See the
[Machine Runtimes introduction](../machine/machine-intro.md) for the
runtime model and the [Machine Workloads
introduction](../machine/machine-workload-intro.md) for the
create/update/delete script model used to manage workloads on those hosts.

## Alternative Runtimes

Kubernetes and Machine Runtimes are the runtimes built into threeport
today.  The runtime model is extensible.  New runtime types can be added
via the [threeport SDK](https://github.com/threeport/threeport/tree/main/pkg/sdk)
by defining the API types and the controller that reconciles them.

## Kubernetes Runtime Definition

The definition allows you to specify which infrastructure provider to use.
EKS on AWS, OKE on OCI and GKE on GCP are supported, as well as kind for
local development.  A Threeport control plane on OCI is not production ready,
because its database isn't backed up.  See [Install Threeport on
OCI](../install/install-threeport-oci.md).  You can also specify the node
sizes and profiles.
Currently, you can reference the [source
code](https://github.com/threeport/threeport/blob/main/pkg/mapping/v0/node.go)
to see which NodeSize and NodeProfile values are available and what machine
type each one translates to on every supported cloud provider.  All Kubernetes
Runtimes use cluster autoscaling and you can specify the maximum number of
nodes to allow in the cluster.

### High Availability and Node Counts

`HighAvailability` decides how many zones a cluster runs in:

| Provider | `HighAvailability: true` | `HighAvailability: false` |
|---|---|---|
| EKS | nodes in 3 zones | nodes in 2 zones |
| GKE | a regional cluster: its control plane replicated across the region's zones, and its nodes in 3 of them | a zonal cluster: a single control plane replica, and its nodes in one zone |

On GKE the zones are the region's first, by name, that are up. A cluster stays
in the zones it was created in, since moving it to others replaces it.

`NodeMaximum` limits the number of nodes in the whole cluster, across all its
zones, on both EKS and GKE. It is 60 when a definition doesn't set it. It was
250 before, and a definition created then keeps its own. It must be at least
2, the number of nodes a cluster starts with, and at least 3 for a highly
available GKE cluster, whose zones need a node each.

`NodeMaximum` must also fit the cluster's network (see [Network
Capacity](#network-capacity)). A definition whose maximum doesn't is
refused, with how many nodes the network holds.

GKE creates a node pool's initial nodes in each of its zones, so the initial
count is divided across the zones and rounded up: a highly available GKE
cluster starts with one node in each of its three zones. A GKE definition
whose initial count, rounded up that way, is more than its maximum is
refused.

On EKS and GKE, `NodeSize`, `NodeProfile` and `NodeMaximum` are copied into the
EKS or GKE definition when it's created, and can't be changed on the
kubernetes runtime definition afterwards. Change the node group's sizes on the
EKS or GKE definition instead.

Set them, with `NodeSize` and `NodeProfile`, in a config file:

```yaml
KubernetesRuntimeDefinition:
  Name: production
  InfraProvider: gke
  HighAvailability: true
  NodeSize: Large
  NodeProfile: Balanced
  NodeMaximum: 30
```

### Kubernetes Version

On EKS, GKE and OKE, `KubernetesVersion` sets the Kubernetes minor version the
clusters are created on, such as `1.36`. The supported versions are `1.35` and
`1.36`, and `1.36` is the default. Each is offered by all three providers: in
standard support on EKS, in GKE's `REGULAR` and `STABLE` release channels, and
as a production release on OKE.

- **EKS** creates the cluster and its node group on that version. Its
  `vpc-cni`, `coredns` and `kube-proxy` run as EKS add-ons, on the versions EKS
  gives for it, rather than the copies EKS installs with a cluster, which
  nothing upgrades. The cluster autoscaler's release matches it.
- **GKE** creates the control plane on the release its channel offers for that
  version, and the nodes on the control plane's. GKE upgrades both past it on
  its own.
- **OKE** creates the cluster and its nodes on the newest release of that
  version that OKE offers and has a worker node image for the node shape.

The version is recorded on the EKS, GKE or OKE definition. A kind cluster's
version comes with its node image, so it takes none.

`tptctl up` sets the version of the cluster it creates with
`--kubernetes-version`.

### Nodes

- **GKE** nodes boot from a 100 GB `pd-balanced` (SSD backed) disk.
- **EKS** nodes are created from a launch template that requires IMDSv2
  session tokens and limits the instance metadata service's responses to one
  network hop, so a pod can't reach it and take the node role's credentials.
  The add-ons that call AWS each run as an IAM role of their own through IRSA:
  the VPC CNI plugin (`aws-node`), the EBS CSI driver, the cluster autoscaler,
  external-dns, cert-manager and external-secrets. The VPC CNI plugin's policy,
  `AmazonEKS_CNI_Policy`, is moved off the node role once its pods run as
  their own role.

These apply to clusters created from this release on. A node pool or node
group that already exists keeps its boot disk and runs without a launch
template, since changing either would replace it or recreate its nodes. A
GKE definition can ask for another boot disk, as the next section describes.

### GKE Encryption and Boot Settings

A `GcpGkeKubernetesRuntime` definition can set how its clusters encrypt
Secrets and boot their nodes. Each field is optional, and a field left out
leaves the cluster as Threeport creates it:

| Field | What it sets | Left out |
|---|---|---|
| `SecretsEncryptionKey` | The Cloud KMS key Secrets are encrypted with in the cluster's database | A key Google manages |
| `BootDiskType` | The nodes' boot disk: `pd-standard`, `pd-balanced` or `pd-ssd` | `pd-balanced`, or the disk an existing node pool has |
| `BootDiskSizeGb` | The boot disk's size, from 10 to 65536 GB | 100, or the disk an existing node pool has |
| `BootDiskKmsKey` | The Cloud KMS key the boot disks are encrypted with | A key Google manages |
| `SecureBoot` | Whether the nodes boot only software signed by a trusted key | Off |
| `IntranodeVisibility` | Whether traffic between pods on one node goes through the cluster's network, where flow logs, firewall rules and Network Policies see it | Off |
| `PrivateApi` | Whether the Kubernetes API has no public IP endpoint | What the runtime was created with |
| `AllowedCidrs` | The IPv4 CIDR blocks allowed to reach the Kubernetes API: the public endpoint's, or with `PrivateApi` the internal endpoint's | What the runtime was created with |

A key is given as its full resource name,
`projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY`, in the
cluster's region. Threeport creates neither the key nor its key ring, and the
project's service agents need `roles/cloudkms.cryptoKeyEncrypterDecrypter` on
it: the GKE service agent,
`service-PROJECT_NUMBER@container-engine-robot.iam.gserviceaccount.com`, for
`SecretsEncryptionKey`, and the Compute Engine service agent,
`service-PROJECT_NUMBER@compute-system.iam.gserviceaccount.com`, for
`BootDiskKmsKey`. GKE encrypts only a `pd-standard` or `pd-ssd` boot disk with
a key of yours, so a definition with `BootDiskKmsKey` and a `BootDiskType` of
`pd-balanced`, or none, is refused.

Changing a field on a definition with clusters applies it to them, on the
version they run, without creating new clusters. A field left out of an
update keeps what the clusters run, so a later version upgrade doesn't turn
off a boot disk key or Secure Boot; set `SecureBoot` or
`IntranodeVisibility` to `false`, or `BootDiskKmsKey` to `""`, to turn one
off. For the same reason, an update that leaves out `BootDiskKmsKey` can't
move to a `pd-balanced` disk while a cluster runs a boot disk key:

| Change | What happens to each cluster |
|---|---|
| `SecretsEncryptionKey` | GKE restarts the control plane and encrypts the Secrets with the key. A zonal cluster's Kubernetes API is unavailable while it restarts. The nodes stay. The key can be changed to another one, but not cleared once set. |
| `BootDiskType` or `BootDiskSizeGb` | GKE moves the node pool's nodes onto new disks, one node at a time. |
| `BootDiskKmsKey` or `SecureBoot` | A node pool can't change either, so a new node pool is created, and the old one is removed once it is up, its pods moving to the new one. While `DeletionProtection` is set this is refused: set it to `false`, in the same update or before it. |
| `IntranodeVisibility` | GKE turns it on or off for the cluster, and recreates the nodes. |
| `PrivateApi` or `AllowedCidrs` | GKE turns the public IP endpoint off or on, and updates the blocks that may reach the Kubernetes API, on the same cluster. The Kubernetes API is briefly unavailable to clients that use the old address. A private cluster is reached through its DNS endpoint, which Google authorizes with IAM, so the control plane's controllers are granted `container.clusters.connect` on the project before the endpoint is turned off. Threeport updates the runtime instance's `APIEndpoint` to the DNS endpoint, or back to the IP endpoint. |

To make a running cluster's Kubernetes API private and let a VPN's network
reach it, replace the definition with `PrivateApi` and `AllowedCidrs` set:

```yaml
GcpGkeKubernetesRuntimeDefinition:
  Name: <definition>
  ZoneCount: 3
  DefaultNodeGroupInstanceType: e2-standard-4
  DefaultNodeGroupInitialSize: 3
  DefaultNodeGroupMinimumSize: 3
  DefaultNodeGroupMaximumSize: 10
  PrivateApi: true
  AllowedCidrs:
    - 10.8.0.0/16
```

```bash
tptctl replace gcp-gke-kubernetes-runtime-definition --config definition.yaml --name <definition>
```

A config that leaves `PrivateApi` or `AllowedCidrs` out keeps what the
clusters run, and `AllowedCidrs: []` removes the blocks. The kubernetes
runtime definition records the values the runtime was created with and doesn't
change.

The controller applies the changes as it applies a version upgrade, and
records them on the GKE runtime instance: the settings the cluster runs are
in the instance's fields of the same names, and what the controller last did
is in `UpgradeStatus`. A change that would replace or delete anything other
than the node pool is refused, and isn't tried again until the definition is
updated. A failed one is tried again after 15 minutes.

### Deletion Protection

With `DeletionProtection: true`, the clusters of a definition on EKS, GKE or
OKE are protected from being deleted by mistake:

| Provider | Protected against deletion through |
|---|---|
| EKS | Threeport, Pulumi, and EKS itself: the AWS console, CLI and API refuse to delete the cluster. |
| GKE | Threeport and Pulumi. GKE has no deletion protection of its own, so the cluster can still be deleted in the Google Cloud console or with `gcloud`. |
| OKE | Threeport and Pulumi. OKE has no deletion protection of its own, so the cluster can still be deleted in the OCI console or with the OCI CLI. |

- Threeport refuses to delete a runtime instance whose cluster is protected,
  answering `409`, and `tptctl down` refuses to tear down a control plane
  whose cluster is protected. Neither deletes anything. `tptctl down
  --control-plane-only` leaves the cluster as it is, so it isn't refused.
- Pulumi protects the cluster and its node group or node pool, so a change
  that would destroy or replace them fails before it changes anything.
- `tptctl upgrade infrastructure` keeps the protection the control plane
  cluster's GKE definition records.

`tptctl up --tier production` protects the cluster it creates. Otherwise it
is off by default, so development clusters stay quick to tear down.

The kubernetes runtime definition asks for it when the clusters are created,
and it is copied into the EKS, GKE or OKE definition. That definition's
`DeletionProtection` is the one that counts afterwards: the kubernetes runtime
definition can't be changed once it exists.

To delete a protected cluster, turn its protection off on the EKS, GKE or OKE
definition first, here for EKS:

```bash
tptctl get aws-eks-kubernetes-runtime-definition --name <definition> -o yaml
```

Write the definition's fields to a config file, with `DeletionProtection:
false`:

```yaml
AwsEksKubernetesRuntimeDefinition:
  Name: <definition>
  ZoneCount: 3
  DefaultNodeGroupInstanceType: t3.xlarge
  DefaultNodeGroupInitialSize: 3
  DefaultNodeGroupMinimumSize: 3
  DefaultNodeGroupMaximumSize: 10
  DeletionProtection: false
```

Then replace the definition with it, and delete the runtime instance or run
`tptctl down`:

```bash
tptctl replace aws-eks-kubernetes-runtime-definition --config definition.yaml --name <definition>
```

Use `gcp-gke-kubernetes-runtime-definition` or
`oci-oke-kubernetes-runtime-definition` on GKE or OKE. A replace that leaves
`DeletionProtection` out keeps it as it is.

Turning protection off on a definition lets every runtime instance of it be
deleted. Threeport removes the cluster's protection just before it destroys
the cluster, without applying any other change to it.

A cluster is protected when it is created, so protection can't be turned on
for a definition that already has runtime instances: their clusters would
stay unprotected while the definition said otherwise. Create the clusters to
protect from a definition with `DeletionProtection: true`.

`tptctl down --infra-only` tears down a cluster whose control plane may no
longer be running. It checks `DeletionProtection` when the Threeport API
answers, and refuses when the API answers with an error. When the API can't
be reached, or doesn't answer within 30 seconds, it warns that it skipped the
check and tears the cluster down.

### Upgrades

Each provider upgrades a cluster on its own in some cases. Threeport sets
how:

- **GKE** enrolls the cluster in a release channel, `REGULAR` by default, and
  upgrades its control plane and nodes to that channel's releases within a
  weekly maintenance window, apart from an upgrade GKE can't defer. The window
  defaults to Saturday and Sunday from 04:00 to 12:00 UTC. A GKE definition
  sets them with `ReleaseChannel` (`REGULAR` or `STABLE`),
  `MaintenanceWindowDays` (such as `SA,SU`), `MaintenanceWindowStart` (a UTC
  time of day, such as `04:00`) and `MaintenanceWindowHours` (4 to 24). The
  cluster of a production control plane that `tptctl up` creates is on
  `STABLE`. They can't be changed once the definition exists.
- **EKS** upgrades the control plane to the next version when its version
  leaves standard support, rather than keeping it on extended support at a
  higher hourly charge. The node group isn't upgraded with it. An EKS
  definition can set `SupportType` to `EXTENDED` to keep its clusters on their
  version in extended support instead, such as to buy time before an upgrade,
  or to `STANDARD`, the default. It can't be changed once the definition
  exists, and a cluster created before Threeport set it keeps the support type
  EKS gave it.

### Upgrading a Cluster

On EKS and GKE, raising `KubernetesVersion` on an `AwsEksKubernetesRuntime` or
`GcpGkeKubernetesRuntime` definition upgrades its clusters to that version. Set
it in the config file and replace the definition, or update the definition
through the API. The new version must be a supported one, no older than the one
it replaces: a cluster can't be downgraded. The kubernetes runtime definition
keeps the version it was created with. OKE clusters can't be upgraded yet.

The controller upgrades each cluster one minor version at a time. Each step:

1. Reads the version the cluster runs from the provider, so an upgrade the
   provider made on its own is recognized, and a cluster newer than its
   definition isn't downgraded.
2. Refreshes the cluster's Pulumi stack against the provider.
3. Previews the upgrade, and refuses it, without changing anything, when it
   would replace or delete any of the cluster's resources.
4. Upgrades the cluster:
   - **EKS:** the control plane, then the node group, whose nodes EKS
     replaces one at a time, then the add-ons: `vpc-cni`, `coredns`,
     `kube-proxy` and `aws-ebs-csi-driver`, each to the version EKS gives for
     the new Kubernetes version. The cluster autoscaler is then updated to the
     release for the new version. A control plane EKS has already moved past
     the step's version, as it does when the version leaves standard support,
     keeps its version, as do the add-ons, and only the node group is
     upgraded.
   - **GKE:** the control plane, to its release channel's release of the
     version. GKE upgrades the nodes after it, within the maintenance window.

Progress and failures are on the EKS or GKE runtime instance: the version the
cluster runs in `KubernetesVersion`, and what the controller last did in
`UpgradeStatus`. A refused or failed upgrade is also recorded as a warning
event on the instance. A failed upgrade is tried again after 15 minutes. A
step that failed or was interrupted after the cluster reached its version,
such as one whose add-ons failed to update, is run again on that version to
finish its work before the upgrade is recorded as done. A
refused one isn't tried again until the definition asks for another version,
or `UpgradeRefused` is set back to `false` on the instance. A step run again
to finish an upgrade's work that is refused is recorded as failed as well,
so once `UpgradeRefused` is set back to `false` it runs again.
`UpgradeRequestedVersion` records the version each instance was last asked
for. A cluster Threeport didn't create, such as one `tptctl up
--control-plane-only` was installed on, isn't upgraded.

Reference:
[KubernetesRuntimeDefinition](https://pkg.go.dev/github.com/threeport/threeport/pkg/api/v0#KubernetesRuntimeDefinition)

### Audit Log

With `AuditLog: true`, a cluster records who did what through its Kubernetes
API. It is set when the clusters are created and can't be changed afterwards.
`tptctl up --tier production` turns it on for the control plane's cluster.

| Provider | What `AuditLog` does |
|---|---|
| EKS | The API server's audit log, with its API and authenticator logs, goes to CloudWatch Logs, in the log group `/aws/eks/<cluster>/cluster`. Threeport creates the group with the cluster, keeps the logs for 90 days, and deletes the group with the cluster. |
| GKE | Nothing: GKE always records the Kubernetes API's writes in Cloud Audit Logs, as Admin Activity audit logs. Reads, Data Access audit logs, are configured for the whole Google Cloud project, not per cluster. |
| OKE | Nothing: OKE offers no Kubernetes API server audit log. OCI's Audit service records calls to the OCI API, such as creating or deleting the cluster. |

An audit log can be large. CloudWatch Logs charges for each GB it ingests and
stores; see [CloudWatch pricing](https://aws.amazon.com/cloudwatch/pricing/).
Export the logs you need to keep for longer than 90 days, or past the
cluster's deletion.

On an account set up before audit logs, the role Threeport provisions EKS
clusters with needs the CloudWatch Logs permissions to create the log group.
Run `tptctl config aws-provider` for the account again to update the role.

### EKS Access Entries

A new EKS cluster authorizes IAM principals with access entries alone, with no
`aws-auth` ConfigMap. The IAM role Threeport creates the cluster and reaches it
as gets administrator access as an access entry EKS creates with the cluster,
so it shows among the cluster's access entries and can be revoked. A cluster
created before access entries keeps its configuration.

## KubernetesRuntimeInstance

This represents a deployed instance of a Kubernetes cluster.  You can specify
which location you would like to use.  Currently, you can reference the [source
code](https://github.com/threeport/threeport/blob/main/pkg/mapping/v0/location.go)
for the available Location values and which cloud provider regions they
correspond to.

### Network Ranges

Each EKS, GKE and OKE cluster gets its own network range, a `/16`, recorded on
its kubernetes runtime instance as `NetworkCidr`, so no two clusters of one
control plane overlap and their networks can be connected. The control plane
allocates the first free `/16` of its pool when the cluster is provisioned. A
range set on the instance when it's created is used instead: a `/16` or larger
that no other runtime has and no child control plane's pool holds, which
doesn't have to be in the pool. A range larger than a `/16` is reserved whole,
and the cluster's network is laid out in its first `/16`, since AWS and OCI
allow no larger VPC or VCN.

The pool is the control plane's `NetworkCidrPool`. By default it is
`10.16.0.0/16` through `10.255.0.0/16`, except `10.96.0.0/16` and
`10.244.0.0/16`, which OKE uses inside each cluster. No range may hold those,
`172.20.0.0/16`, where EKS services get addresses, or `172.16.0.0/28`, the GKE
control plane's private endpoint. It starts at `10.16`, clear
of `10.0.0.0/12`, where clusters created before ranges were allocated have
their networks, so new clusters can be connected to them. An organization that
already uses part of `10.0.0.0/8` can give the control plane its own pool.

Every range of a cluster is laid out in its block:

| Provider | Ranges |
|---|---|
| EKS | the VPC is the block's first `/16`; a `/18` private subnet per zone at `.0.0`, `.64.0` and `.128.0`, for nodes and pods; a `/22` public subnet per zone at `.192.0`, `.196.0` and `.200.0`; services in `172.20.0.0/16` |
| GKE | pods in the `/17` at `.0.0`, a `/25` for each of 256 nodes, which run up to 64 pods each; nodes in the `/20` at `.128.0`; services in the `/20` at `.144.0` |
| OKE | the VCN is the block's first `/16`; the API endpoint, node and load balancer subnets where they have always been, relative to it; pods and services in `10.244.0.0/16` and `10.96.0.0/16` |

`tptctl up` takes the control plane's pool with `--network-cidr-pool`, and its
own cluster's range with `--network-cidr`, by default the pool's first block.
With `--control-plane-only`, `--network-cidr` records the existing cluster's
range, so no runtime is allocated it.

A child control plane allocates its clusters' ranges from the
`NetworkCidrPool` its parent gives it on the child's control plane instance.
Without one, it allocates none, and its clusters get the network every cluster
used to get, since the default pool is its parent's. The parent doesn't
allocate from a child's pool, a child's pool can't overlap another child's or
a range the parent has allocated, and it can only grow: a block can be added,
or replaced by a larger one that holds it, but not removed, since the child may
have allocated from it. A child that gives a child of its own a pool must give
it one inside its own pool, since its parent keeps only that pool clear of the
ranges it allocates.

The clusters a child allocated from its pool live in the child's database, and
may outlive the child. So when a child with a pool is deleted, its pool is
recorded in `ReservedNetworkCidrs` on the control plane instance that
represents its parent, and the parent doesn't allocate from it or accept a
runtime range or child pool that overlaps it. Once the clusters allocated from
a reserved block are gone, release it by removing it from
`ReservedNetworkCidrs`: get the control plane instance with `tptctl get
control-plane-instance -o yaml`, remove the block, and apply the file with
`tptctl replace control-plane-instance`. A config file that leaves
`ReservedNetworkCidrs` out keeps the reservations as they are. A child control
plane releases the blocks reserved on its own instance the same way. If
another child was deleted after you got the instance, the replace is refused,
rather than release that child's pool without anyone asking: get the instance
again and repeat.

A cluster created before ranges were allocated keeps its network, and records
no range. So does one whose create is resumed on a stack that holds its network
already: it keeps the range that network was laid out in. Separate Threeport
installations don't know each other's allocations: give their control planes
pools that don't overlap if their clusters are to be connected.

### Network Capacity

A cluster's network caps how many nodes it can run. A definition whose
`NodeMaximum`, or EKS or GKE definition whose `DefaultNodeGroupMaximumSize`,
is more than its network holds is refused when it's created, or when an update
changes its node group:

| Provider | Most nodes | Why |
|---|---|---|
| EKS | by instance type, in each zone: 909 `t3.medium`, 136 `m8i.xlarge`, 51 `m8i.48xlarge` | each pod takes an address of its node's `/18` private subnet (16,379 addresses) through the VPC CNI |
| GKE | 256 | each node takes a block of the pod range twice its pods per node |
| OKE | 253 | each node takes an address of the `/24` node subnet; pods run on an overlay network |

On EKS, the VPC CNI attaches whole network interfaces to a node, each taking
all its addresses, its primary one included. A node takes the interfaces the
pods it runs fill, and one more the VPC CNI keeps ready, up to every interface
the instance type holds. An EKS
managed node group runs as many pods on a node as its interfaces allow, up to
110 on an instance type with fewer than 30 vCPUs and 250 on others. A node
group spanning the zones keeps them balanced, so its maximum is split across
them; a node group per zone (`NodeGroupPerZone`) holds its maximum in its own
zone. The check covers the instance types node sizes and profiles map to; an
EKS definition with another instance type isn't checked.

VPC CNI prefix delegation, which gives each node `/28` prefixes rather than
single addresses, isn't turned on: with a `/18` per zone, even the largest
instance type a node size maps to holds 51 nodes in each zone, 102 across two,
well above the default `NodeMaximum` of 60. Prefixes also need contiguous free
blocks, which a subnet in use fragments.

The capacities are those of the networks clusters get from a network range. A
cluster created before ranges were allocated, or by a child control plane
without a pool, has the smaller network clusters used to get: a `/22` per zone
on EKS, which holds 1,019 addresses, about 56 `t3.medium` nodes. Its definition
isn't checked against it. If a GKE cluster outgrows its pod range, GKE can add
another to the cluster: see [Add Pod IPv4 address
ranges](https://cloud.google.com/kubernetes-engine/docs/how-to/multi-pod-cidr).

Reference:
[KubernetesRuntimeInstance](https://pkg.go.dev/github.com/threeport/threeport/pkg/api/v0#KubernetesRuntimeInstance)

## Next Steps

We have a [Remote Kubernetes Runtime](remote-kubernetes-runtime.md) guide that
walks you through the creation of a Kubernetes cluster to use for your workloads
in Threeport.

