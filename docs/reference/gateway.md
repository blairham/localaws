# The gateway

`gateway` is the server: every emulated AWS service on one port, in memory. The image
`ghcr.io/localcloud-io/localcloud-aws` runs it, and the [AWS pack](pack.md) installs that image. You start it
through [localcloud](https://github.com/localcloud-io/localcloud) (`localaws start`), or run the binary yourself where
there is no docker (the release archives carry it, and `make build` gives `dist/gateway`).

```
gateway [-listen :4566] [-services s3,sqs] [-log-format text|json] [-quiet]
gateway version
```

## Flags

| Flag | Default | What it does |
| --- | --- | --- |
| `-listen` | `:4566` | the address to listen on |
| `-services` | every service | comma-separated services to run |
| `-log-format` | `text` | the request log's format: `text` or `json` |
| `-quiet` | | log only errors |

A leading `serve` is accepted and ignored, for scripts written for the old `localaws serve`.

## Environment

| Variable | Sets |
| --- | --- |
| `LOCALAWS_LISTEN` | the address to listen on, when `-listen` is not given |
| `LOCALAWS_SERVICES` | the services to run, when `-services` is not given |

## HTTP endpoints

Beside the AWS APIs, the gateway answers its own control API under `/_localaws/`:

| Endpoint | What it does |
| --- | --- |
| `GET /_localaws/health` | the version, the uptime and each service's state, as JSON |
| `POST /_localaws/services` | `{"enable": [...], "disable": [...]}`: turn services on and off without a restart; a disabled service's resources are discarded |
| `POST /_localaws/reset` | discard every resource, or with `{"services": [...]}` only those services' |

`localaws reset`, `enable` and `disable` call these through the pack.
