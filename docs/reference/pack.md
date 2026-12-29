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
| `engines` | `false` | `true` runs RDS, ElastiCache and MSK engines as containers on the session's Docker daemon (Docker sessions only; see below) |

An unknown option, a port outside 1 to 65535, an `engines` value that is not a boolean or an unknown service is
refused before anything is made.

### `engines`

> **Warning:** `engines: true` mounts the Docker daemon's socket into the gateway's container and runs the gateway
> as root there. That is root-equivalent access to the Docker host. It is **off by default**; turn it on only where
> that is acceptable.

With `engines: true` on a Docker session the gateway runs with `-engines docker` (see
[the gateway](gateway.md#engines-on-docker)) on a network named `localcloud-aws` that the pack makes, so RDS,
ElastiCache and MSK creates start real engines reached at `127.0.0.1`. On a Kubernetes session the option is refused
for now: the Kubernetes engine driver comes in a later release. Changing `engines` replaces the gateway's container
(the socket mount can only be set when it is made); a change of services still does not. Uninstall, or turning the
option off, stops the gateway so it deletes its engines, then removes any container, volume or network its engines
left.

## What it makes

**On Kubernetes:** namespace `localcloud-aws`, holding a Deployment and a NodePort Service, both named `gateway`. The
pod runs as non-root on a read-only filesystem, with every capability dropped, and is ready when
`/_localaws/health` answers. The pack reaches the gateway through the API server's service proxy, so it needs no
host port of its own. Uninstall deletes the namespace and waits until it is gone.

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
