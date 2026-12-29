# AGENTS.md: localcloud-aws

Guidance for AI coding agents working in this repository. `CLAUDE.md` imports this file.

## Project overview

**localcloud-aws** runs AWS services on one port (4566), in memory, for tests and local development, as LocalStack does. Point any AWS SDK, the AWS CLI or Terraform at `http://localhost:4566`. It is [localcloud](https://github.com/localcloud-io/localcloud)'s AWS pack: localcloud (and its `localaws` alias) is the CLI, and this repository holds the gateway (the server and its image) and the pack (the plugin that installs it on a Kubernetes or Docker session). There is no CLI here.

- Module path: `github.com/localcloud-io/localcloud-aws`, Go 1.27 (pinned in `.tool-versions`; move it and `go.mod`'s `go` directive together).
- The **server** (`internal/gateway` and the services under it) is **stdlib only**; `go list -deps ./internal/gateway` must show no k8s package. Only the pack (`awspack/`, `cmd/pack`) imports client-go. The AWS SDK is a test dependency: the SDK tests are what prove the wire format.
- The pack implements `github.com/localcloud-io/localcloud/pack`'s contract and must pass its conformance suite. The contract is v0 until a second pack passes it: a change it needs is a localcloud change first.
- Coverage grows by hand-writing services in priority order (decided 2026-12-25), not by generating them from the Smithy models. The kind-aws `addons/awsapi` gateway (RDS, ElastiCache, MSK control planes over real engines) is to be folded in here.
- Changing the services an installation runs is the gateway's runtime selection (`POST /_localaws/services`), never a pod roll or a new container: only a new image (or, on Docker, a new port or endpoint) replaces the gateway. `TestKubeDoesNotRollThePodForAChangeOfServices` and `TestDockerKeepsTheContainerForAChangeOfServices` hold it.
- Account `000000000000`; the region is the one a request is signed for (default `us-east-1`); credentials are never checked.

## Quick reference

```sh
make build        # -> dist/gateway and dist/pack
make test         # go test -race ./...
make run          # build, then the gateway in the foreground on :4566
make image        # docker build, tagged localcloud-aws:dev
make conformance  # make image, then the pack against localcloud's conformance suite on this machine's docker
make ui           # build the web console (web/, needs Node) into internal/console/dist; then make build embeds it
make ui-dev       # the console from Vite with hot reload, against a gateway on :4566
make ui-test      # the console's browser tests (web/e2e, Playwright) against a real gateway on :4610; PLAYWRIGHT_CHANNEL=chrome uses your Chrome
go test ./internal/gateway -run TestDynamoDB -v
```

## Layout

```
cmd/gateway/          the server's main: -listen, -services, -log-format, -quiet; what the image runs
cmd/pack/             the AWS pack's plugin main (ghcr.io/localcloud-io/cloud/aws/pack, family cloud-pack-aws)
awspack/              the pack: Info/Install/Status/Access/Reset/Uninstall; kube.go (namespace localcloud-aws, Deployment and NodePort Service, the API server's service proxy), docker.go (the Docker Engine API, container localcloud-aws on 127.0.0.1)
internal/gateway/     the edge router; sdk_test.go drives every service with the real AWS SDK for Go
internal/console/     serves the embedded web console at / to browsers (IsPageLoad), assets under /_localaws/ui/; a placeholder when unbuilt
web/                  the console: React + Cloudscape + AWS SDK v3, calling the real APIs on the same origin
internal/awsproto/    shared wire formats: JSON and query/XML protocols and errors, aws-chunked bodies, IDs, ARNs
internal/s3/          REST-XML
internal/sqs/         JSON protocol (what current SDKs speak; the old query protocol is not served)
internal/sns/         query protocol; delivers to sqs in-process and to http(s) endpoints
internal/events/      JSON (AWSEvents); EventBridge: buses, rules, targets; delivers to sqs and sns in-process through the gateway's deliverEvent
internal/eventpattern/ EventBridge's event pattern language: Parse validates (InvalidEventPatternException), Match tests an event
internal/kinesis/     JSON (Kinesis_20131202); streams, shards (records.go: hash routing, iterators, GetRecords, retention), tags
internal/ec2/         EC2 query protocol (its own: no .member, no Result element, <item> lists, <Response><Errors>); networking per region (region.go: default VPC, zones), vpcs.go, securitygroups.go, routing.go (gateways, route tables, ACLs, tags)
internal/dynamodb/    JSON; value.go (attribute values), expr.go (expression parser and evaluator)
internal/iam/         query protocol; global (no region in ARNs); principals.go, policies.go; nothing is enforced
internal/kms/         JSON (TrentService); real crypto in crypto.go (the "lkms" ciphertext format names its key); grants.go
internal/lambda/      REST-JSON; runtime.go is the Lambda Runtime API and the pools of execution environments; executor.go runs them (ProcessExecutor: child processes, with the embedded bootstrap/ runtime clients for Node.js and Python)
internal/logs/        JSON (Logs_20140328); filter.go is the filter-pattern engine (terms, %regex%, JSON); filters.go stores metric and subscription filters
internal/secretsmanager/, internal/ssm/, internal/sts/
internal/engines/     the Engines interface the data services (RDS, ...) run real engines through: Ensure, Status, Restart, Delete; None (no driver: every Create is refused, saying what is missing) and Fake (tests); stdlib only, a driver is handed in with gateway.WithEngines
internal/rds/         query protocol; DB instances over engines (instances.go), subnet and parameter groups (groups.go, stored), engine versions (versions.go)
internal/elasticache/ query protocol; replication groups (cluster mode disabled) and single-node cache clusters over engines (caches.go), subnet groups and tags (elasticache.go), engine versions (versions.go)
internal/kafka/       MSK, REST-JSON (signing name kafka); provisioned clusters over engines, v1 and v2 (clusters.go), configurations passed to the engine as server.properties, Kafka versions and tags (kafka.go)
```

A data service keeps its control-plane state itself and reports the engine's status (creating, then available), never
an assumed one. Its constructor starts nothing; Create starts an engine, and Close (disable, reset) deletes them all.
Each such service also gets a control-plane probe in `awspack/probes_test.go`, which the `Pack conformance` job runs
against the image.

## Adding a service or an operation

1. Routing: `gateway.serviceOf` picks the service from `X-Amz-Target` (JSON protocols), the SigV4 credential scope, or the query `Action`. A new JSON service adds its target prefix to `targetPrefixes`; every service is added to `Services`, and its constructor to `Gateway.build`.
2. JSON services embed `awsproto.JSONService` and register `Ops`; query services embed `awsproto.QueryService`. Return `*awsproto.Error` with the code the SDK matches on (check the SDK's `types` package for the error shape).
3. Add a case to `internal/gateway/sdk_test.go` using the real SDK client. The test logger fails on any SDK warning (unverifiable checksums, for one).

Services run only when enabled (the gateway's `-services` or `LOCALAWS_SERVICES`, the pack's Install request, or `localaws enable` at runtime), and `Gateway.build` is the only place a service is made. A service with heavy backing resources (function pods, a registry, a database engine) must start them in its constructor or on first use, never at gateway start, and release them when disabled, so a project that does not use it never pays for it.

## The console

- Built with Vite into `internal/console/dist` (gitignored except `.keep`, which keeps `go:embed` valid in an unbuilt tree). `go build` never needs Node.
- It uses only public AWS APIs through the AWS SDK for JavaScript, never a private localaws endpoint other than `/_localaws/health`, `/_localaws/services` and `/_localaws/reset`. A console page for a service is also a demonstration that the service's wire format works from the JS SDK.
- It is localaws's console: Cloudscape for the familiar look, but no AWS logo, trademarks or "AWS Management Console" naming.
- It lives at `/` for an unsigned browser `GET /` that accepts HTML (`console.IsPageLoad`); signed requests are S3. Routes are fragments (`/#/...`) so the server never sees a console path, and `/_localaws/ui/<route>` redirects to `/#/<route>`.
- A new page: add its route in `web/src/App.tsx`. A new service also gets an entry in `web/src/services.ts`, the catalog the top bar's search and Services panel, the All services page, the service's own side navigation, its overview page (`/#/<id>`, with resource counts) and the Console Home widgets all read; give each section a `list` of its resources (name and detail route): the counts and the search's "Resources in <region>" come from it. A list page is a `ResourceTable` (`web/src/ResourceTable.tsx`): give each column a `value` to make it filterable and sortable, and put actions on the selection in `actions`, not header buttons. Add its main flow to `web/e2e` too: the `Console` CI job drives every service's page in Chromium, each test starting from a reset localaws. Assert on what only the API's answer can put on the page, never on text the page already shows (a Lambda handler's source holds its own return value).

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every `.go` file.
  American English, no em dashes in prose.
- Conventional Commit PR titles (the `PR title` check), work on a branch and open a PR, squash-merge, signed
  commits. CONTRIBUTING.md has the details a contributor needs.
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`, `.yamllint.yml`,
  `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and CodeQL workflows) are
  rendered by `blairham/.github`'s `baseline sync -repo localcloud-aws -overrides <localcloud-io/.github>/overrides`;
  never hand-edit them. localcloud-io/.github's `repos.yml` lists this repository for the weekly drift check.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test, Fuzz) and `go-image.yml`
  (the Dockerfile's default, from-source stage); its checks report as `CI / <job>` and `Image / Build image`.
  Its own `Console` job runs the console's Playwright tests (`make ui-test`), and `Pack conformance` runs
  `make conformance` on the runner's docker and fails unless both modes (in process and dialed) ran.
- `publish-plugin.yml` publishes `cmd/pack` at each `vX.Y.Z` release as the registry plugin
  `localcloud-io/cloud/aws/pack`, signed keylessly as that workflow at the tag, then asks
  localcloud-io/localcloud to rebuild its plugin index (`plugin-released`).
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z` pull
  request tags and calls `release.yml`, which runs `go-release.yml` with GoReleaser (`.goreleaser.yaml`):
  linux and darwin archives, a signed `checksums.txt` and provenance, the image
  `ghcr.io/localcloud-io/localcloud-aws:<version>` from the Dockerfile's `release` stage (the one the pack of
  the same version installs by default). No Homebrew formula: `localaws` is localcloud's alias, in
  `localcloud-io/homebrew-tap`. The first release is `v0.0.0`.
- The repository needs the same settings as the other release-please repos: the `RELEASE_APP_CLIENT_ID`
  variable and the `RELEASE_APP_PRIVATE_KEY` secret of the org's own `localcloud-release` App (never an App
  of a personal account), private vulnerability reporting, and a `main` ruleset
  requiring the CI, Image, CodeQL and PR title checks.

## Testing

- `go test -race ./...` needs no AWS account, no network and no docker: the SDK tests talk to an in-process
  gateway. They never touch real AWS state or the real kubeconfig.
- A new operation needs a case in `internal/gateway/sdk_test.go` with the real SDK client; a bug fix, the
  test that would have caught it.
