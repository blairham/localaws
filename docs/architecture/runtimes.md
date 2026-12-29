# Runtimes and layout

One server answers every service, and it runs the same way wherever it runs: the [gateway](../reference/gateway.md),
a stdlib-only Go HTTP server that routes each request to a service by its `X-Amz-Target`, its SigV4 credential
scope or its query `Action`. What differs is where it runs.

## Where it runs

[localcloud](https://github.com/localcloud-io/localcloud) opens a session and hands it to the [AWS
pack](../reference/pack.md), which installs the gateway image there:

- **kind** (localcloud's default): a one-node kind cluster with the host port mapped to the gateway's NodePort
  (30566). The pack applies a Deployment and a Service in namespace `localcloud-aws`. localcloud never touches
  `~/.kube/config`: the cluster's kubeconfig is in its own state directory.
- **An existing Kubernetes cluster:** the same objects, in a cluster you already have.
- **Docker:** one container, `localcloud-aws`, on `127.0.0.1:<port>`.

There are two ways to run it without localcloud:

- **A plain process:** the `gateway` binary from a release archive, or `dist/gateway` from `make build`, run as
  `gateway -listen :4566`. This is the route where there is no docker, and Lambda's `provided` functions then run
  the host's own `bootstrap`.
- **Plain docker:** `docker run -p 4566:4566 ghcr.io/localcloud-io/localcloud-aws`.

## State

Every resource is held in memory, in the gateway process. It is gone when the gateway stops or is reset, and a
service's resources go when that service is disabled. Every resource lives in account `000000000000`, in the region
the request is signed for.

## Code layout

| Path | What it is |
| --- | --- |
| `cmd/gateway/` | The server's `main`: flags, the listener, graceful shutdown. It is what the image runs |
| `cmd/pack/`, `awspack/` | The AWS pack: the plugin localcloud launches, with its Kubernetes and Docker backends. Only these import Kubernetes |
| `internal/gateway/` | The edge router and its `/_localaws/` control API. **Stdlib only**: `go list -deps ./internal/gateway` shows no Kubernetes package. `sdk_test.go` drives every service with the real AWS SDK for Go |
| `internal/awsproto/` | Shared wire formats: the JSON and query/XML protocols and their errors, aws-chunked bodies, IDs, ARNs |
| `internal/<service>/` | One package per service: `s3`, `sqs`, `sns`, `events` (with `eventpattern`), `kinesis`, `ec2`, `dynamodb`, `iam`, `kms`, `lambda`, `logs`, `secretsmanager`, `ssm`, `sts` |
| `internal/console/`, `web/` | The web console: React and Cloudscape in `web/`, built into `internal/console/dist` and embedded in the binary |

Services run only when enabled, and `Gateway.build` is the only place a service is made, so a service a project
leaves out costs nothing. [CONTRIBUTING.md](../../CONTRIBUTING.md) and [AGENTS.md](../../AGENTS.md) say how to add
a service or an operation.
