# The gateway's engines on Kubernetes

`eks/engines` is the gateway's Kubernetes engine driver (`-engines kube`, the AWS pack's `engines: true` on a
Kubernetes session). It runs the engines behind RDS instances, ElastiCache caches and MSK clusters that the gateway's
APIs create, through the eks stack's services layer: the same stand-ins a `kind-aws.yml` services file runs
([RDS](rds.md), [ElastiCache](elasticache.md), [MSK](msk.md)).

## How an engine runs

- **Ensure** translates the gateway's spec into one entry of the services file shape: a `config.RDS`,
  `config.ElastiCache` or `config.MSK` with the resource's identifier, engine version, credentials, port, TLS and
  broker count, and its AWS-shaped endpoint names (RDS's endpoint, ElastiCache's primary and reader endpoints, MSK's
  brokers). `config.ParseServices` reads it back, so the entry has the stack's defaults and passes AWS's rules; a
  spec it refuses is refused at once. Passwords and tokens are literal (never `${VAR}`-expanded).
- The driver keeps every engine it runs in the Secret `localcloud-aws-engines` (key `engines.json`) in the
  gateway's namespace (`-engines-state-namespace`, default `localcloud-aws`). The services file it applies is made
  from that Secret alone, merged with nothing else.
- A background apply (`stack.ApplyServices`) applies the whole file as one services instance in
  `-engines-namespace` (default `localcloud-aws-engines`), under the stack's associations lease
  (`kind-aws/pod-identity-associations`) when the cluster has kind-aws's namespace. It does not wait: Ensure returns
  at once, and a failed apply is retried every five seconds.
- The stack's CoreDNS section for the instance makes the AWS names resolve in the cluster to the stand-ins, and
  answer under the AWS names, so in-cluster clients connect to the endpoint RDS, ElastiCache or MSK reported, on the
  engine's own port.
- **Status** reads the engine's workloads (StatefulSets for RDS and MSK, Deployments for an ElastiCache primary and
  its replicas): `available` once each has every replica ready on its current revision; `creating`, `modifying` or
  `restarting` until then; `failed`, with the error, when the last apply failed. Nothing is assumed.
- **Restart** rolls the workloads (a pod template annotation, `localcloud.io/restarted-at`).
- **Delete** marks the engine; the next apply drops it from the file (its names leave the CoreDNS section), then
  `stack.RemoveServices` deletes its workloads, Services, Secrets, ConfigMaps, volumes and certificates.
- The gateway keeps its resources in memory. When it stops, its Close deletes every engine and the driver carries
  the deletes out before the pod ends (two minutes at most); a new driver deletes whatever an earlier one left in
  the Secret (a killed pod).
- Every region's engines share one namespace, so an identifier is used once: a second RDS instance `orders` in
  another region is refused, as its workload would be the first one's.

Postgres serves TLS, as RDS does, and ElastiCache transit encryption and MSK's TLS listeners are served too: those
need cert-manager, which the AWS pack installs (with the session's identity) when the cluster has none. The
instance has its own CA, a namespaced Issuer.

## Reaching an engine from the host

Each endpoint (each host name and port: an MSK broker serving plaintext and TLS has two) gets a NodePort Service
in the engines' namespace, labeled `app.kubernetes.io/part-of=localcloud-aws-engines`, with its stand-in Service's
selector and target port.

| Setting | Flag | Default |
|---|---|---|
| host port pool | `-engines-host-ports` | `4510-4559` |
| NodePort pool | `-engines-node-ports` | `30510-30559` |
| host address | `-engines-host-address` | `127.0.0.1` |

The pools are mapped one for one: NodePort `30510 + i` is host port `4510 + i`, which localcloud maps from the kind
node when it creates the cluster. Each endpoint takes the lowest free NodePort and keeps it while the engine
lives; when the pool is spent, an engine still runs, reached in the cluster only. `none` for both pools turns the
host pool off: no NodePort Service is made, and every engine is reached in the cluster only. The endpoint the gateway reports
keeps the AWS name and the engine's port, for in-cluster clients. The host address is in the engine's
`Status.Message` (`<name>:<port> from the host at 127.0.0.1:4510`, and `Status.HostPorts` in the eks module), for
`localcloud status` to show.

Kafka clients bootstrap from a broker and then connect to the brokers it advertises, which are the AWS names: a
client on the host needs those names to resolve to the host ports, which this driver does not arrange.

## The gateway's identity

With engines on, the AWS pack runs the gateway as ServiceAccount `localcloud-aws/gateway`, bound to a Role
`localcloud-aws-engines` in each namespace below and to nothing cluster-wide. [The pack's
reference](../reference/pack.md#engines-on-kubernetes) lists the rules.
