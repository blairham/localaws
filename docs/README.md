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
| [reference/plugins.md](reference/plugins.md) | The published plugins: the localaws and eks add-ons and the kind-aws provider, their options, outputs and trust |

## The eks module (kind-aws)

| Doc | What it covers |
|---|---|
| [eks/stand-ins.md](eks/stand-ins.md) | What each stand-in does and how faithful it is |
| [eks/config.md](eks/config.md) | The cluster file (`kind-aws.yml`): every section and default |
| [eks/pod-identity.md](eks/pod-identity.md) | EKS Pod Identity: the webhook, the agent, per-pod credentials and trusting the CAs |
| [eks/rds.md](eks/rds.md), [eks/elasticache.md](eks/elasticache.md), [eks/msk.md](eks/msk.md) | The RDS, ElastiCache and MSK stand-ins |
| [eks/engines.md](eks/engines.md) | The gateway's engines on Kubernetes (`-engines kube`): the driver, the host port pool, the gateway's identity |

The commands (`localaws start`, `env`, `status`, ...) and their configuration are localcloud's: see
[localcloud](https://github.com/localcloud-io/localcloud).

## Design

| Doc | What it covers |
|---|---|
| [architecture/runtimes.md](architecture/runtimes.md) | Where the gateway runs, where state lives, and the code layout |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written.
