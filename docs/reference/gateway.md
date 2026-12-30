# The gateway

`gateway` is the server: every emulated AWS service on one port, in memory. The image
`ghcr.io/localcloud-io/localcloud-aws` runs it, and the [AWS pack](pack.md) installs that image. You start it
through [localcloud](https://github.com/localcloud-io/localcloud) (`localaws start`), or run the binary yourself where
there is no docker (the release archives carry it, and `make build` gives `dist/gateway`).

```
gateway [-listen :4566] [-services s3,sqs] [-log-format text|json] [-quiet]
        [-data-dir DIR] [-auth sigv4|auto -auth-config FILE]
        [-engines none|docker|kube] [-docker-socket /var/run/docker.sock] [-engines-owner name]
        [-engines-namespace localcloud-aws-engines] [-engines-state-namespace localcloud-aws]
        [-engines-host-ports 4510-4559] [-engines-node-ports 30510-30559] [-engines-host-address 127.0.0.1]
gateway forward -listen :PORT -to HOST:PORT
gateway version
```

`gateway forward` is a plain TCP forward, each connection piped to `-to` (resolved again per connection). The eks
module's S3 stand-in runs it when the cluster's localaws add-on serves S3 (`docs/eks/stand-ins.md`).

## Flags

| Flag | Default | What it does |
| --- | --- | --- |
| `-listen` | `:4566` | the address to listen on |
| `-services` | every service | comma-separated services to run |
| `-log-format` | `text` | the request log's format: `text` or `json` |
| `-quiet` | | log only errors |
| `-data-dir` | in memory | a directory S3 keeps its buckets, objects, versions, uploads and bucket configuration in, so they survive a restart; a reset (or disabling S3) empties it |
| `-auth` | off | `sigv4`: S3 serves only requests signed by an identity in `-auth-config`, and only what its policy allows; `auto`: S3 serves every request until `-auth-config` holds a valid config, then as `sigv4`, for good (below); off serves every request, signed or not |
| `-auth-config` | | the JSON file of identities, policies and session key `-auth` checks against (below), read again when it changes |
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
| `LOCALAWS_DATA_DIR` | `-data-dir`, when it is not given |
| `LOCALAWS_AUTH`, `LOCALAWS_AUTH_CONFIG` | `-auth` and `-auth-config`, when they are not given |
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

## S3 on disk

With `-data-dir`, every S3 write is on disk before it is answered: object bytes as files named by random ids,
metadata as JSON records named by the SHA-256 of the key, each written to a temporary file and renamed into
place, so a crash leaves the old record or the new one. No part of a key or a request ever becomes a path.

## S3 authentication

`-auth sigv4` checks every S3 request's SigV4 signature, in its `Authorization` header or presigned in its query
(static keys and session tokens, `UNSIGNED-PAYLOAD`, aws-chunked bodies with chunk signatures or checksum
trailers), then the IAM action the request is against the caller's policy. Unsigned requests are refused.
Signatures and policies are checked by [localiam](https://github.com/blairham/localiam)'s `verify` and `policy`
packages, the same code every localcloud service verifies with.

```json
{
  "identities": [
    {"name": "admin", "accessKeyId": "AKIA...", "secretAccessKey": "...", "admin": true},
    {"name": "app", "accessKeyId": "AKIA...", "secretAccessKey": "...", "read": ["assets"], "write": ["uploads"]},
    {"name": "custom", "accessKeyId": "AKIA...", "secretAccessKey": "...",
     "policy": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::assets/*"}]}}
  ],
  "sessions": {
    "issuer": "kind-aws",
    "key": "<base64, at least 32 bytes>",
    "policies": {"kind-aws-pod-identity": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": "s3:*", "Resource": "*"}]}}
  }
}
```

An identity's `read` buckets let it get and list them; `write` buckets also put and delete (including multipart
uploads); `admin` allows everything; `policy` is an IAM policy document. `sessions` verifies stateless Pod
Identity session tokens: HS256 JWTs signed with `key` naming `issuer`, whose access key and secret derive from
their session id. A session may do what both the policies its `pol` claim names (from `policies`; any other
name allows nothing) and its session policy (`spol`) allow.

### Reloading, and `-auth auto`

The gateway looks at `-auth-config` again every two seconds and takes up a change without a restart (a Kubernetes
Secret mounted as a directory, never with `subPath`, is updated in place by the kubelet). `GET /_localaws/health`
reports what S3 checks against as `s3Auth`: `open`, `sha256:<hex>` of the config file in use, or `closed: <reason>`
while it refuses every request, so whoever writes the file can tell when a change is live.

`-auth sigv4` needs a valid file at start. `-auth auto` starts open while the file is missing, as with no `-auth`.
Either way, once a valid config has been loaded **S3 is locked**: a later missing, unreadable or invalid file refuses
every request (`closed`), and it never goes back to open by absence. Only a file holding exactly `{"mode": "open"}`
opens it again, and only with `-auth auto`. The lock is kept in memory, in an `auth-locked` file under `-data-dir`
(which a reset leaves alone), and by a file named `locked` beside the config: with any of them present, a missing
config is closed after a restart too. Without `-data-dir` (or with a data directory that does not survive, such as an
emptyDir on a rescheduled pod) the `locked` file is the only guard across restarts. An invalid file is closed even
before S3 was ever locked.

The eks module uses this to share one S3 per cluster: on a cluster with the localaws add-on, it merges its
identities and session key into the add-on's `s3-auth` Secret, which that gateway runs with `-auth auto`
([the S3 stand-in](../eks/stand-ins.md#the-s3-stand-in)).

The [S3 parity suite](../../internal/s3/parity) proves S3 against SeaweedFS, case by case; CI's `S3 parity` job
runs it against both.

## HTTP endpoints

Beside the AWS APIs, the gateway answers its own control API under `/_localaws/`:

| Endpoint | What it does |
| --- | --- |
| `GET /_localaws/health` | the version, the uptime and each service's state, as JSON |
| `POST /_localaws/services` | `{"enable": [...], "disable": [...]}`: turn services on and off without a restart; a disabled service's resources are discarded |
| `POST /_localaws/reset` | discard every resource, or with `{"services": [...]}` only those services' |

`localaws reset`, `enable` and `disable` call these through the pack.
