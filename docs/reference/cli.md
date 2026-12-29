# Command line

`localaws -h` prints this summary, and `localaws <command> -h` a command's flags.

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

## start's flags

| Flag | Default | What it does |
| --- | --- | --- |
| `-runtime` | `kind` | where to run localaws: `kind` (a kind cluster) or `process` (this machine) |
| `-listen` | `:4566` | the address to publish on |
| `-services` | a `.localaws.yaml`'s, else every service | comma-separated services to run |
| `-cluster` | `localaws` | with `-runtime=kind`, the kind cluster to run in |
| `-image` | `localaws:<version>` when built here, else `ghcr.io/localcloud-io/localcloud-aws` | with `-runtime=kind`, the image to run |
| `-d` | | with `-runtime=process`, run in the background (kind always does) |
| `-log-format` | `text` | the request log's format: `text` or `json` |
| `-quiet` | | log only errors |

`stop` and `logs` take `-cluster` too. A kind cluster's name is not remembered between commands: pass the same
`-cluster` (or set `LOCALAWS_CLUSTER`) to each when it is not `localaws`.

## Environment

| Variable | Sets |
| --- | --- |
| `LOCALAWS_RUNTIME` | where `start` runs localaws: `kind` (default) or `process` |
| `LOCALAWS_LISTEN` | the address `start` publishes on (default `:4566`) |
| `LOCALAWS_ENDPOINT` | where the client commands (`status`, `env`, `reset`, ...) find localaws (default: the user config's `listen`, else `http://localhost:4566`). `LOCALAWS_LISTEN` alone does not move it |
| `LOCALAWS_SERVICES` | comma-separated services to run (default: a `.localaws.yaml`'s, else the user config's, else all) |
| `LOCALAWS_IMAGE` | the image the kind runtime runs (default `localaws:<version>`, else ghcr.io) |
| `LOCALAWS_CLUSTER` | the kind cluster's name (default `localaws`) |

A flag wins over its variable, and both win over [your defaults](configuration.md#your-defaults).

## HTTP endpoints

Beside the AWS APIs, the server answers `GET /_localaws/health`, which reports the version, the uptime and each
service's state as JSON, and `POST /_localaws/reset`, which discards everything (`localaws reset` calls it).
