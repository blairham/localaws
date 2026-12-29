# The gateway

`gateway` is the server: every emulated AWS service on one port, in memory. The image
`ghcr.io/localcloud-io/localcloud-aws` runs it, and the [AWS pack](pack.md) installs that image. You start it
through [localcloud](https://github.com/localcloud-io/localcloud) (`localaws start`), or run the binary yourself where
there is no docker (the release archives carry it, and `make build` gives `dist/gateway`).

```
gateway [-listen :4566] [-services s3,sqs] [-log-format text|json] [-quiet]
        [-engines none|docker|kube] [-docker-socket /var/run/docker.sock] [-engines-owner name]
        [-engines-namespace localcloud-aws-engines] [-engines-state-namespace localcloud-aws]
        [-engines-host-ports 4510-4559] [-engines-node-ports 30510-30559] [-engines-host-address 127.0.0.1]
gateway version
```

## Flags

| Flag | Default | What it does |
| --- | --- | --- |
| `-listen` | `:4566` | the address to listen on |
| `-services` | every service | comma-separated services to run |
| `-log-format` | `text` | the request log's format: `text` or `json` |
| `-quiet` | | log only errors |
| `-engines` | `none` | where RDS, ElastiCache and MSK run their engines: `none` (creates are refused, saying so), `docker`, or `kube` (the gateway's own cluster, from its pod) |
| `-docker-socket` | `/var/run/docker.sock` | the Docker daemon's unix socket, for `-engines docker` |
| `-engines-owner` | the host name | the owner label on this gateway's engine containers; two gateways on one daemon need different owners |
| `-engines-namespace` | `localcloud-aws-engines` | the namespace `-engines kube` runs the engines in |
| `-engines-state-namespace` | `localcloud-aws` | the namespace `-engines kube` keeps its state Secret in: the gateway's |
| `-engines-host-ports` | `4510-4559` | the host ports the cluster's node maps to `-engines-node-ports`, one for one; `none` (with `-engines-node-ports none`) for no host pool, every engine reached in the cluster only |
| `-engines-node-ports` | `30510-30559` | the NodePorts `-engines kube` gives the engines' endpoints; the same size as the host pool, or `none` |
| `-engines-host-address` | `127.0.0.1` | where the host reaches the host ports, in the addresses `-engines kube` reports |

A leading `serve` is accepted and ignored, for scripts written for the old `localaws serve`.

## Environment

| Variable | Sets |
| --- | --- |
| `LOCALAWS_LISTEN` | the address to listen on, when `-listen` is not given |
| `LOCALAWS_SERVICES` | the services to run, when `-services` is not given |
| `LOCALAWS_ENGINES` | the engine driver, when `-engines` is not given |
| `LOCALAWS_DOCKER_SOCKET` | the Docker socket, when `-docker-socket` is not given |
| `LOCALAWS_ENGINES_OWNER` | the engines' owner label, when `-engines-owner` is not given |

## Engines on Docker

> **Warning:** `-engines docker` gives the gateway the Docker daemon's socket, which is root-equivalent access to
> the Docker host: whoever can drive the gateway's engine driver can start any container. It is off by default; turn
> it on only on a machine where that is acceptable, such as your own laptop or a CI runner.

With `-engines docker`, each RDS instance, ElastiCache cache and MSK cluster is real containers of the official
image pinned for its engine version (`internal/engines/docker/images.go`): `postgres`, `mysql`, `valkey/valkey`,
`redis` and `apache/kafka` (KRaft). Each node's data is in a named volume, removed when the resource is deleted.
Each engine's port is published on `127.0.0.1` at a free host port, and that address is the endpoint the service
reports, for clients on the Docker host. The resource is `creating` until every node answers its protocol
(a Postgres startup, a MySQL greeting, a Redis or Valkey `PING`, a Kafka `Metadata` request listing every broker).

- An MSK cluster of N brokers is N containers in one KRaft quorum, each a broker and a controller: its N
  bootstrap addresses are N real brokers.
- An ElastiCache replication group's replicas are containers following the primary; the reader endpoint is the
  first replica.
- TLS is not served: transit encryption on ElastiCache, and MSK's `TLS` and `TLS_PLAINTEXT` client traffic, are
  refused with `InvalidParameterCombination` or `BadRequestException`. MSK defaults to `TLS`, so ask for
  `PLAINTEXT`. (A `TLS_PLAINTEXT` cluster serving only plaintext would report TLS brokers that do not answer.)
- Everything the driver makes is labeled `io.localcloud.aws.engine.owner=<owner>`. Delete, disable and reset
  remove only an engine's own containers; the gateway removes whatever its owner left when it starts, and
  everything it made (and its network) when it stops.
- The engines run on a user-defined network: the gateway's own when it runs in a container on one, else
  `localaws-engines-<hash>`, which the driver makes.

## Engines on Kubernetes

With `-engines kube` the gateway, in its pod, runs the engines in its own cluster through the eks module's services
stack (`eks/engines`): each RDS instance, ElastiCache cache and MSK cluster is the stand-in a `kind-aws.yml`
services file would run, in `-engines-namespace`, its AWS names resolving in the cluster through CoreDNS. The
endpoint the service reports is the AWS name and the engine's port, for in-cluster clients; each endpoint also gets
a NodePort, which the host reaches on the matching port of the host pool, named in the engine's status. TLS is
served (Postgres, ElastiCache transit encryption, MSK `TLS` and `TLS_PLAINTEXT`), from cert-manager. The AWS pack
gives the gateway the identity it needs ([the pack](pack.md#engines-on-kubernetes)); [the driver's
reference](../eks/engines.md) has the details.

## HTTP endpoints

Beside the AWS APIs, the gateway answers its own control API under `/_localaws/`:

| Endpoint | What it does |
| --- | --- |
| `GET /_localaws/health` | the version, the uptime and each service's state, as JSON |
| `POST /_localaws/services` | `{"enable": [...], "disable": [...]}`: turn services on and off without a restart; a disabled service's resources are discarded |
| `POST /_localaws/reset` | discard every resource, or with `{"services": [...]}` only those services' |

`localaws reset`, `enable` and `disable` call these through the pack.
