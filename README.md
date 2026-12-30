# localcloud-aws

[![CI](https://github.com/localcloud-io/localcloud-aws/actions/workflows/ci.yml/badge.svg)](https://github.com/localcloud-io/localcloud-aws/actions/workflows/ci.yml)
[![CodeQL](https://github.com/localcloud-io/localcloud-aws/actions/workflows/codeql.yml/badge.svg)](https://github.com/localcloud-io/localcloud-aws/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/localcloud-io/localcloud-aws/badge)](https://scorecard.dev/viewer/?uri=github.com/localcloud-io/localcloud-aws)
[![Go Reference](https://pkg.go.dev/badge/github.com/localcloud-io/localcloud-aws/awspack.svg)](https://pkg.go.dev/github.com/localcloud-io/localcloud-aws/awspack)
[![Go version](https://img.shields.io/github/go-mod/go-version/localcloud-io/localcloud-aws)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**localcloud-aws** is AWS on your machine, on one port: the AWS services applications use, answering the real APIs
in memory, so tests and local development need no AWS account and no network. Point any AWS SDK, the AWS CLI or
Terraform at `http://localhost:4566`, as you would LocalStack.

It is [localcloud](https://github.com/localcloud-io/localcloud)'s first cloud pack. localcloud runs it in a kind
cluster, an existing Kubernetes cluster or a Docker daemon, and `localaws` is localcloud's alias for it. This
repository holds the gateway (the server, and the image `ghcr.io/localcloud-io/localcloud-aws`) and the AWS pack
(the plugin localcloud launches to install it).

> [!NOTE]
> **Pre-release.** The first release, v0.0.0, is not out yet, so the Homebrew formula, the archives, the image and
> the published pack below arrive with it; until then, build from source. Seventeen services answer today; see
> [Known gaps](#known-gaps) for what does not.

## Why

Code written for AWS is hard to test without AWS: a real account is slow, costs money and is shared, and mocks drift
from the wire format the SDKs actually speak. localcloud-aws answers the real APIs on one endpoint, in memory, so a
test suite or a laptop gets a fresh, private AWS in seconds and throws it away afterwards.

It holds itself to the SDK: every operation is proven by the real AWS SDK for Go, and an operation that is not
implemented returns the error the SDK expects rather than a made-up success. The gateway is stdlib-only Go. It runs
the same in a kind cluster, as a container, or as a plain process with no docker at all.

## What works

| | |
|---|---|
| Storage and data | S3, DynamoDB, Secrets Manager, SSM Parameter Store |
| Messaging and events | SQS (standard and FIFO), SNS (delivering to SQS and HTTP), EventBridge (the full event pattern language, delivering to SQS and SNS), Kinesis Data Streams |
| Compute | Lambda functions from zip packages that really run (Node.js, Python and `provided` runtimes) |
| Identity and keys | IAM (stored, never enforced), KMS (real cryptography), STS |
| Networking and logs | EC2 networking (a default VPC in every region, VPCs, subnets, security groups, routing), CloudWatch Logs with filter patterns |
| Choosing services | Run only what a project needs, and turn services on and off without a restart |
| Console | A web console at the endpoint, calling the same AWS APIs as any SDK |

Every operation each service answers is in [Services](docs/reference/services.md).

## Quick start

```sh
brew install localcloud-io/tap/localcloud
localaws start                   # a kind cluster, the gateway in it through the AWS pack, published on :4566
eval "$(localaws env)"           # AWS_ENDPOINT_URL=http://localhost:4566, test credentials, us-east-1

aws s3 mb s3://my-bucket
aws sqs create-queue --queue-name jobs
aws dynamodb list-tables
```

[Getting started](docs/getting-started.md) walks through it, and through running the gateway with no docker.

## Install

- **Homebrew:** `brew install localcloud-io/tap/localcloud` installs [localcloud](https://github.com/localcloud-io/localcloud)
  with `localaws` as its alias (`brew install localcloud-io/tap/localaws` names the same formula). localcloud fetches
  the AWS pack and the gateway image of the pack's version on first `start`.
- **Image:** `docker run -p 4566:4566 ghcr.io/localcloud-io/localcloud-aws`.
- **Release archives:** the `gateway` binary for linux and darwin, amd64 and arm64, on the
  [releases page](https://github.com/localcloud-io/localcloud-aws/releases), with a signed `checksums.txt`
  ([SECURITY.md](SECURITY.md) shows how to verify it).
- **From source:** `make build image` gives `dist/gateway`, `dist/pack` and the image `localcloud-aws:dev`, which the
  pack runs when localcloud is told to use it (the pack's `image` option).

## How it runs

One server, the gateway, answers every service on one port, routing each request by its `X-Amz-Target`, its SigV4
credential scope or its query `Action`. Every resource lives in account `000000000000`, in the region the request
is signed for. Credentials are never checked, except by S3 with the gateway's `-auth sigv4`. State is in memory:
it is gone when the gateway stops, or on `localaws reset`; S3's survives a restart with `-data-dir`
([the gateway](docs/reference/gateway.md)).

`localaws start` has localcloud open a session (by default, a one-node kind cluster it makes) and hand it to the
[AWS pack](docs/reference/pack.md), which installs the gateway there:

- **On Kubernetes:** a Deployment and a NodePort Service in namespace `localcloud-aws`, with the host port mapped to
  the node port. localcloud never touches `~/.kube/config`, and your current context stays where it was.
- **On Docker:** one container, `localcloud-aws`, publishing the port on `127.0.0.1`.

Turning services on and off is the gateway's own runtime selection, so it keeps the other services' resources. With
no docker, run the gateway binary itself (`gateway -listen :4566`). [Runtimes and
layout](docs/architecture/runtimes.md) has the details.

## Lambda

The gateway implements the Lambda Runtime API, the interface real Lambda gives a runtime, and runs each execution
environment as a child process of the gateway: a `provided` runtime runs the package's `bootstrap`, and Node.js and
Python functions run through the gateway's own runtime clients with the `node` and `python3` on its `PATH`. An
environment starts on a function's first invoke, stays warm for reuse, and stops after ten idle minutes, when the
function is updated or deleted, and when Lambda is disabled or the gateway stops. Function code sees
`AWS_ENDPOINT_URL` pointing at the gateway and test credentials, so an SDK in the function reaches the other
services with no configuration. Function output is in the `LogType: Tail` result, not yet in CloudWatch Logs.

Today this works best with the gateway as a plain process. Running functions as their own pods (with the public
Lambda base images, so a Linux `bootstrap` runs on any host) is the next step (#24). Until then, in the image only
`provided` functions with a Linux `bootstrap` can run, and on a Mac a plain-process gateway needs a `bootstrap`
built for macOS. The Node.js runtime does not bundle the AWS SDK as Lambda's does: package it with the function.

## EKS-shaped clusters (the eks module)

[kind-aws](https://github.com/blairham/kind-aws) lives on here as a second Go module,
`github.com/localcloud-io/localcloud-aws/eks` in [`eks/`](eks/): a kind cluster shaped like EKS (node groups with
EKS's labels, Pod Identity, the ECR and ALB stand-ins, metrics-server) and the data services (stand-ins for RDS,
ElastiCache, MSK, S3 and STS over real engines), as [cluster-providers](https://github.com/blairham/cluster-providers)
add-ons that install on any cluster and as a provider (`eks/provider`) that makes the kind cluster itself. Its
in-cluster processes run from the image `ghcr.io/localcloud-io/localcloud-aws-eks`, released with the gateway. Clusters
keep kind-aws's in-cluster names (namespace `kind-aws`, its labels and field manager), so a cluster made by kind-aws
keeps working, except for its S3 data: the S3 stand-in is this repository's gateway (one S3 per cluster, shared with
the localaws add-on when it is there), and SeaweedFS's buckets are not carried over. [docs/eks](docs/eks/stand-ins.md)
describes each stand-in. The kind-aws CLI is not part of it.

## Add-ons and the kind-aws provider

Each release also publishes three [cluster-providers](https://github.com/blairham/cluster-providers) plugins, signed
keylessly, for tools that install add-ons on a cluster (kind-compose's `backends.yaml`):

| Address | What it is |
|---|---|
| `localcloud-io/cluster/addon/localaws` | the gateway in a cluster, as the pack runs it on a Kubernetes session, with its engines if asked |
| `localcloud-io/cluster/addon/eks` | the eks module's cluster add-ons and data services on any cluster, from a `kind-aws.yml` |
| `localcloud-io/cluster/provider/kind-aws` | the eks module's provider: the kind cluster shaped like EKS |

```yaml
plugins:
  localcloud-io/cluster/addon/localaws: ">= 0.1, < 0.2"
  localcloud-io/cluster/addon/eks: ">= 0.1, < 0.2"
backends:
  local:
    cluster:
      provider: kind
      options:
        ports:
          - {hostPort: 4566, containerPort: 30566}   # the gateway
          # and 4510-4559 to 30510-30559 for the engines, one entry each
    addons:
      - name: localaws
        options: {engines: true, services: [s3, sqs, rds]}
      - name: eks
        options:
          namespace: shop
          config: |
            rds:
              - endpoint: orders-db.abc123.us-east-1.rds.amazonaws.com
                engine: postgres
                version: "17"
                masterUsername: app
                masterPassword: ${ORDERS_DB_PASSWORD}
            s3:
              buckets: [uploads]
```

A backend on the kind-aws provider needs no add-on for the cluster itself:

```yaml
plugins:
  localcloud-io/cluster/provider/kind-aws: ">= 0.1, < 0.2"
backends:
  eks-like:
    cluster:
      provider: kind-aws
```

On a cluster several projects share, each project's eks add-on can take `servicesOnly: true` (0.2 and later): it
installs and removes only that project's data services, in its namespace, and never the cluster add-ons.

A host verifies a plugin before it runs it. kind-compose trusts this organization's plugins once its configuration
says so:

```yaml
trust:
  - namespace: localcloud-io
    issuer: https://token.actions.githubusercontent.com
    identity: '^https://github\.com/localcloud-io/[^/]+/\.github/workflows/publish-plugin\.yml@refs/tags/'
    index: ghcr.io/localcloud-io/registry-index:latest
    indexIdentity: '^https://github\.com/localcloud-io/localcloud/\.github/workflows/index\.yml@refs/heads/main$'
```

The options, the outputs and what each refuses are in [the plugins' reference](docs/reference/plugins.md). The eks
add-on's S3 is this repository's gateway; with the localaws add-on on the same cluster, the two share one S3.

## Pointing tools at it

AWS SDKs and the AWS CLI read `AWS_ENDPOINT_URL` (`eval "$(localaws env)"`). For S3, use path-style addressing.
[Pointing tools at it](docs/reference/tools.md) has the details and a Terraform provider block.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | AWS started with `localaws start`, used from the AWS CLI, and stopped; and the gateway on its own |
| [Services](docs/reference/services.md) | every service and the operations it answers |
| [Pointing tools at it](docs/reference/tools.md) | SDKs, the AWS CLI and Terraform |
| [The AWS pack](docs/reference/pack.md) | its options, what it makes on Kubernetes and Docker, and conformance |
| [The gateway](docs/reference/gateway.md) | the binary's flags, environment and control API |
| [The plugins](docs/reference/plugins.md) | the localaws and eks add-ons and the kind-aws provider: options, outputs, trust |
| [Console](docs/reference/console.md) | the web console and what each page does |
| [EKS stand-ins](docs/eks/stand-ins.md) | the eks module's stand-ins (RDS, ElastiCache, MSK, Pod Identity) and its config file |
| [Runtimes and layout](docs/architecture/runtimes.md) | where the gateway runs, state, and the code layout |
| [Docs index](docs/README.md) | everything above, by kind |

The commands and their configuration are [localcloud](https://github.com/localcloud-io/localcloud)'s.

### Known gaps

- **Not released yet:** v0.0.0 is pending, so the install routes above other than from source do not work yet.
- **No security model, by design:** SigV4 signatures and credentials are never checked (S3 alone checks them,
  opt-in, with `-auth sigv4`), and IAM policies are stored but never enforced (nor IAM's permissions boundaries,
  OIDC/SAML providers, server certificates, service-linked roles or AWS managed policy documents).
- **No persistence:** state does not survive a restart, except S3's with `-data-dir`.
- **Within services:** KMS's imported key material, custom key stores, multi-Region keys, data key pairs and key
  agreement; S3 lifecycle, replication, object lock, notifications and websites; DynamoDB Streams; SQS's legacy query protocol; CloudWatch Logs Insights;
  EventBridge's Lambda targets and scheduled rules; Kinesis resharding and enhanced fan-out; EC2 instances, NAT
  gateways, elastic IPs, VPC endpoints and peering. [Services](docs/reference/services.md) lists the rest per
  service.
- **Lambda:** functions run as child processes of the gateway only, not yet as their own pods; no versions,
  aliases, layers, function URLs, image packages or event source mappings
  ([#24](https://github.com/localcloud-io/localcloud-aws/issues/24)).
- **Services not here yet** ([#5](https://github.com/localcloud-io/localcloud-aws/issues/5)): ECR next, then the rest of AWS.
- **RDS, ElastiCache and MSK engines** need a driver. On Docker, the pack option `engines: true` (the gateway's
  `-engines docker`) runs them as containers; it is off by default because it gives the gateway the Docker socket,
  root-equivalent access to the Docker host ([the gateway](docs/reference/gateway.md#engines-on-docker)). Docker
  engines serve plaintext only. On Kubernetes the same option (the gateway's `-engines kube`) runs them in the
  cluster through the eks stack, reached from the host on the port pool `4510-4559` once localcloud maps it
  ([engines on Kubernetes](docs/eks/engines.md)).
- **A restarted pod** runs the services it was first installed with until the next `localaws start`: changing
  services is a runtime change, which does not roll the pod.

## Tests

```sh
make test          # go test -race ./...
make conformance   # the AWS pack against localcloud's conformance suite, on this machine's docker
```

`internal/gateway/sdk_test.go` drives every service with the real AWS SDK for Go against an in-process gateway, and
fails on any SDK warning, such as a checksum it cannot verify. `awspack/` runs localcloud's pack conformance suite
in memory, against a fake Docker Engine API and against a fake Kubernetes clientset, each with a real gateway
behind it; unit tests cover the rest. No AWS account, network or docker is needed, and no test touches real AWS
state or your kubeconfig. CI also runs the console's browser tests (`make ui-test`, Playwright) and `make
conformance` on a real Docker daemon.

## Contributing

Contributions are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md), and this project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

The gateway is a test tool, not a secure store: anyone who can reach its port can read and change everything in it.
The pack publishes it on `127.0.0.1` only. Report vulnerabilities privately, never in a public issue: see
[SECURITY.md](SECURITY.md). Releases, the image and the pack are signed with cosign; see [Verifying a
release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
