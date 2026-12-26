# localaws

AWS on your machine, on one port. localaws runs the AWS services applications use in a
[kind](https://kind.sigs.k8s.io) cluster, so tests and local development need no AWS account and no network, and the
same setup runs on any machine or CI runner with docker. Point any AWS SDK, the AWS CLI or Terraform at
`http://localhost:4566`, as you would LocalStack.

```sh
brew install blairham/tap/localaws
localaws start                   # creates kind cluster "localaws", runs the gateway in it, publishes :4566
eval "$(localaws env)"           # AWS_ENDPOINT_URL=http://localhost:4566, test credentials, us-east-1

aws s3 mb s3://my-bucket
aws sqs create-queue --queue-name jobs
aws dynamodb list-tables
```

## Install

- **Homebrew:** `brew install blairham/tap/localaws` (a bottle for macOS and Linux, or built from source).
- **Release archives:** linux and darwin, amd64 and arm64, on the
  [releases page](https://github.com/blairham/localaws/releases), with a signed `checksums.txt`
  ([SECURITY.md](SECURITY.md) shows how to verify it).
- **Image:** `docker run -p 4566:4566 ghcr.io/blairham/localaws`. `localaws start` pulls the image of its own
  version from there when this machine has none.
- **From source:** `make build image` gives `dist/localaws` and the `localaws:<version>` image, which `start`
  prefers over the published one.

## Services

| Service | Operations |
| --- | --- |
| **S3** | Buckets (create, delete, head, list, location); objects (put, get with ranges and conditions, head, delete, copy, batch delete); ListObjects v1 and v2 with prefixes, delimiters and pagination; multipart uploads (including UploadPartCopy); presigned URLs; object tagging; bucket policy, versioning, tagging, CORS, lifecycle, encryption and other subresources stored as put |
| **SQS** | Standard and FIFO queues; send, receive, delete (single and batch); visibility timeouts; delays; long polling; message attributes; dead-letter redrive; purge; tags |
| **SNS** | Topics (standard and FIFO); subscriptions to SQS queues and HTTP/HTTPS endpoints; raw delivery; filter policies (attributes or body); publish and publish batch; tags |
| **DynamoDB** | Tables with hash and range keys; global and local secondary indexes; Put/Get/Update/Delete with condition expressions; Query and Scan with key conditions, filters, projections, pagination and parallel segments; batch write and get; TransactWriteItems and TransactGetItems; TTL; tags |
| **IAM** | Users (with paths, renames and tags); access keys (two per user, active/inactive); groups and membership; roles (trust policy, description, max session, tags); instance profiles; managed policies with up to five versions and a default; attach/detach to users, groups and roles, including any AWS managed policy ARN; inline policies; ListEntitiesForPolicy; Marker/MaxItems pagination; the delete ordering IAM enforces (DeleteConflict). Policies are stored, never enforced |
| **KMS** | Real cryptography: symmetric keys (AES-256-GCM, encryption context bound, ciphertexts decrypt without a KeyId, rotation keeps old material); RSA encrypt/decrypt (OAEP) and sign/verify (PSS, PKCS#1 v1.5); ECDSA P-256/384/521 sign/verify; HMAC keys (GenerateMac, VerifyMac); GetPublicKey; data keys and GenerateRandom; ReEncrypt; aliases, including AWS managed `alias/aws/*` keys made on first use; enable, disable, scheduled deletion; key policies, rotation (yearly or on demand), grants and tags. Policies and grants are stored, never enforced |
| **Lambda** | Functions from zip packages that really run: Node.js 18-22, Python 3.9-3.13 and `provided` (a `bootstrap`) runtimes, through the Lambda Runtime API; create, get, list, update code and configuration, delete; Invoke (RequestResponse, Event, DryRun) with `LogType: Tail`, handled and unhandled function errors, timeouts (`Task timed out after N seconds`) and init errors; environment variables; `AWS_ENDPOINT_URL` set so function code reaches localaws; warm environments reused, up to 10 at once per function; tags. See [Lambda](#lambda) for how functions run |
| **CloudWatch Logs** | Log groups (retention, KMS key, class, tags) and streams; PutLogEvents (sorted on arrival; events over 14 days old, past retention or 2 hours ahead are refused by index, as AWS does); GetLogEvents from the head or the tail, with forward and backward tokens that end the SDK paginator; FilterLogEvents across streams with filter patterns: terms, "phrases", `?alternatives`, `-exclusions`, `%regex%` and JSON (`{ $.level = "error" && $.ms > 100 }`); TestMetricFilter; metric and subscription filters, stored but publishing and delivering nothing. Space-delimited patterns and Logs Insights queries are not supported, and retention is not enforced on stored events |
| **Secrets Manager** | Create, get, put, update, describe, list (with filters), delete with recovery window, restore; versions and staging labels; binary secrets; tags; random passwords |
| **SSM Parameter Store** | String, StringList, SecureString; versions and `name:N` selectors; history; GetParametersByPath (recursive, paginated); describe with filters; tags |
| **STS** | GetCallerIdentity, AssumeRole, AssumeRoleWithWebIdentity, GetSessionToken (fake credentials, remembered by GetCallerIdentity) |

Every resource lives in account `000000000000`, in the region the request is signed for. Credentials are never
checked. State is in memory: it is gone when localaws stops, or on `localaws reset`.

## Commands

```
localaws start    [flags]   run the services (-listen :4566, -services s3,sqs, -runtime kind|process, -image, -cluster)
localaws stop               stop localaws: delete its kind cluster, or stop the background process
localaws status   [-json]   report whether localaws is up and which services run
localaws logs     [-f]      print localaws's log
localaws reset              discard every resource in a running instance
localaws env                print the environment that points AWS tools at localaws
localaws services           list the services localaws emulates
localaws enable   <svc>...  start services in a running localaws, without a restart
localaws disable  <svc>...  stop services in a running localaws, discarding their state
localaws serve    [flags]   run the server in the foreground (what the cluster's pod runs)
localaws version            print the version
```

## Choosing services

Run only what a project needs. Put a `.localaws.yaml` at the root of the project:

```yaml
services: [s3, sqs, logs]
```

`localaws start` (and `serve`) anywhere under that directory runs just those services. A service that is not running answers `InternalFailure` rather than pretending. `-services s3,sqs` or `LOCALAWS_SERVICES` override the file; with none of the three, every service runs. Only running services are ever built, so the ones you leave out cost nothing.

Change the set without a restart with `localaws enable dynamodb` and `localaws disable sqs`, or with the toggles on the console's home page. Disabling a service discards its resources; the file stays the lasting choice. (SNS delivers into SQS, so SQS's queues survive SQS being disabled while SNS still runs.)

## Runtimes

**kind** (the default). `start` creates a one-node kind cluster named `localaws` that maps host port 4566 to the
gateway's NodePort (30566), loads the image into it, applies a Deployment and Service in namespace `localaws`, and
waits until the gateway answers. It needs docker, but neither the `kind` nor the `kubectl` binary: kind is driven as a
library and kubectl runs inside the node. The cluster's kubeconfig is written to
`~/.local/state/localaws/kubeconfig-localaws` and `~/.kube/config` is never touched, so your current context stays
where it was. The image is `localaws:<version>` when `make image` built it here (it is loaded into the cluster, and
re-running `start` after a rebuild rolls the pod), else `ghcr.io/blairham/localaws:<version>`. `stop` deletes the
cluster. kind fixes port mappings when it creates a cluster, so changing `-listen` needs a `stop` first.

**process** (`-runtime=process`). The server runs on this machine, in the foreground or with `-d` in the
background, for places without docker.

`LOCALAWS_RUNTIME`, `LOCALAWS_LISTEN`, `LOCALAWS_SERVICES`, `LOCALAWS_IMAGE`, `LOCALAWS_CLUSTER` and
`LOCALAWS_ENDPOINT` set the runtime, the published address, the services to run, the image, the kind cluster and
where the client commands find localaws. `GET /_localaws/health` reports each service; `POST /_localaws/reset`
discards everything.

In plain docker: `make image && docker run -p 4566:4566 localaws:dev`.

## Console

A web console at **http://localhost:4566/**, built on [Cloudscape](https://cloudscape.design) (the open-source design system AWS uses for its own console), so it looks and behaves the way AWS users expect. It is localaws's own console, not AWS's: it calls the same AWS APIs on the same port as any SDK, so everything it does is something a test could do.

- Services home: what is running (with a toggle to start or stop each service), the endpoint and the shell exports to point tools at it; a region selector; dark mode; reset.
- **S3**: buckets (create, delete), objects by folder (upload, download, delete).
- **CloudWatch Logs**: log groups (create, delete, retention), streams, events newest first with older pages and live tail, and filter-pattern search across a group.
- **SQS**: queues, standard and FIFO (create, delete, purge), with message counts; send messages, poll, and delete what you received.
- **DynamoDB**: tables (create with a partition and optional sort key, delete); explore items with a scan or a query on the table or any index, sort-key conditions, and paging; create, edit (plain or DynamoDB JSON) and delete items.
- **Secrets Manager**: secrets (store as key/value or plaintext, delete with a waiting period or at once, restore); the value hidden until retrieved; edit to a new version; versions with their staging labels.
- **Parameter Store**: parameters (String, StringList, SecureString; create, edit, delete several at once); a SecureString's value hidden until shown; version history.
- **IAM**: users (attach, detach and inline policies, groups, access keys), roles (trust policy, permissions) and managed policies (versions, attached entities); deleting cleans up what IAM requires gone first. IAM is recorded, never enforced.
- **KMS**: keys of every spec and usage (create with an alias, enable, disable, schedule and cancel deletion), key policy, aliases, rotation, tags.
- **SNS**: topics, standard and FIFO; subscriptions to SQS queues, HTTP(S) and others, with raw delivery and filter policies; publish with a subject and attributes.

Open the endpoint in a browser: a browser's unsigned page load of `/` gets the console, while signed requests (every SDK and the CLI) still reach S3. Console pages route with the URL fragment (`/#/s3/buckets`), so none can collide with a bucket path. STS is API-only. Release builds and the container image include the console; a source build needs `make ui build` (Node 24), and without it the console serves a page saying so. `make ui-dev` serves it from Vite with hot reload against a localaws on :4566.

## Lambda

localaws implements the Lambda Runtime API, the interface real Lambda gives a runtime, so functions run against the
same contract they meet in AWS. An execution environment starts on a function's first invoke, stays warm for
reuse, and stops after ten idle minutes, when the function is updated or deleted, and when Lambda is disabled or
localaws stops. Function code sees `AWS_ENDPOINT_URL` pointing at localaws and test credentials, so an SDK in the
function reaches the other services with no configuration. Function output is in the `LogType: Tail` result, not
yet in CloudWatch Logs.

Where a function runs depends on the runtime localaws itself runs in:

- **kind** (`localaws start`): each execution environment is a pod in the `localaws` namespace, running the public
  AWS Lambda base image for its runtime (`public.ecr.aws/lambda/nodejs:22`, `python:3.13`, `provided:al2023`, ...)
  with the package in `/var/task`. This is the same runtime as in AWS, so a Linux `bootstrap` (a Go or Rust
  function) runs on any host, and the AWS SDK the Node.js and Python images bundle is there. The first function
  on a runtime is `Pending` while the node pulls that image (about 140 MB; a few minutes on a slow link) and then
  `Active`, as Lambda's functions are while it readies them: `aws lambda wait function-active-v2` and the SDK
  waiters wait for it, and an invoke before then gets `ResourceConflictException`. The gateway creates the pods
  with a service account whose Role allows only pods in its namespace, and owns them, so the cluster removes them
  if the gateway goes away.
- **process** (`-runtime process`, `serve`): each environment is a child process of the server. A `provided`
  runtime runs the package's `bootstrap` (so on a Mac it must be built for macOS), and Node.js and Python functions
  run through localaws's own small runtime clients with the `node` and `python3` on the server's `PATH`, which do
  not bundle the AWS SDK: package it with the function.

`LOCALAWS_LAMBDA_EXECUTOR` (`-lambda-executor`) chooses between `process` and `kube`; the kind runtime sets
`kube` for its pod, and `kube` works only inside a cluster.

## Pointing tools at it

**AWS SDKs and the AWS CLI** read `AWS_ENDPOINT_URL` (`eval "$(localaws env)"`). For S3, use path-style addressing
(`UsePathStyle` in Go, `s3={'addressing_style': 'path'}` in boto3); `bucket.localhost:4566` virtual hosts also work
where `*.localhost` resolves.

**Terraform:**

```hcl
provider "aws" {
  region                      = "us-east-1"
  access_key                  = "test"
  secret_key                  = "test"
  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_requesting_account_id  = true
  s3_use_path_style           = true

  endpoints {
    dynamodb       = "http://localhost:4566"
    iam            = "http://localhost:4566"
    kms            = "http://localhost:4566"
    logs           = "http://localhost:4566"
    s3             = "http://localhost:4566"
    secretsmanager = "http://localhost:4566"
    sns            = "http://localhost:4566"
    sqs            = "http://localhost:4566"
    ssm            = "http://localhost:4566"
    sts            = "http://localhost:4566"
  }
}
```

## Testing

`make test` runs `internal/gateway/sdk_test.go`, which drives every service with the real AWS SDK for Go (and fails
on any SDK warning, such as a checksum it cannot verify), plus unit tests.

## Not yet

IAM policy enforcement (and IAM's permissions boundaries, OIDC/SAML providers, server certificates, service-linked
roles and AWS managed policy documents), KMS's imported key material, custom key stores, multi-Region keys, data key
pairs and key agreement, SigV4 signature checking, persistence across restarts, S3 object versioning, DynamoDB
Streams, SQS's legacy query protocol, CloudWatch Logs Insights, Lambda's versions, aliases, layers, function URLs,
image packages and event source mappings (#24), and the next services on the list (#5): EventBridge, Kinesis, ECR.
