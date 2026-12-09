# webitel-audit

Audit service of the Webitel platform. Built on the shared go-kit
(`appconfig`, `infra/discovery`, `infra/health`, `infra/otel`, `infra/pgw`, `infra/transport`) and wired with
[fx](https://github.com/uber-go/fx).

## Run

```sh
go run . server          # run the service
go run . migrate         # apply pending migrations to the audit schema
```

Configured only through environment variables or a config file
(`--config_file path`, or `CONFIG_FILE=path`, YAML or JSON). Copy
[`.env.example`](.env.example) to `.env` and export it before running
locally (`.env.otel.example` for OpenTelemetry). The configuration is
validated on start; an invalid one stops the service.

| Env | Default | Description |
|---|---|---|
| `SERVICE_ADDR` | `127.0.0.1:8080` | gRPC listen address |
| `SERVICE_CONN_VERIFY_CERTS` | `true` | gRPC TLS; needs `SERVICE_CONN_CA`, `_CERT` and `_KEY`. Set `false` locally |
| `SERVICE_CONN_MTLS` | `true` | require client certificates (with verified certs) |
| `CONSUL_ADDR` | `localhost:8500` | Consul agent the service registers in |
| `HEALTH_ADDR` | not set | listen address of `/livez`, `/readyz`, `/healthz`; unset disables the probes |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LOG_JSON` | `false` | JSON console output |
| `LOG_CONSOLE` | `true` | write logs to stdout |
| `LOG_FILE` | | write logs to a file |
| `LOG_OTEL` | `false` | add the OpenTelemetry log bridge |
| `PUBSUB_URL` | not set | RabbitMQ URL of the change log of call ratings (`amqp://user:pass@host/`); unset turns the change log off with a warning |
| `POSTGRES_DSN` | not set | PostgreSQL connection string, required by `server` and `migrate` |
| `POSTGRES_MAX_OPEN_CONNS` | `0` | max connections of the server pool; `0` keeps the pgx default |

## Database

Tables live in the `audit` schema of the shared Webitel database. Migrations
are embedded in the binary and applied only by `migrate` (no `down`).

The server does not check the schema version on start.

## Tests

```sh
go test ./...
```

Mocks are generated with MockGen into `gen/mocks`.

## Generated API code (`gen/go/audit/v1`)

```sh
buf generate --template buf.gen.yaml
```

The protos are `webitel/audit/v1/scorecard.proto` and `rating.proto` in the `audit` module of `webitel/protos` (buf v2). To generate from a
local copy, replace the `git_repo` input of the template with `directory: /path/to/protos/audit`; passing the
directory on the command line replaces both inputs and leaves `general.pb.go` as it is.
