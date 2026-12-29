# Configuration

localaws takes its settings from, in order of precedence: a flag, its [environment variable](cli.md#environment), a
project's `.localaws.yaml` (services only), and your own user config.

## Choosing services

Run only what a project needs. Put a `.localaws.yaml` at the root of the project:

```yaml
services: [s3, sqs, logs]
```

`localaws start` (and `serve`) anywhere under that directory runs just those services. A service that is not running answers `InternalFailure` rather than pretending. `-services s3,sqs` or `LOCALAWS_SERVICES` override the file; without any of them, your user config's `services` run (below), else every service. Only running services are ever built, so the ones you leave out cost nothing.

Change the set without a restart with `localaws enable dynamodb` and `localaws disable sqs`, or with the toggles on the console's home page. Disabling a service discards its resources; the file stays the lasting choice. (SNS delivers into SQS, so SQS's queues survive SQS being disabled while SNS still runs.)

## Your defaults

`~/.config/localaws/config.yaml` (or `$XDG_CONFIG_HOME/localaws/config.yaml`) holds your own defaults, for every project:

```yaml
runtime: process         # kind (default) or process
listen: 127.0.0.1:4600   # where start publishes, and where status, env and reset look
services: [s3, sqs]      # when neither -services, LOCALAWS_SERVICES nor a .localaws.yaml chooses
logFormat: json          # text (default) or json
image: localaws:dev      # the kind runtime's image
cluster: localaws        # the kind cluster's name
```

Every key is optional. A flag or its environment variable wins over the file, and a project's `.localaws.yaml` wins
for services. An unknown key is an error naming the file, so a typo is not silently ignored.

`cluster:` is read by `start` only: `stop` and `logs` still look for `localaws` unless given `-cluster` or
`LOCALAWS_CLUSTER` ([#48](https://github.com/localcloud-io/localcloud-aws/issues/48)).
