# The plugins

Each release publishes four plugins to `ghcr.io/localcloud-io` at the release's version, signed keylessly by
`publish-plugin.yml` at the tag (`blairham/plugin-registry`):

| Address | Family | Source | Name |
|---|---|---|---|
| `localcloud-io/cloud/aws/pack` | `cloud-pack-aws` | `cmd/pack` | the AWS pack ([its reference](pack.md)) |
| `localcloud-io/cluster/addon/localaws` | `cluster-addon` | `plugins/localaws` | add-on `localaws` |
| `localcloud-io/cluster/addon/eks` | `cluster-addon` | `eks/plugins/eks` | add-on `eks` |
| `localcloud-io/cluster/provider/kind-aws` | `cluster-provider` | `eks/plugins/kind-aws` | provider `kind-aws` |

The last three speak [cluster-providers](https://github.com/blairham/cluster-providers)' plugin protocol, so any host
of it (kind-compose, through its runtime) installs them. Each installs, by default, the image of its own version:
`ghcr.io/localcloud-io/localcloud-aws:<version>` (localaws) or `ghcr.io/localcloud-io/localcloud-aws-eks:<version>`
(eks, kind-aws). A build that is not a release (`make plugins`) installs the `:dev` images (`make image image-eks`).

## Trust

A host runs only what it has verified. kind-compose trusts this organization's plugins with this entry:

```yaml
trust:
  - namespace: localcloud-io
    issuer: https://token.actions.githubusercontent.com
    identity: '^https://github\.com/localcloud-io/[^/]+/\.github/workflows/publish-plugin\.yml@refs/tags/'
    index: ghcr.io/localcloud-io/registry-index:latest
    indexIdentity: '^https://github\.com/localcloud-io/localcloud/\.github/workflows/index\.yml@refs/heads/main$'
```

## `localaws`: the gateway in a cluster

The pack's Kubernetes backend as an add-on: a Deployment and a NodePort Service in its namespace, the gateway's
services selected at runtime, and with `engines` the gateway's ServiceAccount, namespaced Roles and cert-manager
([the pack's reference](pack.md#engines) lists each rule). Everything it makes carries
`app.kubernetes.io/managed-by=<owner>`, the host's owner.

| Option | Default | What it does |
|---|---|---|
| `image` | `ghcr.io/localcloud-io/localcloud-aws:<version>` | the gateway image |
| `namespace` | `localcloud-aws` | the gateway's namespace; the engines run in `<namespace>-engines` (`localcloud-aws-engines` by default). A DNS label of at most 55 characters |
| `region` | `us-east-1` | the region the outputs name (the gateway serves every region) |
| `services` | every service | the services the gateway runs |
| `nodePort` | `30566` | the gateway Service's node port, which the cluster's provider maps to the host (kind: `4566` to `30566`) |
| `engines` | `false` | run RDS, ElastiCache and MSK engines in the cluster (the gateway's `-engines kube`) |
| `enginesHostPorts` | `4510-4559` | the host ports the node maps to `enginesNodePorts`, one for one; `none` with `enginesNodePorts: none` for no host pool |
| `enginesNodePorts` | `30510-30559` | the NodePorts the engines' endpoints get; the same size as `enginesHostPorts`, or `none` |
| `storage` | none | the size (as `1Gi`) of a PersistentVolumeClaim `gateway-data` S3 keeps its buckets and objects on, so they outlive the pod; the Deployment then recreates its pod rather than rolling it. Without it they outlive a container restart but not the pod |

- **Install** is idempotent and returns once the gateway answers its health check. It refuses, before any change, a
  session that is not a Kubernetes cluster (`*cluster.UnsupportedError`: on Docker the pack runs the gateway), bad
  options (`*cluster.OptionsError`, every problem at once), and a namespace it did not make (one without its owner's
  label).
- **Status** reports the image as the version and one endpoint: `{Name: gateway, Namespace: <namespace>, Service:
  gateway, Port: 4566}`.
- **Uninstall** removes only what Install made: the gateway's and the engines' namespaces and Roles, after the
  gateway has deleted its engines. cert-manager, which `engines` installs when the cluster has none, stays.
- S3 keeps its data in `/var/lib/localaws` (the claim with `storage`); the other services' state is in memory. The
  claim keeps the size it was made with. An uninstall deletes the namespace, and with it the claim.
- The namespace also holds the Secret `s3-auth`, the gateway's S3 auth config ([the pack's reference](pack.md#what-it-makes)).

Its outputs follow from the options alone, prefix `localaws.`:

| Output | Value |
|---|---|
| `localaws.endpoint` | `http://gateway.<namespace>.svc.cluster.local:4566` |
| `localaws.region` | the `region` option |
| `localaws.accessKeyId`, `localaws.secretAccessKey` | `test` (credentials are never checked) |

and one service per enabled service, named for it, with a capability of the same name whose outputs are `endpoint`
and `region`.

## `eks`: kind-aws's add-ons on any cluster

The eks module's `Cluster` add-on (the cluster add-ons: Pod Identity, the ECR and ALB stand-ins, metrics-server, as
the config asks) and, when the config has data services, its `Services` add-on (RDS, ElastiCache, MSK, S3 and STS
stand-ins, as a namespaced instance) in one.

| Option | Default | What it does |
|---|---|---|
| `config` | every default | a `kind-aws.yml` file's contents ([the file](../eks/config.md)); `${VAR}` expands from the host's environment for the project |
| `image` | `ghcr.io/localcloud-io/localcloud-aws-eks:<version>` | the eks image |
| `namespace` | `eks-services` | the data services' namespace; not `kind-aws`, the cluster's own instance |
| `servicesOnly` | `false` | only the data services' instance in `namespace`, never the cluster add-ons (below); since 0.2 |

- **Install** applies the cluster add-ons, then the data services. A session that is not a Kubernetes cluster, and
  what the cluster add-ons cannot carry on this cluster, are refused with `*cluster.UnsupportedError` before any
  change.
- **Uninstall** removes the data services, then the cluster add-ons, and refuses while another services instance is
  left on the cluster.

### `servicesOnly`

For a project on a cluster others share (a kind-aws cluster, or a cluster or vcluster a project adopts), as
kind-compose installs a kind-aws file's data services into a project's namespace:

- **Install** and **Uninstall** act on the services instance in `namespace` alone, as the eks module's `Services`
  add-on does. They never install or remove a cluster add-on: Pod Identity, the STS, ECR and ALB stand-ins,
  metrics-server, storage classes, cert-manager, or the `kind-aws` namespace's instance.
- `config` may be a whole `kind-aws.yml`: its data services are read as `config.ParseServices` reads them and its
  cluster sections are ignored. It must have a data service (`rds`, `elasticache`, `msk` or `s3`), or the options are
  refused.
- What the instance would otherwise install cluster-wide is refused with `*cluster.UnsupportedError`, before any
  change, naming what is missing: cert-manager, when a data service serves TLS (any RDS for PostgreSQL, RDS with IAM
  authentication, ElastiCache with transit encryption, MSK with a TLS listener), and CoreDNS (the `coredns` ConfigMap
  in `kube-system`). A cluster the `kind-aws` provider made has cert-manager (below) since 0.3. On a cluster or
  vcluster a project adopts, install cert-manager first ([its installation docs](https://cert-manager.io/docs/installation/)),
  or install the eks add-on without `servicesOnly` once; the refusal says so and links those docs.
- Outside its namespace the instance changes only its own share of what instances share: its section of CoreDNS's
  configuration (and the restart that loads it), its Pod Identity associations (and the cluster's session key) in
  the `pod-identity` Secret when the cluster has kind-aws's Pod Identity, and its S3 identities in the localaws
  add-on's `s3-auth` Secret when that add-on is there (one S3 per cluster). It creates its namespace when missing,
  and deletes it on Uninstall only then. Without Pod Identity, the file's `podIdentity` grants are served by the
  instance's static keys, as the `Services` add-on does.
- **Uninstall** removes only its own instance, so it succeeds whatever other instances remain.
- **Status** reports the instance alone. **Outputs** are the same as without it.
- **Outputs** are the `Services` add-on's exactly (pinned by `eks/testdata/services-outputs.golden.json`), prefix
  `KIND_AWS_`: per RDS instance `KIND_AWS_RDS_<NAME>_ENDPOINT` and `_PORT`, ElastiCache endpoints, MSK
  bootstrap brokers, `KIND_AWS_S3_ENDPOINT` and `KIND_AWS_S3_<BUCKET>_NAME`, and a service per data service with its
  capability. With no data services there are none.
- S3 is this repository's gateway ([the stand-ins](../eks/stand-ins.md)). With the localaws add-on on the same
  cluster, eks forwards its `s3` Service to localaws's gateway and merges its auth into it: one S3 per cluster.

## `kind-aws`: the provider

The eks module's provider (`eks/provider`) under the name `kind-aws`: a kind cluster shaped like EKS, with the cluster
add-ons installed. Its options are `eks/provider`'s (`config`, `image` and the rest its `Options` type lists);
`image` defaults to the eks image of the plugin's version.

- **cert-manager** (since 0.3): a cluster the provider creates always gets cert-manager (the release kind-aws
  embeds, applied with kind-aws's field manager), whatever its `config` asks for: with or without an `alb:`
  section, and with `clusterOnly`, which leaves the data services (and the CA they need) to a project's eks add-on
  with `servicesOnly`. That add-on installs nothing cluster-wide, so it finds cert-manager there for any RDS for
  PostgreSQL, RDS with IAM authentication, ElastiCache with transit encryption or MSK with a TLS listener. A config
  that needs the kind-aws CA (an ALB, or a data service that serves TLS) installs cert-manager and the CA as before.
  When the cluster already runs another cert-manager, that one is used.
- A cluster the provider **adopts** (`Adopt`, a kind cluster it did not make) gets no cert-manager from it, then or
  on a later Ensure; nor does a cluster a release before 0.3 made. Only kind-aws's own uninstall removes a
  cert-manager kind-aws applied.

## Proof

CI's `E2E (kind)` job builds the three plugins and the images, and `eks/e2e`'s `TestPluginsOnKind` dials them over
the plugin protocol through cluster-providers' runtime on scratch kind clusters: localaws's S3 and SQS from the
runner, RDS Postgres from the host through the pool, ElastiCache Valkey, and MSK from a Job in the cluster; eks's
Pod Identity, STS and S3 from a pod's role, an RDS instance from a pod, and outputs of the golden's shape; a second
project's eks add-on with `servicesOnly` in another namespace, which creates nothing outside it (every object the
cluster lists, compared before and after), serves its own pod's role and bucket, and on Uninstall leaves the cluster
as it found it, with the first project's pod still reaching STS and S3; both uninstalled to nothing; then the kind-aws provider making a cluster of its own with `clusterOnly`,
kind-aws's cert-manager ready on it, an eks add-on with `servicesOnly` and an RDS for PostgreSQL installed there and
Ready, and the cluster deleted. Signature verification of
a published plugin is the host's, and runs once a release has published them. `E2E (eks module)` runs the eks
module's cluster add-on test on plain kind and cluster-providers' conformance suite against the provider.
