# Getting started

This starts AWS on your machine with localcloud, points the AWS CLI at it, makes a bucket, a queue and a table,
turns a service off and on, and stops it. Then it does the same with no docker, running the gateway binary on its
own. It needs the AWS CLI, and docker for the first part.

## 1. Install

```sh
brew install localcloud-io/tap/localcloud
```

This installs [localcloud](https://github.com/localcloud-io/localcloud) with `localaws` as its alias. `localaws`
is `localcloud` with the AWS pack chosen, so every command below works as `localcloud <command> aws` too. The
first `start` fetches the AWS pack (this repository's `cmd/pack`, signed at its release) and the gateway image of
the pack's version.

## 2. Start it

```sh
localaws start
```

`start` creates a one-node kind cluster, runs the gateway there through the [AWS pack](reference/pack.md), and
waits for it to answer on <http://localhost:4566>. Your kubeconfig is not touched, and your current context stays
where it was. `localaws start -runtime docker` runs the gateway as one container instead, with no cluster.

## 3. Point the AWS CLI at it

```sh
eval "$(localaws env)"
```

This sets `AWS_ENDPOINT_URL=http://localhost:4566`, the test credentials and region `us-east-1`. Credentials are
never checked, and every resource lands in account `000000000000`.

## 4. Use some services

```sh
aws s3 mb s3://my-bucket
aws sqs create-queue --queue-name jobs
aws sqs send-message --queue-url http://localhost:4566/000000000000/jobs --message-body hello
aws sqs receive-message --queue-url http://localhost:4566/000000000000/jobs --query 'Messages[0].Body' --output text
aws dynamodb create-table --table-name orders \
  --attribute-definitions AttributeName=id,AttributeType=S --key-schema AttributeName=id,KeyType=HASH \
  --billing-mode PAY_PER_REQUEST --query TableDescription.TableStatus --output text
aws sts get-caller-identity --query Arn --output text
```

```text
make_bucket: my-bucket
{
    "QueueUrl": "http://localhost:4566/000000000000/jobs"
}
{
    "MD5OfMessageBody": "5d41402abc4b2a76b9719d911017c592",
    "MessageId": "..."
}
hello
ACTIVE
arn:aws:iam::000000000000:root
```

[Services](reference/services.md) lists what each service answers.

## 5. See what runs

`localaws status` lists every service and whether it is ready. Turn one off and on without a restart:

```sh
localaws disable dynamodb
aws dynamodb list-tables      # InternalFailure: the dynamodb service is not enabled
localaws enable dynamodb
aws dynamodb list-tables      # an empty list: disabling discarded the table
```

To run only what a project needs every time, list it in the project's localcloud configuration
([localcloud's docs](https://github.com/localcloud-io/localcloud) have the file and its keys). A `.localaws.yaml`
with `services: [s3, sqs]` still works.

## 6. Open the console

Open <http://localhost:4566/> in a browser for the [console](reference/console.md). The bucket, the queue and the
service toggles are there.

## 7. Reset and stop

```sh
localaws reset      # every resource is discarded
localaws stop       # the gateway, and the kind cluster localcloud made for it, are gone
```

## Without docker

The gateway is one binary, in every release archive (or `dist/gateway` after `make build`). Run it on this machine:

```sh
gateway -listen 127.0.0.1:4566 &
export AWS_ENDPOINT_URL=http://localhost:4566 AWS_REGION=us-east-1 AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test
aws s3 mb s3://my-bucket
curl -s http://localhost:4566/_localaws/health
kill %1
```

Steps 4 and 6 work the same way. To turn services on and off or to reset, use the gateway's own
[control API](reference/gateway.md#http-endpoints). Lambda functions differ between the two: see
[Lambda](../README.md#lambda).

## Next

- [Pointing tools at it](reference/tools.md): SDKs, path-style S3, and Terraform.
- [The AWS pack](reference/pack.md): its options, and what it makes.
- [The gateway](reference/gateway.md): its flags and control API.
