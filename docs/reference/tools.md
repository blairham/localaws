# Pointing tools at it

localaws answers every service on one endpoint, `http://localhost:4566` by default. Credentials are never checked,
so any key works; `localaws env` prints test ones.

## AWS SDKs and the AWS CLI

**AWS SDKs and the AWS CLI** read `AWS_ENDPOINT_URL` (`eval "$(localaws env)"`). For S3, use path-style addressing
(`UsePathStyle` in Go, `s3={'addressing_style': 'path'}` in boto3); `bucket.localhost:4566` virtual hosts also work
where `*.localhost` resolves.

## Terraform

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
    ec2            = "http://localhost:4566"
    iam            = "http://localhost:4566"
    kinesis        = "http://localhost:4566"
    kms            = "http://localhost:4566"
    logs           = "http://localhost:4566"
    s3             = "http://localhost:4566"
    secretsmanager = "http://localhost:4566"
    eventbridge    = "http://localhost:4566"
    sns            = "http://localhost:4566"
    sqs            = "http://localhost:4566"
    ssm            = "http://localhost:4566"
    sts            = "http://localhost:4566"
  }
}
```
