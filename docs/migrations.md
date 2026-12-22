# migrations integration

[Documentation index](README.md) · [Repository entry](../README.md)

`postgres` does not run migrations during service startup. Schema changes
have different locking, permissions, rollout, and failure semantics from
ordinary application traffic and should be executed as an explicit deployment
step or Kubernetes Job.

A migration job needs no adapter: go-migrations v5 drives PostgreSQL through
pgx, so its backend takes the pool's native `*pgxpool.Pool` from
`pool.Raw()`, and `NewEmbedSource` reads embedded SQL files. Use
go-migrations v5.0.1 or later.

```go
//go:embed migrations/*.sql
var migrationFiles embed.FS

func migrate(ctx context.Context, pool *postgres.Pool) error {
	source, err := migrations.NewEmbedSource(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	backend, err := migrationpostgres.New(pool.Raw())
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

The backend borrows the pool and does not close it; `pool.Shutdown` does,
after `migrate` returns. Each migration session leases one pooled connection
and the runner releases it before returning, so size the pool for the
sessions the job runs at once. A session whose state is uncertain is closed
rather than returned to the pool. `Raw()` bypasses the wrapper's acquisition
bounds and observations, and a migration changes session settings such as
`statement_timeout` while it runs, so run migrations on a dedicated small
pool for the migration job, as the example does, not on the application's
serving pool. After a migration that runs outside a transaction, v5 runs
`RESET statement_timeout`, which restores the role or database default, so a
`statement_timeout` that `SessionInit` set on a migration-pool connection is
lost for the rest of that connection's lifetime.

Do not pass `pool.SQLDB()` to go-migrations v4. Under pgx stdlib, v4 returns
a session it meant to discard to the pool with its settings and any advisory
lock still on it. Move to go-migrations v5 instead.

Use the executable [`migrations` example](../examples/migrations/) with the
same secret source as the service. It constructs a dedicated small `postgres`
pool, passes `pool.Raw()` to the go-migrations PostgreSQL backend, and
applies embedded migrations from a dedicated process.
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
