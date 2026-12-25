# AGENTS.md — localaws

Guidance for AI coding agents working in this repository. `CLAUDE.md` imports this file.

## Project overview

**localaws** runs AWS services in one process on one port (4566), in memory, for tests and local development, as LocalStack does. Point any AWS SDK, the AWS CLI or Terraform at `http://localhost:4566`.

- Module path: `github.com/kindstack-io/localaws`, Go 1.27 (pinned in `.tool-versions`; move it and `go.mod`'s `go` directive together).
- The server is **stdlib only**. The AWS SDK is a test dependency: the SDK tests are what prove the wire format.
- Account `000000000000`; the region is the one a request is signed for (default `us-east-1`); credentials are never checked.

## Quick reference

```sh
make build        # -> dist/localaws
make test         # go test -race ./...
make run          # build, then localaws start in the foreground
make image        # docker build -t localaws:dev .
go test ./internal/gateway -run TestDynamoDB -v
```

## Layout

```
cmd/localaws/         the CLI: start [-d], stop, status, logs, reset, env, services, version
internal/gateway/     the edge router; sdk_test.go drives every service with the real AWS SDK for Go
internal/awsproto/    shared wire formats: JSON and query/XML protocols and errors, aws-chunked bodies, IDs, ARNs
internal/s3/          REST-XML
internal/sqs/         JSON protocol (what current SDKs speak; the old query protocol is not served)
internal/sns/         query protocol; delivers to sqs in-process and to http(s) endpoints
internal/dynamodb/    JSON; value.go (attribute values), expr.go (expression parser and evaluator)
internal/secretsmanager/, internal/ssm/, internal/sts/
```

## Adding a service or an operation

1. Routing: `gateway.serviceOf` picks the service from `X-Amz-Target` (JSON protocols), the SigV4 credential scope, or the query `Action`. A new JSON service adds its target prefix to `targetPrefixes`; every service is added to `Services` and `Reset`.
2. JSON services embed `awsproto.JSONService` and register `Ops`; query services embed `awsproto.QueryService`. Return `*awsproto.Error` with the code the SDK matches on (check the SDK's `types` package for the error shape).
3. Add a case to `internal/gateway/sdk_test.go` using the real SDK client. The test logger fails on any SDK warning (unverifiable checksums, for one).

Conventions: Conventional Commits, work on a branch and open a PR, squash-merge.
