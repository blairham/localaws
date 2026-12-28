# localaws docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** localaws in a kind cluster, used from the AWS CLI, then stopped; and the same without docker |
| [reference/tools.md](reference/tools.md) | Pointing the AWS SDKs, the AWS CLI and Terraform at localaws |
| [reference/console.md](reference/console.md) | The web console at the endpoint, and what each page does |

## Reference

| Doc | What it covers |
|---|---|
| [reference/services.md](reference/services.md) | Every service and the operations it answers |
| [reference/cli.md](reference/cli.md) | Every command, `start`'s flags, the environment variables and the HTTP endpoints |
| [reference/configuration.md](reference/configuration.md) | Choosing services with `.localaws.yaml`, and your own defaults |

## Design

| Doc | What it covers |
|---|---|
| [architecture/runtimes.md](architecture/runtimes.md) | The kind and process runtimes, where state lives, and the code layout |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written.
