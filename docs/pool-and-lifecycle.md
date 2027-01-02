# Pool construction and lifecycle

[Documentation index](README.md) · [Repository entry](../README.md)

## Connection strings

`PrepareConfig` requires an explicit application resolver; nothing is resolved
by default. The library parses PostgreSQL strings and acquires ambient defaults
only when the application selects `ResolveNativeDSN`. Native-parser hosted
controls include percent-encoded credentials,
quoted keyword values, IPv6, Unix sockets, and multi-host fallback lists. The
package never returns the input DSN in its own validation errors. Treat the
native parsed configuration and `Database.DSN()` test helper output as secrets.

### Require the source identity in the connection string

If a role must not fill missing credentials from the environment, call
`ValidateExplicitDSN` on its secret before selecting `NativeConfig`. A URL
must supply a username, password, host and database in its authority and
path. Percent-encode spaces and reserved characters in credentials. In
keyword syntax, supply `host`, `dbname` (or `database`), `user` and
`password` once each. Quote values containing whitespace or escape the
next byte with a backslash. Each host in a list must be explicit.
Use keyword syntax for lists containing IPv6 addresses. The
check refuses service indirection, host-address overrides and duplicate
identity fields rather than guessing which principal should win.

Admission checks declarations only, up to the default DSN byte limit.
It does not acquire credentials, validate TLS material, resolve names or
contact the database. Keep the original value secret and pass it unchanged
to native resolution. A caller that needs separate trust roots, port or TLS
mode must still set and enforce them. Explicit credentials do not disable
pgx's native defaults for other settings. This check is not a filter for
connection options from untrusted users.

## Sizing

Start from the PostgreSQL connection budget, subtract administration,
migration, replication, and failover headroom, then divide the remainder among
maximum concurrently deployed application replicas. `MaxConns=10` is a finite
library default, not a universal recommendation. `MinIdleConns` reduces cold
acquisition latency but creates connections proactively.

## Timeouts

`ConnectTimeout` bounds each network connection. `AcquireTimeout` bounds queue
wait plus any connection establishment performed for acquisition. Request
deadlines earlier than these values win. `PingTimeout` applies to startup and
readiness. Query deadlines remain caller-owned and must be applied to every
request or job context.

Pass `pool` directly to generated queries and transaction runners. Its
`Exec`, `Query`, `QueryRow` and `BeginTx` all enter through `Acquire`, so
a busy pool can return `ErrAcquireTimeout` while the caller still has time.
The acquire observer measures the wait, not SQL execution. Calls through
`Raw()` bypass this policy.

`Exec` returns its connection on exit. Close `Query` rows or consume them to
completion and check `Err`. Always scan a `QueryRow` result, even if the request
ended. A successful `BeginTx` holds the connection until commit or rollback,
not just until a savepoint ends. A canceled context alone does not finalize
a transaction. Do not retain native connections borrowed from rows or transactions.

## Startup

Use `Connect(ctx, config)` for resource acquisition. A nil context returns
`ErrContextRequired`, and an already-canceled context returns its cause before
configuration callbacks or pool construction.

`StartupPing` explicitly requests a check of DNS, transport, TLS, authentication,
server acceptance, session initialization, and one pool acquisition before the
application announces startup. `StartupLazy` is zero/default and rejects final
positive minima so native construction cannot proactively create connections.
Unavailable endpoints, wrong-protocol listeners, rejected authentication, and
strict-TLS mismatches have bounded secret-safe startup regressions.

DNS lookup and caching remain native Go/pgx behavior and occur when pgx opens a
connection; this package keeps no resolver cache. Stop/restart recovery is
proven on a stable endpoint. Deployments that change DNS answers must test their
resolver TTL, network, and failover policy explicitly.

## Session initialization

`SessionInit` runs once for every newly established connection, after a native
`AfterConnect` hook. A native hook error skips session initialization. Any
session initialization error rejects the connection and is preserved through
`errors.Is` and `errors.As`. Keep the hook idempotent, bounded by its context,
and free of process-external side effects.

## Native hook lifecycle

`Config.Configure(ctx, native)` receives the preparation deadline after typed
defaults. Credential shapes and finite native invariants are revalidated after
it returns. Hook ownership and failure behavior remain explicit:

| Hook | Failure behavior |
| --- | --- |
| `Configure` | returned errors become secret-safe `ConfigError` values with the original cause |
| `BeforeConnect` / `AfterConnect` | errors reject connection creation and remain inspectable from fail-fast startup |
| `PrepareConn` | an error fails the acquire; false with nil destroys the connection and lets pgx retry |
| `AfterRelease` | false destroys the released connection instead of returning it to the pool |
| `BeforeClose` / `ShouldPing` / tracers | native pgx behavior is preserved |

Hook panics are trusted-code failures and are deliberately not converted into
database errors. Depending on the pgx execution path, a panic can terminate the
calling or a pool-owned goroutine and therefore the process. Hooks must return
errors for expected rejection. Prefer `PrepareConn`; pgx deprecates
`BeforeAcquire`. Subprocess integration tests exercise panic propagation through
all four connection-lifecycle hooks without allowing an expected process crash
to terminate the surrounding suite.

## Saturation

When the configured acquisition deadline expires, the error matches
`ErrAcquireTimeout` and `context.DeadlineExceeded`. It also matches
`ErrPoolExhausted`, and classifies as `ErrorPoolExhaustion`, only when the
contemporaneous pool snapshot shows every slot acquired or constructing. An
earlier caller deadline or cancellation retains its context classification.
Inspect `Stats.AcquiredConns`, `IdleConns`, `EmptyAcquireCount`, and
`EmptyAcquireWaitTime`. Do not increase pool size before ruling out leaked
connections, long transactions, slow queries, and excessive concurrency.
Canceled waiters are removed and do not prevent later acquisition. The package
inherits pgxpool scheduling and does not promise waiter ordering or fairness.

## Shutdown

`Shutdown` closes admission and starts native shutdown exactly once. pgxpool
must wait for borrowed connections, but each caller stops waiting at its own or
the configured deadline and returns `ErrShutdownTimeout`. Native shutdown
continues in one background goroutine, and later callers observe the same
terminal result. Stop accepting work, cancel
workers, wait for handlers, then shut down the pool. Returning borrowed
connections is mandatory.

## database/sql handle

`pool.SQLDB()` returns one `*sql.DB` over the native pool for libraries that
take `database/sql`. go-migrations v5 takes the native pool from `Raw()`
instead; see [migrations](migrations.md). The pool owns the handle: do not close
it. `Shutdown` closes the handle before closing the native pool; a handle
requested after `Shutdown` starts is already closed. The handle keeps no idle
connections of its own and uses the same connections as native callers, so
session state it changes persists to them. Use a dedicated small pool for
session-changing work such as migrations.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
