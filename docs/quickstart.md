# Quickstart

[Documentation index](README.md) · [Repository entry](../README.md)

Install the module and create one application-owned pool:

```sh
go get github.com/faustbrian/go-postgres/v3@v3
```

For a complete compiler-built program, use the
[`examples/service`](../examples/service/main.go) entry point. From a repository
checkout with a development PostgreSQL instance available:

```sh
DATABASE_URL='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable' \
  go run ./examples/service
```

The package-level construction flow is:

```go
pool, err := postgres.Connect(ctx, postgres.Config{
	ResolveDSN:      postgres.ResolveNativeDSN, // explicit ambient pgx parsing; see the migration guide
	StartupPolicy:   postgres.StartupPing,
	DSN:             os.Getenv("DATABASE_URL"),
	MaxConns:        20,
	MinIdleConns:    2,
	AcquireTimeout:  2 * time.Second,
	PingTimeout:     time.Second,
	ShutdownTimeout: 10 * time.Second,
	SessionInit: func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET statement_timeout = '5s'")
		return err
	},
})
if err != nil {
	return err
}
defer pool.Shutdown(context.Background())
```

`postgres.NativeConfig(dsn)` returns the same `ResolveDSN` choice with every
other field at its default, for a one-line start.

`Connect` admits the DSN before explicit application resolution and constructs
the native pool. The example explicitly requests a startup ping. The default
`StartupLazy` requires zero final minima and performs no proactive connection.
See [resolver ownership and migration](migration.md#v1-to-v2-safe-configuration).

Pass the pool directly to keep the configured acquisition timeout:

```go
var count int
err := pool.QueryRow(ctx, "SELECT count(*) FROM jobs").Scan(&count)
```

Use the transaction runner when cleanup and error composition matter:

```go
err := postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{},
    func(ctx context.Context, tx pgx.Tx) error {
        _, err := tx.Exec(ctx, "UPDATE jobs SET claimed_at = now() WHERE id = $1", id)
        return err
    },
)
```

Read [TLS](tls.md), [pool lifecycle](pool-and-lifecycle.md), and
[transactions](transactions.md) before production deployment. Additional
compiler-built examples cover [workers](../examples/worker/main.go),
[sqlc](../examples/sqlc/main.go), and a dedicated
[migration job](../examples/migrations/README.md). The migration job still uses
the published v1 API until it adopts v3 after publication.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
