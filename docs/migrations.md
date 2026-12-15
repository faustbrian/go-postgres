# migrations integration

[Documentation index](README.md) · [Repository entry](../README.md)

`postgres` does not run migrations during service startup. Schema changes
have different locking, permissions, rollout, and failure semantics from
ordinary application traffic and should be executed as an explicit deployment
step or Kubernetes Job.

A migration job needs no adapter: `pool.SQLDB()` (go-postgres v3.3.0 and
later) returns a `*sql.DB` owned by the pool, and `NewEmbedSource`
(go-migrations v4.1.0 and later) reads embedded SQL files.

```go
//go:embed migrations/*.sql
var migrationFiles embed.FS

func migrate(ctx context.Context, pool *postgres.Pool) error {
	source, err := migrations.NewEmbedSource(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	backend, err := migrationpostgres.New(pool.SQLDB())
	if err != nil {
		return err
	}
	runner, err := migrations.NewRunner(source, backend)
	if err != nil {
		return err
	}
	_, err = runner.Up(ctx)
	return err
}
```

Do not close the handle; `pool.Shutdown` closes it. `SQLDB` shares the pool's
connections, so session state a migration changes (for example `SET`,
`SET ROLE`, or a `RESET` that drops `SessionInit` values) stays on those
connections for later native users; returning a connection from the
`*sql.DB` only releases it to the pool. Run migrations on a dedicated small
pool for the migration job, as the example does, not on the application's
serving pool.

Use the executable [`migrations` example](../examples/migrations/), which still
targets the published v1 API until it adopts v3 after publication, with its
`database/sql` PostgreSQL adapter and the same secret source as the service.
It constructs the owned `postgres` pool, exposes it through pgx's standard
library bridge, and applies embedded migrations from a dedicated process.
Give the migration identity only the DDL permissions it needs. Application
roles should normally have narrower DML permissions.

Recommended deployment order:

1. run backward-compatible expand migrations;
2. deploy code that can use old and new schema forms;
3. backfill with bounded batches and observable progress;
4. switch reads/writes;
5. run contract migrations only after old code cannot return.

The [Kubernetes migration Job](../examples/kubernetes/migration-job.yaml) runs
that dedicated command with a secret reference, deadline, and no automatic retry.
Tune retry policy to the migration tool's advisory-lock and idempotency
contracts.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
