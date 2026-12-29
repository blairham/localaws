# Runtimes and layout

One server answers every service, and it runs the same way wherever it runs: `localaws serve`, a stdlib-only Go HTTP
server that routes each request to a service by its `X-Amz-Target`, its SigV4 credential scope or its query
`Action`. What differs is where `start` puts it.

## Runtimes

**kind** (the default). `start` creates a one-node kind cluster named `localaws` that maps host port 4566 to the
gateway's NodePort (30566), loads the image into it, applies a Deployment and Service in namespace `localaws`, and
waits until the gateway answers. It needs docker, but neither the `kind` nor the `kubectl` binary: kind is driven as a
library and kubectl runs inside the node. The cluster's kubeconfig is written to
`~/.local/state/localaws/kubeconfig-localaws` and `~/.kube/config` is never touched, so your current context stays
where it was. The image is `localaws:<version>` when `make image` built it here (it is loaded into the cluster, and
re-running `start` after a rebuild rolls the pod), else `ghcr.io/localcloud-io/localcloud-aws:<version>`. `stop` deletes the
cluster. kind fixes port mappings when it creates a cluster, so changing `-listen` needs a `stop` first.

**process** (`-runtime=process`). The server runs on this machine, in the foreground or with `-d` in the
background, for places without docker. The background process's pid file and log are in
`~/.local/state/localaws/` (`$XDG_STATE_HOME/localaws/`).

**Plain docker.** The image runs the server on its own: `make image && docker run -p 4566:4566 localaws:dev`.

The settings that choose among these are in [Configuration](../reference/configuration.md) and the
[command line](../reference/cli.md#environment).

## State

Every resource is held in memory, in the server process. It is gone when localaws stops, or on `localaws reset`,
and a service's resources go when that service is disabled. Every resource lives in account `000000000000`, in the
region the request is signed for.

## Code layout

| Path | What it is |
| --- | --- |
| `cmd/localaws/` | The CLI: `start` (`-runtime kind\|process`), `stop`, `status`, `logs`, `reset`, `env`, `services`, `enable`, `disable`, `serve`, `version` |
| `internal/kindrt/` | The kind runtime: the cluster, image load, the gateway's Deployment and Service, logs. The only package that imports kind |
| `internal/gateway/` | The edge router. **Stdlib only**: `go list -deps ./internal/gateway` shows no Kubernetes or kind package. `sdk_test.go` drives every service with the real AWS SDK for Go |
| `internal/awsproto/` | Shared wire formats: the JSON and query/XML protocols and their errors, aws-chunked bodies, IDs, ARNs |
| `internal/<service>/` | One package per service: `s3`, `sqs`, `sns`, `events` (with `eventpattern`), `kinesis`, `ec2`, `dynamodb`, `iam`, `kms`, `lambda`, `logs`, `secretsmanager`, `ssm`, `sts` |
| `internal/console/`, `web/` | The web console: React and Cloudscape in `web/`, built into `internal/console/dist` and embedded in the binary |

Services run only when enabled, and `Gateway.build` is the only place a service is made, so a service a project
leaves out costs nothing. [CONTRIBUTING.md](../../CONTRIBUTING.md) and [AGENTS.md](../../AGENTS.md) say how to add
a service or an operation.
