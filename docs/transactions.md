# Transactions and savepoints

[Documentation index](README.md) · [Repository entry](../README.md)

`RunTransaction` accepts a `*postgres.Pool` or any native pgx `BeginTx` implementation and embeds
`pgx.TxOptions`, including isolation, access mode, and deferrability.

| Dimension | Native pgx values | PostgreSQL behavior |
| --- | --- | --- |
| isolation | `ReadUncommitted`, `ReadCommitted`, `RepeatableRead`, `Serializable` | PostgreSQL accepts all four; read-uncommitted behavior is read committed |
| access | `ReadWrite`, `ReadOnly` | read-only rejects writes to non-temporary tables |
| deferrability | `NotDeferrable`, `Deferrable` | deferrable affects only serializable read-only transactions |

The integration suite crosses all four isolation levels with both access modes
and both deferrability modes on every supported PostgreSQL major. Native
`BeginQuery` and `CommitQuery` remain advanced pgx escape hatches owned by the
caller; this package does not rewrite them.

| Path | Finalization |
| --- | --- |
| callback returns nil | commit once |
| callback returns error | rollback once; join rollback failure |
| callback panics | rollback once; re-panic original value |
| callback terminates its goroutine | rollback once; observe `aborted` |
| callback context canceled and returns error | rollback with a bounded context derived using `context.WithoutCancel` |
| begin fails | callback is not invoked |
| commit returns an error | preserve commit error; pgx defines the transaction as closed or failed |
| commit panics | attempt bounded rollback once; re-panic original value |

On callback panic or goroutine termination, rollback is still attempted once.
A panic from cleanup cannot replace a callback error or panic, or convert
`runtime.Goexit` into a different panic. Returned callback errors continue to
join ordinary rollback errors so both remain inspectable. A panic raised by
trusted native code during commit or savepoint release also triggers bounded
rollback before the original panic propagates. With `*postgres.Pool`, the
runner keeps the connection through that attempt even if PostgreSQL already
acknowledged COMMIT before a trace hook panicked. Cleanup cannot undo a
successful commit. Do not retry on the assumption that the work rolled back.

For a standalone `pool.BeginTx`, calling Commit or Rollback ends the lease,
including when a native callback panics. A later finalization call returns
`pgx.ErrTxClosed` without issuing SQL on a returned connection. If native commit
or rollback panics, the pool retires the physical session instead of lending
it to a new caller. This does not change the transaction's outcome.

Use `errors.AsType` with `*postgres.RollbackError` to inspect the cleanup
failure separately from the callback. Its cause may include database details.
The callback is the first joined error, followed by any cleanup failure.

If rollback returns only `pgx.ErrTxClosed`, possibly wrapped, the runner
keeps the callback failure without adding a cleanup error. This says nothing
about durability. A callback that finalized its own transaction could already
have committed. Even a failed savepoint release can close the child while
leaving its parent unable to execute statements. Return any such error to
the parent and let it roll back.

The closure runs exactly once. The package never retries it because HTTP calls,
messages, file writes, or other external effects cannot be rolled back with
PostgreSQL. Use `IsSerializationFailure`, `IsDeadlock`, and `IsRetryable` to
drive an application-owned retry around a closure proven to contain only safe
effects.

## Default transactions and nested lookups

Use `RunWithBegin` when the database exposes `Begin(ctx)`, or when cleanup
must finish within a separate work budget. Pass the method value itself:
`conn.Begin` or `parent.Begin`. The last form starts a child
savepoint. Only the child is finalized. Releasing it does not commit its
parent. For explicit isolation or access modes, use `RunTransaction` or
`RunRollbackOnly` with native transaction options.

`BeginOptions{}` commits successful work. Set `RollbackOnly: true` to
discard it, even when the callback succeeds. A rollback failure after a
successful callback returns a `*RollbackError`; after a failed callback
both errors remain available. No error triggers a retry.

A query can have a short deadline and still need time to return a connection.
Set `CleanupDeadline` to the absolute limit for that work, not the earlier
query deadline. The rollback budget starts when cleanup starts and ends at
the earlier of this limit and `CleanupTimeout` (five seconds by default).
The zero timestamp adds no limit. An expired deadline stays expired.
Neither option changes when the body or commit must finish. The deadline
is cooperative: a driver that ignores cancellation can still block.

If you own a transaction across several calls, pass the result of
`tx.Rollback(ctx)` to `ClassifyRollbackError` before joining it with a read
error. A closed transaction alone adds no failure, but a closed transaction
joined with a connection failure does. The owner still sets the cleanup
deadline and releases the connection.

## Roll back a successful callback

Use `RunRollbackOnly` when successful work must end with rollback rather
than commit. It uses the same native options and observer as `RunTransaction`.
It never calls `Commit`, so pgx's `CommitQuery` does not run. Set read-only
mode separately if the database should also restrict writes.

```go
options := postgres.TransactionOptions{
	TxOptions: pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
	CleanupTimeout: 2 * time.Second,
}
var count int64
err := postgres.RunRollbackOnly(ctx, pool, options, func(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, "SELECT count(*) FROM jobs").Scan(&count)
})
if err != nil {
	return err // Do not publish count when cleanup failed.
}
```

After a nil callback result, a rollback failure returns a standalone
`*postgres.RollbackError`. If the callback also fails, inspect the two
causes as above. The transaction observation includes cleanup: failure is
an error, not a successful commit. A cleanup panic after a successful
callback propagates. The callback still borrows the transaction; an
already closed handle does not prove that its changes were discarded.
Rollback cannot undo sequence increments or external effects.

## Savepoints

`RunSavepoint` calls `pgx.Tx.Begin`, which creates a pseudo-nested transaction
using `SAVEPOINT`, `RELEASE SAVEPOINT`, and `ROLLBACK TO SAVEPOINT`.
`SavepointOptions` adds bounded cleanup and observation without changing those
semantics. A savepoint can recover part of a transaction, but it does not
create independent commit durability and cannot undo external effects.
Real PostgreSQL evidence nests two levels, rolls back the inner level, releases
the outer level, and verifies only the outer write persists with its parent
transaction.

Keep transactions short. Never wait for user input or remote services while
holding locks. Always pass the operation context to every pgx call.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
