# postgres

[![CI](https://github.com/faustbrian/go-postgres/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/faustbrian/go-postgres/actions/workflows/ci.yml)
[![CodeQL](https://img.shields.io/badge/CodeQL-required-blue)](https://github.com/faustbrian/go-postgres/actions/workflows/ci.yml)
[![Coverage](https://img.shields.io/badge/coverage-risk_based_evidence-blue)](CONTRIBUTING.md#verification)
[![Mutation](https://img.shields.io/badge/mutation-optional_local%2Fselected_scheduled-blue)](CONTRIBUTING.md#verification)
[![Documentation](https://img.shields.io/badge/docs-checked_in_CI-blue)](docs/)
[![Published v3 Reference](https://pkg.go.dev/badge/github.com/faustbrian/go-postgres/v3.svg)](https://pkg.go.dev/github.com/faustbrian/go-postgres/v3)
[![Release](https://img.shields.io/github/v/release/faustbrian/go-postgres?sort=semver)](https://github.com/faustbrian/go-postgres/releases)
[![Go](https://img.shields.io/badge/go-1.27.0-00ADD8?logo=go)](https://go.dev/)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

`postgres` is focused production infrastructure for PostgreSQL applications
built directly on [`pgx/v5`](https://github.com/jackc/pgx). It standardizes
finite pool configuration, bounded lifecycle operations, transaction cleanup,
SQLSTATE classification, health, safe telemetry, and real PostgreSQL testing
without hiding native pgx types.

It is not a driver, ORM, query builder, migration engine, repository layer, or
multi-database abstraction.

Version 3 uses the `/v3` module path and removes superseded v2 entry points and
adapter packages. See the [migration guide](docs/migration.md#v2-to-v3-clean-replacement).

## Requirements

- Go 1.27.0 or newer; build with Go 1.27.4 or newer, which fixes
  GO-2026-6809 in `crypto/x509` and GO-2026-6859 in `net/http`
- pgx 5.11.x
- PostgreSQL 14, 15, 16, 17, or 18
- Docker-compatible container runtime only for `postgrestest` and integration
  tests

## Installation

```sh
go get github.com/faustbrian/go-postgres/v3@v3
```

## Quick start

The complete [`examples/service`](examples/service/main.go) program is the
compiler-built five-minute starting point. In a repository checkout, run it
against a development database with:

```sh
DATABASE_URL='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable' \
  go run ./examples/service
```

The core construction and transaction flow is:

```go
ctx := context.Background()
config := postgres.NativeConfig(os.Getenv("DATABASE_URL")) // explicit pgx DSN parsing; see the migration guide
config.StartupPolicy = postgres.StartupPing                // opt into startup connectivity
config.MaxConns = 20
config.AcquireTimeout = 2 * time.Second
pool, err := postgres.Connect(ctx, config)
if err != nil {
	return err
}
defer pool.Shutdown(context.Background())

err = postgres.RunTransaction(ctx, pool.Raw(), postgres.TransactionOptions{
	TxOptions: pgx.TxOptions{IsoLevel: pgx.Serializable},
}, func(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "INSERT INTO jobs (name) VALUES ($1)", "reindex")
	return err
})
```

`NativeConfig` sets `ResolveDSN` to `ResolveNativeDSN` and leaves every other
field at its default; set fields on the result to tune it.

`Connect` defaults to lazy startup without proactive minimum connections.
This example explicitly requests a bounded ping. `Pool.Raw()` returns the exact
`*pgxpool.Pool`, so generated `sqlc` code and all native pgx operations remain
available. [Reading rows into structs](docs/reading-rows.md) shows
`pgx.CollectRows` with `pgx.RowToStructByName` and how to detect no rows, and
`pool.SQLDB()` gives libraries that take a `*sql.DB`, such as a migration
runner, a handle owned by the pool.

## Safe defaults

| Setting | Default |
| --- | ---: |
| connect timeout | 5 seconds |
| acquire timeout | 5 seconds |
| ping timeout | 2 seconds |
| shutdown timeout | 10 seconds |
| maximum connections | 10 |
| maximum connection lifetime | 1 hour |
| lifetime jitter | 5 minutes |
| maximum idle time | 30 minutes |
| health-check period | 1 minute |
| startup policy | lazy, zero minimum connections |

Zero values select these finite defaults. Admission budgets allow positive
reductions; the 8 MiB message-body budget may also be raised, up to
`MaximumProtocolMessageBodyCeiling`, for applications that read larger rows.
Native policies are revalidated after Configure. TLS remains an
explicit deployment decision: use a DSN with `sslmode=verify-full` or provide a
verified `tls.Config` with `TLSRequire`; never assume encryption authenticates
the server when `InsecureSkipVerify` is enabled.

## Packages

- [`postgres`](docs/api.md):
  configuration, pool lifecycle, transactions, health, classification,
  bounded observations, and safe `slog` integration
- [`adapters/service`](adapters/service/service.go):
  service lifecycle, optional startup validation and
  readiness, and explicit shared or transferred pool ownership
- [`adapters/otel`](adapters/otel/observer.go):
  optional standard OpenTelemetry metrics adapter
- [`postgrestest`](postgrestest/database.go):
  optional Testcontainers lifecycle and always-rollback
  transaction helpers for real PostgreSQL

Query tracing is provided by
[`go-telemetry/v4/instrumentation/postgres`](https://pkg.go.dev/github.com/faustbrian/go-telemetry/v4/instrumentation/postgres)
through the native `pgx.ConnConfig.Tracer` hook. It records allow-listed query
names and never SQL or arguments.

## Service lifecycle

`adapters/service.New` binds `github.com/faustbrian/go-service/v3` and accepts
either an existing pool or a constructor. A
constructor transfers ownership after successful startup. Existing pools remain
shared unless `TransferOwnership` is explicit. `StartupPing` is opt-in, and
callers opt into runtime readiness by adding `adapter.Readiness()` to the
selected `service.Plan`.

The adapter performs no retries. It closes an owned pool once, never closes a
shared pool, and uses the service lifecycle context together with the pool's
configured ping and shutdown bounds.

Version 3 removed the `postgresservice` and `otelpostgres` packages and the
other superseded entry points; see the [migration guide](docs/migration.md).

## Documentation

Start with the [documentation index](docs/README.md), [quickstart](docs/quickstart.md),
and [API reference](docs/api.md). Operators should read the
[pool and lifecycle guide](docs/pool-and-lifecycle.md), [TLS guide](docs/tls.md),
[Kubernetes guide](docs/kubernetes.md), and [operational FAQ](docs/faq.md).
Adoption and maintenance references include [migration](docs/migration.md),
[compatibility](COMPATIBILITY.md), [performance](docs/performance.md),
[testing helpers](docs/testing.md), [release history](CHANGELOG.md),
[support](SUPPORT.md), and [private security reporting](SECURITY.md).
Shared construction, ownership, lifecycle, and composition expectations are in
the versioned [Golib ecosystem index](https://github.com/faustbrian/go-library-tools/blob/v1.4.0/docs/ecosystem/README.md)
and its [Persistence and durability family](https://github.com/faustbrian/go-library-tools/blob/v1.4.0/docs/ecosystem/design-language.md#package-families-and-selection).

## Development

```sh
make inventory
make cohesion
make repository-check
make check
make ci
```

`make check` runs the bounded contract through the public tool pinned in
`.golib.yaml`, including PostgreSQL fixtures, the root `integration` tag and
the targeted single-cleanup/shutdown-admission race. The intentional migration
example module retains its PostgreSQL fixture and public dependency baseline.
`make ci` also validates repository/cohesion structure. Base-free checks run
fuzz seeds; changed-source CI selects active smoke. `make check-full` retains
all full campaigns and native coverage evidence. Scheduled CI uses the bounded
route, not an automatic PostgreSQL-major matrix. See
[contributor verification](CONTRIBUTING.md#verification) for standalone tests,
public installation, disposable-cache sessions and explicit release rehearsal.

## License

MIT. See [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Documentation navigation

[Complete documentation map](docs/README.md#complete-documentation-map) · [Current source package map](docs/package-map.md)

Use the [versioned ecosystem entry](https://github.com/faustbrian/go-library-tools/blob/v1.4.0/docs/ecosystem/README.md) for package
selection. The [frozen compatibility cohort](https://github.com/faustbrian/go-library-tools/blob/v1.8.4/docs/ecosystem/compatibility-sets.md)
is separate from current package releases and unpublished source changes.
Adopting them does not silently update that cohort.
