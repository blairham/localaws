# AGENTS.md: localcloud-aws

Guidance for AI coding agents working in this repository. `CLAUDE.md` imports this file.

## Project overview

**localcloud-aws** runs AWS services on one port (4566), in memory, for tests and local development, as LocalStack does. Point any AWS SDK, the AWS CLI or Terraform at `http://localhost:4566`. It is [localcloud](https://github.com/localcloud-io/localcloud)'s AWS pack: localcloud (and its `localaws` alias) is the CLI, and this repository holds the gateway (the server and its image) and the pack (the plugin that installs it on a Kubernetes or Docker session). There is no CLI here.

- Module path: `github.com/localcloud-io/localcloud-aws`, Go 1.27 (pinned in `.tool-versions`; move it and `go.mod`'s `go` directive together).
- The **server** (`internal/gateway` and the services under it) is **stdlib only**; `go list -deps ./internal/gateway` must show no k8s package. Only the pack (`awspack/`, `cmd/pack`) and `cmd/gateway` (for `-engines kube`, through the eks module's `eks/engines`, adapted to `internal/engines` in `cmd/gateway/kube.go`) import client-go. The AWS SDK is a test dependency: the SDK tests are what prove the wire format.
- The pack implements `github.com/localcloud-io/localcloud/pack`'s contract and must pass its conformance suite. The contract is v0 until a second pack passes it: a change it needs is a localcloud change first.
- Coverage grows by hand-writing services in priority order (decided 2026-12-25), not by generating them from the Smithy models. The kind-aws `addons/awsapi` gateway (RDS, ElastiCache, MSK control planes over real engines) is to be folded in here.
- Changing the services an installation runs is the gateway's runtime selection (`POST /_localaws/services`), never a pod roll or a new container: only a new image (or, on Docker, a new port or endpoint) replaces the gateway. `TestKubeDoesNotRollThePodForAChangeOfServices` and `TestDockerKeepsTheContainerForAChangeOfServices` hold it.
- Account `000000000000`; the region is the one a request is signed for (default `us-east-1`); credentials are never checked, except by S3 with `-auth sigv4` (opt-in). S3 keeps its state on disk with `-data-dir`; everything else is in memory.
- S3 must stay at parity with the SeaweedFS kind-aws ran (the eks module's S3 stand-in is this gateway now): `internal/s3/parity` is the suite, and CI's `S3 parity` job runs it against the built gateway and SeaweedFS at kind-aws's pinned image (`internal/s3/parity/run.sh`). A new S3 behavior gets a parity case; a case SeaweedFS itself fails is skipped on the oracle alone, with the reason.
- SigV4 verification and IAM policy evaluation are never written here: they come from localiam's `verify` and `policy` packages, behind `s3.Authenticator` (`internal/s3/auth_localiam.go` is the one file that wires them).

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
make image-eks    # the eks image (Dockerfile target eks), tagged localcloud-aws-eks:dev
make e2e-eks      # make image-eks, then the eks module against real kind and k3s clusters (LOCALCLOUD_EKS_E2E=1)
make plugins      # dist/plugins/{localaws,eks,kind-aws}, the cluster-providers plugins (make build makes them too)
make e2e-plugins  # the images and plugins, then the plugins on scratch kind clusters (CI's E2E (kind))
go test ./internal/gateway -run TestDynamoDB -v
(cd eks && go test ./stack -run TestDefaultInstanceIsUnchanged)
```

`make build`, `test`, `vet` and `tidy` run both modules (`MODULES`); `go test ./...` at the root reaches only the
root one.

## Layout

```
cmd/gateway/          the server's main (and `gateway forward`, the eks S3 stand-in's TCP forward to a shared gateway): -listen, -services, -log-format, -quiet, -data-dir, -auth, -auth-config, -engines none|docker|kube, -docker-socket, -engines-owner, the kube driver's -engines-namespace, -engines-state-namespace, -engines-host-ports, -engines-node-ports, -engines-host-address; kube.go adapts eks/engines to internal/engines; what the image runs
cmd/pack/             the AWS pack's plugin main (ghcr.io/localcloud-io/cloud/aws/pack, family cloud-pack-aws)
plugins/localaws/     the localaws add-on's plugin main (localcloud-io/cluster/addon/localaws, cluster-providers' protocol): serve.Addon(awspack.AddonDriver)
awspack/              the pack: Info/Install/Status/Access/Reset/Uninstall; addon.go (the localaws cluster-providers add-on: the kube backend in its own namespace, labeled with the host's owner, outputs from the options alone); kube.go (namespace localcloud-aws, Deployment and NodePort Service, the API server's service proxy), kubeengines.go (engines=true on Kubernetes: the engines' namespace, the gateway's ServiceAccount and Roles, cert-manager), docker.go (the Docker Engine API, container localcloud-aws on 127.0.0.1)
internal/gateway/     the edge router; sdk_test.go drives every service with the real AWS SDK for Go
internal/console/     serves the embedded web console at / to browsers (IsPageLoad), assets under /_localaws/ui/; a placeholder when unbuilt
web/                  the console: React + Cloudscape + AWS SDK v3, calling the real APIs on the same origin
internal/awsproto/    shared wire formats: JSON and query/XML protocols and errors, aws-chunked bodies, IDs, ARNs
internal/s3/          REST-XML; store.go (in memory, or on disk with -data-dir), body.go (aws-chunked, checksums), auth.go (the Authenticator interface, IAM actions per request), authconfig.go (-auth-config), authreload.go (re-reading it; -auth auto's one-way lock), listing.go, multipart.go
internal/s3/parity/   the S3 parity suite (real SDK, in process or against S3_PARITY_ENDPOINT); run.sh drives CI's targets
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
internal/engines/     the Engines interface the data services (RDS, ...) run real engines through: Ensure, Status, Restart, Delete; None (no driver: every Create is refused, saying what is missing) and Fake (tests); ErrUnsupported (a spec a driver refuses, answered as a bad request); stdlib only, a driver is handed in with gateway.WithEngines
internal/engines/docker/ the Docker driver (-engines docker): the Docker Engine API on a unix socket, stdlib only (never awspack's client); containers of pinned official images (images.go), labeled with the owner, a volume per node, ports on 127.0.0.1; readiness probes per protocol (probe.go); plaintext only; unit tests against a fake Engine API (fake_test.go), and e2e_test.go (build tag enginese2e) for the `Engines (docker)` CI job
internal/rds/         query protocol; DB instances over engines (instances.go), subnet and parameter groups (groups.go, stored), engine versions (versions.go)
internal/elasticache/ query protocol; replication groups (cluster mode disabled) and single-node cache clusters over engines (caches.go), subnet groups and tags (elasticache.go), engine versions (versions.go)
internal/kafka/       MSK, REST-JSON (signing name kafka); provisioned clusters over engines, v1 and v2 (clusters.go), configurations passed to the engine as server.properties, Kafka versions and tags (kafka.go)
eks/                  the eks module (github.com/localcloud-io/localcloud-aws/eks): kind-aws, below
docs/eks/             the eks module's reference: the stand-ins, kind-aws.yml, Pod Identity, RDS, ElastiCache, MSK
```

A data service keeps its control-plane state itself and reports the engine's status (creating, then available), never
an assumed one. Its constructor starts nothing; Create starts an engine, and Close (disable, reset) deletes them all.
Each such service also gets a control-plane probe in `awspack/probes_test.go`, which the `Pack conformance` job runs
against the image.

**Engines on Docker are opt-in and must stay so.** The pack's `engines: true` (the gateway's `-engines docker`)
mounts the Docker socket into the gateway and runs it as root in its container: root-equivalent access to the Docker
host. Never make it a default, and keep the warning in `docs/reference/pack.md` and `docs/reference/gateway.md`. A
change of `engines` replaces the gateway's container (the socket mount is set at creation); a change of services
still never does.

**Engines on Kubernetes** (the same option; the gateway's `-engines kube`, `eks/engines`) run as a services instance
of the eks stack in `localcloud-aws-engines`, made from the driver's state Secret alone. The gateway's identity is
namespaced Roles only (`awspack/kubeengines.go`, every rule listed in `docs/reference/pack.md`): keep it that way, and
document any rule you add there. cert-manager, the one cluster-wide thing, is the pack's to install with the
session's identity. The host port pool (4510-4559, NodePorts 30510-30559) is approved; `docs/eks/engines.md` has the
design.

## The eks module

`eks/` is [kind-aws](https://github.com/blairham/kind-aws) (copied without history at its 541fde6), a Go module of its
own: a kind cluster shaped like EKS, and the data services (RDS, ElastiCache, MSK, S3 and STS stand-ins over real
engines) for any cluster. go.work joins it to the root module. The root module requires it (with
`replace => ./eks`, so the image's `GOWORK=off` build uses this tree) for `cmd/gateway` and `awspack` only; the eks
module never requires the root, and `internal/gateway` never imports it. Release-please versions it with the root
(`linked-versions`), tagged `eks/vX.Y.Z` beside the root's `vX.Y.Z`. Its packages:

```
eks/                  the root package (package eks): cluster-providers add-ons on a cluster.Session. Cluster (the
                      cluster add-ons, from a whole config.Parse file and the image) and Services (the data services
                      as a namespaced instance, from config.ParseServices); outputs.go is what a project sees,
                      pinned by TestServicesAddonOutputsAreStable and testdata/services-outputs.golden.json;
                      driver.go is both as one add-on driver (name eks) for the plugin, or with servicesOnly the
                      instance alone, refusing what it would install cluster-wide (stack.MissingForServices)
eks/plugins/          the plugin mains: eks (localcloud-io/cluster/addon/eks) and kind-aws
                      (localcloud-io/cluster/provider/kind-aws), each defaulting to the eks image of its version
eks/config/           kind-aws.yml: every section, AWS's rules (cited), the engine versions with their pinned images
eks/stack/            every add-on's objects, server-side applied (field manager kind-aws); the services layer
                      (engines.go: ApplyServices, RemoveServices, StandIns, WithAssociationsLease for eks/engines)
eks/engines/          the gateway's Kubernetes engines driver (-engines kube): a spec becomes a services file entry
                      (translate.go, pinned by testdata/services.golden.json), kept in a Secret and applied as one
                      instance; readiness from the workloads; NodePorts from the host port pool (ports.go)
eks/podidentity/      the Pod Identity webhook and agent, stateless per-pod sessions, trusting the CAs in a pod
eks/alb/              the ALB stand-in's router; eks/kube/ the client helpers
eks/provider/         kind-aws as a cluster-providers provider (Driver name kind-aws): Ensure, Grant, sessions
eks/internal/         lifecycle (create, install, delete beside kind), cluster (kind and node groups), lb (the
                      load balancer controller and proxies), registry, docker, eksaddon (EKS's CoreDNS add-on), s3sync
eks/cmd/eks/          the eks image's entrypoint: webhook, agent, alb, ca-bundle, lb-controller, proxy
eks/e2e/              the add-ons on real kind and k3s clusters, and plugins_test.go: the three plugins through
                      cluster-providers' runtime (skips unless LOCALCLOUD_EKS_E2E=1); clusters named scratch-lca-e2e*
```

Rules, condensed from kind-aws's (its AGENTS.md at 541fde6 has the long form of each):

- **In-cluster identities never change.** The namespace `kind-aws`, labels and annotations
  (`app.kubernetes.io/managed-by=kind-aws`, `kind-aws.blairham.github.io/trust-ca`), the field manager, CoreDNS block
  markers, the `hosts.toml` marker, ClusterIssuer `kind-aws-ca`, load balancer classes, container names and the add-on
  names are what existing clusters and EKS's CoreDNS add-on hold: a rename strands them. The same goes for
  `cmd/eks`'s process names and flags, which manifests and containers pass as arguments.
- **The image** is `ghcr.io/localcloud-io/localcloud-aws-eks:<version>`, released with the gateway; a development
  build uses `localcloud-aws-eks:dev` (`lifecycle.DefaultImage`, from the eks module's version in the build).
- **Library rules** (the add-ons and the provider): read no file and no environment variable beyond what the caller
  passes (`config.LoadWithEnv`, `Settings.Env`), write nothing to the process's streams, never touch the user's
  kubeconfig or current context, verify the API server's certificate, and remove only what they made (cert-manager
  and metrics-server only when kind-aws's field manager applied them).
- **Shared code stays cloud-neutral** (Instance, endpoints, CoreDNS sections, CA, state); AWS-specific code is named
  as AWS, and the AWS side of EKS's CoreDNS store is injected (`internal/eksaddon`).
- **`stack.DefaultInstance()` stays byte-identical** (`TestDefaultInstanceIsUnchanged`): a changed object fails every
  existing cluster's next install. Every data service's names reach CoreDNS through `dataEndpoints`, one managed
  block; a new data service's objects carry its `app.kubernetes.io/component` label (`serviceComponents`).
- **Pod Identity fails closed** (`failurePolicy: Fail`; an error deciding on a pod refuses it). An association has no
  static keys; session credentials derive from the session JWT (SeaweedFS's format, which localiam verifies for the S3
  stand-in, the STS stand-in and RDS IAM), so never change the derivation alone. The
  webhook and agent read their config from the `pod-identity` Secret per request. A runtime association change
  restarts nothing (`TestAnAssociationChangeRestartsNothing`).
- **The ECR stand-in replaces the registry, never fronts it**; trusting the CA on the host is never automatic.
- MSK runs, routes and reports from `File.AllMSK()`, never `File.MSK`.
- **The S3 stand-in is this repository's gateway** (`stack/s3.go`: `ghcr.io/localcloud-io/localcloud-aws:<eks version>`,
  `localcloud-aws:dev` for a development build, `s3.image` to override), `-auth sigv4` over an auth config in the
  `s3-config` Secret that it reloads, so a grant change rolls nothing. **One S3 per cluster**: with the localaws add-on
  present (`stack/localaws.go`), eks runs a `forward` behind its unchanged `s3` Service and merges its auth config
  into the add-on's `s3-auth` Secret; that gateway's S3 (`-auth auto`) then stays locked until the last instance's
  uninstall opens it explicitly. Never let a missing file reopen it.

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

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test, Fuzz; both modules, through
  `make test`) and `go-image.yml` (the Dockerfile's default, from-source stage, then its `eks` stage); its checks
  report as `CI / <job>` and `Image / Build image`. The pre-commit config names both modules because the baseline
  renders it from go.work.
  Its own `Console` job runs the console's Playwright tests (`make ui-test`), and `Pack conformance` runs
  `make conformance` on the runner's docker and fails unless both modes (in process and dialed) ran.
  `Engines (docker)` runs the gateway with `-engines docker` on the runner's daemon and drives RDS Postgres,
  ElastiCache Valkey and a three-broker MSK cluster with the real SDK (`internal/engines/docker/e2e_test.go`); it
  fails unless all three cases ran and nothing with its owner label is left.
  `S3 parity` runs `internal/s3/parity/run.sh` against the gateway built from the tree and against SeaweedFS,
  and fails unless cases (the restart case among them) passed against each.
  `Plugin artifacts` builds every plugin for each platform and publishes it to a local layout with a throwaway key.
  `E2E (kind)` runs `make e2e-plugins`'s test (the three cluster-providers plugins on scratch kind clusters) and
  `E2E (eks module)` the eks module's `TestClusterAddonOnPlainKind`, `TestS3OnPlainKind` (eks alone, and eks with
  localaws as one store) and the provider's `TestConformance`; each fails
  unless every case passed and no `scratch-lca-e2e` container is left.
- `publish-plugin.yml` publishes, from one matrix at each `vX.Y.Z` release, `cmd/pack`
  (`localcloud-io/cloud/aws/pack`), `plugins/localaws` (`localcloud-io/cluster/addon/localaws`), `eks/plugins/eks`
  (`localcloud-io/cluster/addon/eks`) and `eks/plugins/kind-aws` (`localcloud-io/cluster/provider/kind-aws`), signed
  keylessly as that workflow at the tag, then asks localcloud-io/localcloud to rebuild its plugin index
  (`plugin-released`). A new plugin also needs an entry in localcloud's `catalog.yaml` to be listed.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z` pull
  request tags and calls `release.yml`, which runs `go-release.yml` with GoReleaser (`.goreleaser.yaml`):
  linux and darwin archives, a signed `checksums.txt` and provenance, the image
  `ghcr.io/localcloud-io/localcloud-aws:<version>` from the Dockerfile's `release` stage (the one the pack of
  the same version installs by default), and the eks image `ghcr.io/localcloud-io/localcloud-aws-eks:<version>`
  from its `eks-release` stage. No Homebrew formula: `localaws` is localcloud's alias, in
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
- The eks module's unit tests need no cluster; its add-ons are proved on real clusters. `eks/e2e`
  (`TestClusterAddonOnPlainKind`, `TestClusterAddonOnK3s`) and `eks/provider`'s `TestConformance`
  (cluster-providers' suite) skip unless `LOCALCLOUD_EKS_E2E=1`; CI runs them (`E2E (eks module)`, `E2E (kind)`).
  Locally, `make e2e-eks` and `make e2e-plugins` need docker and kind and make and delete their own clusters.
