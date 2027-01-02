# sqlc integration

[Documentation index](README.md) · [Repository entry](../README.md)

Generated pgx/v5 code usually exposes a `DBTX` interface and
`Queries.WithTx(pgx.Tx)`. Pass `*postgres.Pool` to DBTX interfaces that need
`Exec`, `Query` and `QueryRow`. The transaction callback receives a
`pgx.Tx` for `WithTx`. Generators requiring additional native operations
such as batches still need a native handle.

```go
queries := db.New(pool)

err := postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{},
    func(ctx context.Context, tx pgx.Tx) error {
        qtx := queries.WithTx(tx)
        account, err := qtx.LockAccount(ctx, accountID)
        if err != nil {
            return err
        }
        return qtx.UpdateBalance(ctx, db.UpdateBalanceParams{
            ID: account.ID,
            Balance: account.Balance + delta,
        })
    },
)
```

Do not add an adapter around every generated method. Keep the generated query
API and pgx types visible. For telemetry query names, use trusted static names
from generated methods or caller code and configure the allow-list in
`github.com/faustbrian/go-telemetry/v4/instrumentation/postgres`; never derive metric labels from SQL,
arguments, tenant IDs, or unbounded request input.

```go
queryCtx := telemetrypostgres.ContextWithOperation(ctx, "accounts.lock")
account, err := queries.LockAccount(queryCtx, accountID)
```

Only names present in the tracer's finite `Operations` allow-list are emitted;
unknown names collapse to its fixed default.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
