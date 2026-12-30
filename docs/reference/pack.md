# The AWS pack

The AWS pack is how [localcloud](https://github.com/localcloud-io/localcloud) runs AWS: a plugin that installs the
[gateway](gateway.md) on the session localcloud opens (a kind cluster, an existing Kubernetes cluster, or a Docker
daemon) and tells AWS tools where it is. It implements localcloud's pack contract (`pack.Pack`) and passes its
conformance suite.

| | |
| --- | --- |
| Plugin | `ghcr.io/localcloud-io/cloud/aws/pack`, published and signed by this repository's `publish-plugin.yml` at each release tag |
| Family | `cloud-pack-aws`, protocol 1 |
| Source | `cmd/pack` (the plugin's `main`) and `awspack/` (the pack) |

localcloud resolves, verifies and launches it; run by hand, `pack` says so and exits.

## Install options

Every option is optional. localcloud passes them from its configuration; the defaults suit `localaws start`.

| Option | Default | What it does |
| --- | --- | --- |
| `image` | `ghcr.io/localcloud-io/localcloud-aws:<pack version>` | the gateway image to run |
| `port` | `4566` | the host port clients use |
| `endpoint` | `http://localhost:<port>` | the URL clients use |
| `node-port` | `30566` | on Kubernetes, the Service's node port, which localcloud maps to the host port |
| `engines` | `false` | `true` runs RDS, ElastiCache and MSK engines: as containers on the session's Docker daemon, or in the Kubernetes cluster (see below) |
| `engines-host-ports` | `4510-4559` | on Kubernetes, the host ports the node maps to `engines-node-ports`, one for one (the gateway's `-engines-host-ports`); `none` with `engines-node-ports: none` for no host pool, every engine reached in the cluster only |
| `engines-node-ports` | `30510-30559` | on Kubernetes, the NodePorts the engines' endpoints get (`-engines-node-ports`); the same size as `engines-host-ports`, or `none` |

An unknown option, a port outside 1 to 65535, an `engines` value that is not a boolean, a port pool that is not
`first-last` or `none` (or two pools of different sizes) or an unknown service is
refused before anything is made.

### `engines`

> **Warning:** `engines: true` mounts the Docker daemon's socket into the gateway's container and runs the gateway
> as root there. That is root-equivalent access to the Docker host. It is **off by default**; turn it on only where
> that is acceptable.

With `engines: true` on a Docker session the gateway runs with `-engines docker` (see
[the gateway](gateway.md#engines-on-docker)) on a network named `localcloud-aws` that the pack makes, so RDS,
ElastiCache and MSK creates start real engines reached at `127.0.0.1`. Changing `engines` replaces the gateway's
container (the socket mount can only be set when it is made); a change of services still does not. Uninstall, or
turning the option off, stops the gateway so it deletes its engines, then removes any container, volume or network
its engines left.

### Engines on Kubernetes

With `engines: true` on a Kubernetes session the gateway runs with `-engines kube`: RDS, ElastiCache and MSK engines
run in the cluster through the eks module's services stack, in namespace `localcloud-aws-engines`, their AWS names
resolving in the cluster through CoreDNS, and each endpoint on a NodePort from `30510-30559` for the host port
`4510-4559` localcloud maps ([how it works](../eks/engines.md)). The pack:

- makes namespace `localcloud-aws-engines` and ServiceAccount `localcloud-aws/gateway`, which the gateway's pod
  then runs as;
- installs cert-manager with the session's identity when the cluster serves none (Postgres, ElastiCache transit
  encryption and MSK's TLS listeners serve certificates from the engines' own CA);
- binds the gateway to a Role `localcloud-aws-engines` in each namespace below, and to nothing cluster-wide.

| Namespace | Resources | Verbs | Why |
| --- | --- | --- | --- |
| `localcloud-aws-engines` | `apps` statefulsets, deployments | get, list, watch, create, update, patch, delete | the engines' workloads (server-side applied; deleted with their engine) |
| `localcloud-aws-engines` | services, configmaps, secrets, persistentvolumeclaims | the same | the stand-ins' Services and configuration, the stack's state, the engines' volumes, the NodePort Services |
| `localcloud-aws-engines` | `cert-manager.io` issuers, certificates | the same | the instance's own CA (namespaced Issuers) and each engine's certificate |
| `localcloud-aws` | secret `localcloud-aws-engines` | get, update | the driver's state: the engines it runs |
| `localcloud-aws` | secrets | create | creating that Secret (create cannot be limited to a name) |
| `kube-system` | configmaps `coredns`, `coredns-custom` | get, update | the instance's section of the Corefile (on k3s, its key of `coredns-custom`) |
| `kube-system` | configmaps | create | `coredns-custom` on a k3s cluster that has none yet |
| `kube-system` | `apps` deployment `coredns` | get, patch | reading CoreDNS's configuration, and restarting it after a change |
| `kind-aws` (only when it exists) | `coordination.k8s.io` lease `pod-identity-associations` | get, update, delete | the stack's lease, so an apply never interleaves with kind-aws's own changes |
| `kind-aws` (only when it exists) | `coordination.k8s.io` leases | create | taking that lease |

The `kind-aws` Role is made only when that namespace exists at Install. Without the grant (no `kind-aws` namespace,
or kind-aws installed after the gateway), the gateway applies its engines without the lease; installing again grants
it.

Changing `engines` rolls the gateway's pod (its flags and identity change); a change of services still does not.
Turning the option off, or Uninstall, waits for the gateway to go (it deletes its engines as it stops), then removes
the engines' instance with the session's identity (its CoreDNS section first), the namespace
`localcloud-aws-engines`, and the Roles outside `localcloud-aws`. cert-manager is left installed.

## What it makes

**On Kubernetes:** namespace `localcloud-aws`, holding a Deployment and a NodePort Service, both named `gateway`. The
pod runs as non-root on a read-only filesystem, with every capability dropped, and is ready when
`/_localaws/health` answers. The pack reaches the gateway through the API server's service proxy, so it needs no
host port of its own. Uninstall deletes the namespace and waits until it is gone.

The namespace also holds the Secret `s3-auth`, the gateway's S3 auth config, mounted read-only as the directory
`/etc/localaws/s3-auth` (optional, and whole, so an update reaches the running pod), and the pod has a data volume
(an `emptyDir`, so S3's data outlives a container restart but not the pod) at `/var/lib/localaws`, the gateway's
`-data-dir`, with `fsGroup` 65532. The pack's gateway has no `storage` option: its buckets go with its pod (the
localaws add-on's `storage` keeps them on a claim). The gateway runs with `-auth auto -auth-config
/etc/localaws/s3-auth/auth.json`: its S3 is open until `auth.json` appears, and verifies every request from then on
(one way: a later missing file keeps it closed while the Secret holds `locked`). The pack writes only the Secret's `localaws.json`, the
identity Access hands out (`test`/`test`, all of S3), and leaves every other key alone: the eks module, when it shares
this gateway's S3, writes its own (`eks-<namespace>.json`, and `auth.json`, the merged config). A gateway installed by
an older pack gets the Secret and the volumes in one roll at its next Install. The Deployment `gateway`, labeled
`app.kubernetes.io/name=gateway`, and the Secret with `localaws.json` are what the eks module looks for.

**On Docker:** one container named `localcloud-aws`, publishing the port on `127.0.0.1` only and labeled
`io.localcloud.managed-by=localcloud`. The image is pulled only when the daemon does not have it, so an image built
on this machine (`make image` tags `localcloud-aws:dev`) is used as it is. A container of that name without the label
is someone else's: the pack refuses to use it or remove it.

**Either way,** the services run are the gateway's own runtime selection. Installing again with other services
turns them on and off in place and keeps every other service's resources. Only a new image, or on Docker a new port
or endpoint, replaces the gateway.

## Access

`localaws env` prints what the pack's Access returns:

| Variable | Value |
| --- | --- |
| `AWS_ENDPOINT_URL` | the endpoint |
| `AWS_REGION`, `AWS_DEFAULT_REGION` | `us-east-1` |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | `test` (credentials are never checked) |

## Conformance

`make conformance` builds the image and runs localcloud's conformance suite against the pack on this machine's
Docker daemon, in process and dialed as the plugin localcloud launches. CI's **Pack conformance** job runs it on
every change. The unit tests run the same suite with no Docker at all: in memory, against a fake Docker Engine
API, and against a fake Kubernetes clientset, each with a real gateway behind it.
