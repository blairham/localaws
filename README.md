# localaws

AWS on your machine, on one port. localaws runs the AWS services most applications use, in memory, in a single
binary, so tests and local development need no AWS account and no network. Point any AWS SDK, the AWS CLI or
Terraform at `http://localhost:4566`, as you would LocalStack.

```sh
make build                       # -> dist/localaws
./dist/localaws start            # foreground; or `start -d` for the background
eval "$(./dist/localaws env)"    # AWS_ENDPOINT_URL=http://localhost:4566, test credentials, us-east-1

aws s3 mb s3://my-bucket
aws sqs create-queue --queue-name jobs
aws dynamodb list-tables
```

## Services

| Service | Operations |
| --- | --- |
| **S3** | Buckets (create, delete, head, list, location); objects (put, get with ranges and conditions, head, delete, copy, batch delete); ListObjects v1 and v2 with prefixes, delimiters and pagination; multipart uploads (including UploadPartCopy); presigned URLs; object tagging; bucket policy, versioning, tagging, CORS, lifecycle, encryption and other subresources stored as put |
| **SQS** | Standard and FIFO queues; send, receive, delete (single and batch); visibility timeouts; delays; long polling; message attributes; dead-letter redrive; purge; tags |
| **SNS** | Topics (standard and FIFO); subscriptions to SQS queues and HTTP/HTTPS endpoints; raw delivery; filter policies (attributes or body); publish and publish batch; tags |
| **DynamoDB** | Tables with hash and range keys; global and local secondary indexes; Put/Get/Update/Delete with condition expressions; Query and Scan with key conditions, filters, projections, pagination and parallel segments; batch write and get; TransactWriteItems and TransactGetItems; TTL; tags |
| **Secrets Manager** | Create, get, put, update, describe, list (with filters), delete with recovery window, restore; versions and staging labels; binary secrets; tags; random passwords |
| **SSM Parameter Store** | String, StringList, SecureString; versions and `name:N` selectors; history; GetParametersByPath (recursive, paginated); describe with filters; tags |
| **STS** | GetCallerIdentity, AssumeRole, AssumeRoleWithWebIdentity, GetSessionToken (fake credentials, remembered by GetCallerIdentity) |

Every resource lives in account `000000000000`, in the region the request is signed for. Credentials are never
checked. State is in memory: it is gone when localaws stops, or on `localaws reset`.

## Commands

```
localaws start    [flags]   run the services (-listen :4566, -services s3,sqs, -d, -log-format json, -quiet)
localaws stop               stop the background instance
localaws status   [-json]   report whether localaws is up and which services run
localaws logs     [-f]      print the background instance's log
localaws reset              discard every resource in a running instance
localaws env                print the environment that points AWS tools at localaws
localaws services           list the services localaws emulates
localaws version            print the version
```

`LOCALAWS_LISTEN`, `LOCALAWS_SERVICES` and `LOCALAWS_ENDPOINT` set the listen address, the services to run and where
the client commands find localaws. `GET /_localaws/health` reports each service; `POST /_localaws/reset` discards
everything.

In docker: `make image && docker run -p 4566:4566 localaws:dev`.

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

IAM policy enforcement, SigV4 signature checking, persistence across restarts, S3 object versioning, DynamoDB
Streams, SQS's legacy query protocol, and the next services on the list: Lambda, IAM, KMS, EventBridge, CloudWatch
Logs, Kinesis.
