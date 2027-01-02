# API reference

[Documentation index](README.md) · [Repository entry](../README.md)

The authoritative signature reference is `go doc`; this page describes the
stability and behavior of each public surface.

## Configuration

- `Config` owns DSN, finite timeouts, pool sizes, connection lifetimes, startup
  policy, typed TLS override, per-connection initialization, a native
  `*pgxpool.Config` hook, and an optional bounded observer.
- `Config.Configure` is a trusted native extension boundary. Returned errors
  are preserved safely; panics propagate and must not represent expected hook
  rejection.
- `PrepareConfig(ctx, input)` admits DSN and native shapes around explicit
  application resolution and context-aware Configure; collaborator panics
  propagate.
- `ResolveNativeDSN` is an explicit opt-in resolver that uses pgx's native
  parser and its ambient environment and files. Nothing is resolved by default.
- `Config.Limits` budgets accept only reductions, except
  `MaximumProtocolMessageBodyBytes`, which may be raised up to
  `MaximumProtocolMessageBodyCeiling` for pools that read rows over 8 MiB.
- `ConfigError` identifies a field. `Unwrap` exposes only safe hook causes; DSN
  parser causes are deliberately withheld because upstream text may change.
- `PoolConfig` is an alias, not a wrapper, for `pgxpool.Config`.

## Pool and health

- `Connect` returns `*Pool`; lazy startup is the default.
- `Exec`, `Query`, `QueryRow` and `BeginTx` use `Acquire` for admission, then
  pass the original context to pgx. See [connection ownership](pool-and-lifecycle.md#timeouts).
- `Raw` returns the exact native `*pgxpool.Pool` without these admission checks.
- `Acquire`, `Ping`, and `Shutdown` honor the earlier caller or configured
  deadline. `Shutdown` closes admission once, lets callers wait independently,
  and may return while shared native shutdown continues.
- `Readiness` contacts PostgreSQL. `Liveness` only reports whether shutdown has
  begun. `Stats` copies native pgxpool counters and gauges.

## Transactions

- `Beginner` matches pgx values with `BeginTx`.
- `TransactionOptions` embeds `pgx.TxOptions` and adds cleanup timeout and
  observation.
- `RunTransaction` invokes the closure once, never retries it, commits success,
  rolls back error, panic, or goroutine termination with an uncanceled bounded
  cleanup context, joins callback and rollback failures, and re-panics the
  original panic value.
- `RunSavepoint` uses pgx pseudo-nested transactions, which issue explicit
  savepoint SQL. `SavepointOptions` selects cleanup timeout and observation.
- `*RollbackError` unwraps a failed cleanup after a callback error in either
  runner. A rollback reporting only `pgx.ErrTxClosed` adds no second failure.

## Errors

- `Classify` returns `ErrorInfo` while preserving the exact input in `Cause`
  and the native `*pgconn.PgError` in `Postgres`.
- `SQLState`, `IsKind`, constraint predicates, context timeout/cancellation,
  ambiguous server query/lock predicates, connectivity, pool exhaustion, and
  `IsRetryable` are inspection helpers. `IsRetryable` is advice only, requires
  safe-before-send evidence for connectivity, and never executes work.
- `Detail` and `Hint` may contain values and are unsafe to log by default.

## Observability

- `Observer`, `ObserverFunc`, and `Observation` carry fixed operation, outcome,
  duration, SQLSTATE, classification, and optional pool gauges only.
- `NewSlogObserver` emits those bounded fields through standard `slog`.
- `adapters/otel.New` builds standard OpenTelemetry duration, count, and pool
  connection instruments.

## Testing

- `postgrestest.Open` owns an isolated database, waits for readiness and
  invokes `Config.Setup` once with its DSN. A container is the default;
  `HostPort` supports stable-endpoint stop/restart tests.
- `postgrestest.OpenExternal` with a nonblank
  [external PostgreSQL URL](testing.md#external-postgresql) selected by
  `ExternalConfig.DSNEnv` returns a fixture with a nil `Container()`.
  `ExactNames` creates an exact database and superuser. `CleanupCreatedRoles` additionally claims
  new roles on a disposable, process-exclusive cluster.
- Setup failure, panic and goroutine termination trigger bounded cleanup.
  External mode hides driver diagnostics and callback messages while keeping
  setup errors matchable with `errors.Is`. Setup panic values are unchanged.
- `Database.Shutdown` starts one caller-independent bounded termination and
  returns its shared result to concurrent and repeated callers.
- `RunIsolated` executes a test callback once in a real pgx transaction that
  always rolls back with bounded cleanup. Callback and rollback errors remain
  inspectable, panic values are preserved, and `testing.T.FailNow` cannot skip
  rollback. A cleanup panic cannot replace a returned callback error or a
  terminal callback path; after a successful callback it propagates rather
  than falsely reporting successful isolation.

## Service lifecycle adapter

`adapters/service.New` adapts either a constructor-created or existing pool to a
Service v3 `service.Component`. Constructor results are adapter-owned. Existing resources
remain shared unless ownership is explicitly transferred. Startup ping is
optional, readiness is opt-in through `Adapter.Readiness`, partial startup
failure closes only owned resources, and repeated shutdown closes an owned
resource once.

`Component` and `Readiness` use `github.com/faustbrian/go-service/v3` types.
Register only one component per adapter; it does not support restart. A
`Resource` is any value with `Ping` and `Shutdown`, which `*postgres.Pool`
satisfies.

The adapter adds no retry policy and does not change PostgreSQL error
classification. Caller and service contexts remain observable, while the
resource retains its own ping and shutdown bounds.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
