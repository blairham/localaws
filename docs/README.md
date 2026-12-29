# localcloud-aws docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** AWS started with localcloud (`localaws start`), used from the AWS CLI, then stopped; and the gateway on its own, without docker |
| [reference/tools.md](reference/tools.md) | Pointing the AWS SDKs, the AWS CLI and Terraform at the gateway |
| [reference/console.md](reference/console.md) | The web console at the endpoint, and what each page does |

## Reference

| Doc | What it covers |
|---|---|
| [reference/services.md](reference/services.md) | Every service and the operations it answers |
| [reference/pack.md](reference/pack.md) | The AWS pack: its options, what it makes on Kubernetes and Docker, Access, and conformance |
| [reference/gateway.md](reference/gateway.md) | The gateway binary: its flags, environment and control API |

The commands (`localaws start`, `env`, `status`, ...) and their configuration are localcloud's: see
[localcloud](https://github.com/localcloud-io/localcloud).

## Design

| Doc | What it covers |
|---|---|
| [architecture/runtimes.md](architecture/runtimes.md) | Where the gateway runs, where state lives, and the code layout |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written.
