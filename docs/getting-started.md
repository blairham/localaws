# Getting started

This starts localaws in a kind cluster, points the AWS CLI at it, makes a bucket, a queue and a table, turns a
service off and on, and stops it. Then it does the same without docker. It needs docker and the AWS CLI.

## 1. Install

No release is published yet, so build from a checkout of this repository:

```sh
make build image      # dist/localaws, and the image localaws:<version> that start prefers
export PATH="$PWD/dist:$PATH"
```

Once a release is out, `brew install localcloud-io/tap/localaws` installs it instead, and `start` pulls the image of its
own version from `ghcr.io/localcloud-io/localcloud-aws` when this machine has none (see [Install](../README.md#install)).

## 2. Start it

```sh
localaws start
```

`start` creates a one-node kind cluster named `localaws`, loads the image into it, runs the gateway there and waits
for it to answer, in well under a minute once the node image is pulled. It ends with:

```text
localaws is running at http://localhost:4566 in kind cluster "localaws" (image localaws:<version>)
console: http://localhost:4566/
```

Your kubeconfig is not touched: the cluster's own is in `~/.local/state/localaws/`, and your current context stays
where it was.

## 3. Point the AWS CLI at it

```sh
eval "$(localaws env)"
```

`localaws env` prints the variables it sets:

```text
export AWS_ENDPOINT_URL=http://localhost:4566
export AWS_ACCESS_KEY_ID=test
export AWS_SECRET_ACCESS_KEY=test
export AWS_DEFAULT_REGION=${AWS_DEFAULT_REGION:-us-east-1}
export AWS_REGION=${AWS_REGION:-us-east-1}
# eval "$(localaws env)" to apply
```

Credentials are never checked; every resource lands in account `000000000000`.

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

```sh
localaws status
```

lists every service and whether it runs. With no `.localaws.yaml` and no `-services`, every service does. Turn one
off and on without a restart:

```sh
localaws disable dynamodb
aws dynamodb list-tables      # InternalFailure: localaws does not emulate the dynamodb service (or it is not enabled)
localaws enable dynamodb
aws dynamodb list-tables      # an empty list: disabling discarded the table
```

To run only what a project needs every time, put `services: [s3, sqs]` in a `.localaws.yaml` at the project's root
([Configuration](reference/configuration.md)).

## 6. Open the console

Open <http://localhost:4566/> in a browser for the [console](reference/console.md): the bucket, the queue and the
service toggles are there.

## 7. Reset and stop

```sh
localaws reset      # every resource was discarded
localaws stop       # localaws stopped: deleted kind cluster "localaws"
```

## Without docker

The process runtime runs the same server on this machine:

```sh
localaws start -runtime process -d     # in the background; its pid file and log are in ~/.local/state/localaws/
eval "$(localaws env)"
aws s3 mb s3://my-bucket
localaws stop                          # localaws stopped
```

Every step above works the same way. Lambda functions differ between the two runtimes: see [Lambda](../README.md#lambda).

## Next

- [Pointing tools at it](reference/tools.md): SDKs, path-style S3, and Terraform.
- [Command line](reference/cli.md): every command, flag and variable.
