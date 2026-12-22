# Migration job

[Documentation index](../../docs/README.md) · [Repository entry](../../README.md)

This executable combines `postgres` and `migrations`. It opens a dedicated
two-connection pool, passes the pool's native `*pgxpool.Pool` from
`pool.Raw()` to the go-migrations PostgreSQL backend, reads the embedded SQL
with `migrations.NewEmbedSource`, and plans and applies the migrations once
as a dedicated deployment job:

```sh
DATABASE_URL='postgres://app:secret@localhost/app' go run .
```

The example is a nested module because it composes the independently
released `go-migrations/v5` (v5.0.1 or later) with `go-postgres/v3`
(v3.3.0 or later). Both use Go 1.27.0 for validation. The runner releases
every migration session before it returns, so `pool.Shutdown` does not wait
on one; the integration test checks that the pooled sessions come back with
server-default settings and no advisory lock. That test guards the success
path only; go-migrations v5's own tests cover the path where a session is
discarded. Build
deployment images with an explicit output path such as
`go build -o /app/migrate .`.

Do not run migrations implicitly during service startup. Supply a dedicated
DDL identity and review the plan, locks, statement timeout, and rollback
strategy before deploying a migration.

Choose the next guide in the [documentation index](../../docs/README.md)
or return to the [repository entry](../../README.md) for installation and ownership.
