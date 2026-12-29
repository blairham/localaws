# localaws

[![CI](https://github.com/localcloud-io/localcloud-aws/actions/workflows/ci.yml/badge.svg)](https://github.com/localcloud-io/localcloud-aws/actions/workflows/ci.yml)
[![CodeQL](https://github.com/localcloud-io/localcloud-aws/actions/workflows/codeql.yml/badge.svg)](https://github.com/localcloud-io/localcloud-aws/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/localcloud-io/localcloud-aws/badge)](https://scorecard.dev/viewer/?uri=github.com/localcloud-io/localcloud-aws)
[![Go Reference](https://pkg.go.dev/badge/github.com/localcloud-io/localcloud-aws/cmd/localaws.svg)](https://pkg.go.dev/github.com/localcloud-io/localcloud-aws/cmd/localaws)
[![Go version](https://img.shields.io/github/go-mod/go-version/localcloud-io/localcloud-aws)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**localaws** is AWS on your machine, on one port. It runs the AWS services applications use in a
[kind](https://kind.sigs.k8s.io) cluster, so tests and local development need no AWS account and no network, and the
same setup runs on any machine or CI runner with docker. Point any AWS SDK, the AWS CLI or Terraform at
`http://localhost:4566`, as you would LocalStack.

> [!NOTE]
> **Pre-release.** The first release, v0.0.0, is not out yet, so the Homebrew formula, the archives and the image
> below arrive with it; until then, build from source. Fourteen services answer today; see [Known gaps](#known-gaps)
> for what does not.

## Why

Code written for AWS is hard to test without AWS: a real account is slow, costs money and is shared, and mocks drift
from the wire format the SDKs actually speak. localaws answers the real APIs on one endpoint, in memory, so a test
suite or a laptop gets a fresh, private AWS in seconds and throws it away afterwards.

It holds itself to the SDK: every operation is proven by the real AWS SDK for Go, and an operation that is not
implemented returns the error the SDK expects rather than a made-up success. The server is stdlib-only Go, and it
runs in a kind cluster rather than a bare container, so the same setup works on any machine with docker, and with
no docker at all as a plain process.

## What works

| | |
|---|---|
| Storage and data | S3, DynamoDB, Secrets Manager, SSM Parameter Store |
| Messaging and events | SQS (standard and FIFO), SNS (delivering to SQS and HTTP), EventBridge (the full event pattern language, delivering to SQS and SNS), Kinesis Data Streams |
| Compute | Lambda functions from zip packages that really run (Node.js, Python and `provided` runtimes) |
| Identity and keys | IAM (stored, never enforced), KMS (real cryptography), STS |
| Networking and logs | EC2 networking (a default VPC in every region, VPCs, subnets, security groups, routing), CloudWatch Logs with filter patterns |
| Choosing services | Run only what a project needs (`.localaws.yaml`), and turn services on and off without a restart |
| Console | A web console at the endpoint, calling the same AWS APIs as any SDK |

Every operation each service answers is in [Services](docs/reference/services.md).

## Quick start

```sh
brew install localcloud-io/tap/localaws
localaws start                   # creates kind cluster "localaws", runs the gateway in it, publishes :4566
eval "$(localaws env)"           # AWS_ENDPOINT_URL=http://localhost:4566, test credentials, us-east-1

aws s3 mb s3://my-bucket
aws sqs create-queue --queue-name jobs
aws dynamodb list-tables
```

[Getting started](docs/getting-started.md) walks through it, and through the same without docker.

## Install

- **Homebrew:** `brew install localcloud-io/tap/localaws`, which installs [localcloud](https://github.com/localcloud-io/localcloud)
  with `localaws` as its alias (a bottle for macOS and Linux, or built from source).
- **Release archives:** linux and darwin, amd64 and arm64, on the
  [releases page](https://github.com/localcloud-io/localcloud-aws/releases), with a signed `checksums.txt`
  ([SECURITY.md](SECURITY.md) shows how to verify it).
- **Image:** `docker run -p 4566:4566 ghcr.io/localcloud-io/localcloud-aws`. `localaws start` pulls the image of its own
  version from there when this machine has none.
- **From source:** `make build image` gives `dist/localaws` and the `localaws:<version>` image, which `start`
  prefers over the published one.

## How it runs

One server answers every service on one port, routing each request by its `X-Amz-Target`, its SigV4 credential
scope or its query `Action`. Every resource lives in account `000000000000`, in the region the request is signed
for. Credentials are never checked. State is in memory: it is gone when localaws stops, or on `localaws reset`.

`localaws start` runs that server in one of two runtimes:

- **kind** (the default): a one-node kind cluster named `localaws`, with host port 4566 mapped to the gateway. It
  needs docker, but not the `kind` or `kubectl` binaries, and it never touches `~/.kube/config`: the cluster's
  kubeconfig is in localaws's state directory, and your current context stays where it was.
- **process** (`-runtime process`): the server on this machine, in the foreground or with `-d` in the background,
  for places without docker.

Only the services a project chooses are built: a `.localaws.yaml` at the project's root (`services: [s3, sqs]`),
`-services`, or your own defaults in `~/.config/localaws/config.yaml`; `localaws enable` and `disable` change the
set without a restart. [Runtimes and layout](docs/architecture/runtimes.md) has the details.

## Lambda

localaws implements the Lambda Runtime API, the interface real Lambda gives a runtime, and runs each execution
environment as a child process of the server: a `provided` runtime runs the package's `bootstrap`, and Node.js and
Python functions run through localaws's own runtime clients with the `node` and `python3` on the server's `PATH`.
An environment starts on a function's first invoke, stays warm for reuse, and stops after ten idle minutes, when
the function is updated or deleted, and when Lambda is disabled or localaws stops. Function code sees
`AWS_ENDPOINT_URL` pointing at localaws and test credentials, so an SDK in the function reaches the other services
with no configuration. Function output is in the `LogType: Tail` result, not yet in CloudWatch Logs.

Today this works with `-runtime process` and `serve`. Running functions as pods in the kind cluster (with the
public Lambda base images, so a Linux `bootstrap` runs on any host) is the next step (#24); until then, on a
Mac a `provided` function needs a `bootstrap` built for macOS, and under the kind runtime only `provided`
functions with a Linux `bootstrap` can run. The Node.js runtime does not bundle the AWS SDK as Lambda's does:
package it with the function.

## Pointing tools at it

AWS SDKs and the AWS CLI read `AWS_ENDPOINT_URL` (`eval "$(localaws env)"`). For S3, use path-style addressing.
[Pointing tools at it](docs/reference/tools.md) has the details and a Terraform provider block.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | localaws started, used from the AWS CLI, and stopped, in kind and without docker |
| [Services](docs/reference/services.md) | every service and the operations it answers |
| [Pointing tools at it](docs/reference/tools.md) | SDKs, the AWS CLI and Terraform |
| [Command line](docs/reference/cli.md) | every command, `start`'s flags, the environment variables |
| [Configuration](docs/reference/configuration.md) | `.localaws.yaml` and your own defaults |
| [Console](docs/reference/console.md) | the web console and what each page does |
| [Runtimes and layout](docs/architecture/runtimes.md) | the kind and process runtimes, state, and the code layout |
| [Docs index](docs/README.md) | everything above, by kind |

### Known gaps

- **Not released yet:** v0.0.0 is pending, so the install routes above other than from source do not work yet.
- **No security model, by design:** SigV4 signatures and credentials are never checked, and IAM policies are stored
  but never enforced (nor IAM's permissions boundaries, OIDC/SAML providers, server certificates, service-linked
  roles or AWS managed policy documents).
- **No persistence:** state does not survive a restart.
- **Within services:** KMS's imported key material, custom key stores, multi-Region keys, data key pairs and key
  agreement; S3 object versioning; DynamoDB Streams; SQS's legacy query protocol; CloudWatch Logs Insights;
  EventBridge's Lambda targets and scheduled rules; Kinesis resharding and enhanced fan-out; EC2 instances, NAT
  gateways, elastic IPs, VPC endpoints and peering. [Services](docs/reference/services.md) lists the rest per
  service.
- **Lambda:** functions run as child processes only, not yet as pods in the kind cluster; no versions, aliases,
  layers, function URLs, image packages or event source mappings
  ([#24](https://github.com/localcloud-io/localcloud-aws/issues/24)).
- **Services not here yet** ([#5](https://github.com/localcloud-io/localcloud-aws/issues/5)): ECR next, then the rest of AWS;
  RDS, ElastiCache and MSK control planes are to come from kind-aws
  ([#6](https://github.com/localcloud-io/localcloud-aws/issues/6)).
- **The user config's `cluster:`** is read by `start` only; `stop` and `logs` need `-cluster` or `LOCALAWS_CLUSTER`
  ([#48](https://github.com/localcloud-io/localcloud-aws/issues/48)).

## Tests

```sh
make test     # go test -race ./...
```

`internal/gateway/sdk_test.go` drives every service with the real AWS SDK for Go against an in-process gateway, and
fails on any SDK warning, such as a checksum it cannot verify; unit tests cover the rest. No AWS account, network or
docker is needed, and no test touches real AWS state or your kubeconfig. CI also runs the console's browser tests
(`make ui-test`, Playwright).

## Contributing

Contributions are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md), and this project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

localaws is a test tool, not a secure store: anyone who can reach its port can read and change everything in it.
Report vulnerabilities privately, never in a public issue: see [SECURITY.md](SECURITY.md). Releases are signed with
cosign; see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
