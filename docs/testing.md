# Testing with PostgreSQL

[Documentation index](README.md) · [Repository entry](../README.md)

Use `postgrestest` when behavior depends on SQLSTATE, isolation, locking,
constraints, cancellation, session state, pool saturation, or connection loss.
A fake is not equivalent evidence.

```go
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
defer cancel()

database, err := postgrestest.Open(ctx, postgrestest.Config{
    Image: "postgres:18-alpine",
    Setup: func(ctx context.Context, dsn string) error {
        pool, err := pgxpool.New(ctx, dsn)
        if err != nil {
            return err
        }
        defer pool.Close()
        _, err = pool.Exec(ctx, schemaSQL)
        return err
    },
})
if err != nil {
    t.Fatal(err)
}
t.Cleanup(func() { _ = database.Shutdown(context.Background()) })
```

The repository integration suite selects its image with `POSTGRES_VERSION`.
Choose supported majors explicitly for a matrix; the shared bounded carrier
does not itself run every major. Keep tests deterministic: use isolated tables or
databases, explicit timeouts, channel synchronization for contention, and
server-side primitives rather than arbitrary sleeps where possible.

The same matrix verifies every pgx isolation/access/deferrability combination,
native connection-hook failures, false-with-nil rejection, replacement, and
panic propagation, canceled-waiter cleanup, strict TLS refusal, authentication
redaction, commit-panic cleanup, and stop/restart recovery.

`CleanupTimeout` bounds container termination even after the setup context is
canceled. Setup errors, panics, and `testing.T.FailNow` clean up the owned
container; the original setup error or panic is preserved even if termination
also panics. `Shutdown` starts termination once, continues after an individual
caller stops waiting, and shares the terminal result with later callers. Set
`HostPort` only when a stop/start test requires a stable loopback endpoint, and
ensure the selected port is isolated from concurrent jobs.

## External PostgreSQL

For CI without a container runtime, give `ExternalConfig.DSNEnv` the **name** of a
variable containing the maintenance URL of one disposable PostgreSQL server.
Use a `postgres://` or `postgresql://` URL with login credentials in the
authority, the maintenance database in the path, and connection options such
as `sslmode` in the query. A local Unix socket directory can be specified with
`?host=/absolute/socket/directory`. Do not override identity through query
parameters, service files or startup options. Keep the URL and fixture DSN
out of logs.

```go
db, err := postgrestest.OpenExternal(ctx, postgrestest.ExternalConfig{
    Config: postgrestest.Config{Database: "store_test"},
    DSNEnv: "TEST_DATABASE_URL",
})
if err != nil {
    t.Fatal(err)
}
t.Cleanup(func() {
    if err := db.Shutdown(context.Background()); err != nil {
        t.Error(err)
    }
})
```

An empty setting or a blank variable uses the normal container path. An
invalid nonblank value fails without starting a container. External startup
retries readiness until the caller deadline or two minutes, whichever comes
first. Setup still receives the caller context and must honor cancellation.
`Container()` is nil; do not use this mode for native stop/restart tests.

By default the service login needs `CREATEDB` and access to
`pg_catalog.pg_control_system()` for cluster identification. The database
gets a random suffix; long prefixes are shortened at a UTF-8 boundary to keep
the entire identifier within 63 bytes. The DSN retains the login and URL
options. Shutdown forcibly disconnects remaining clients of that database
and drops it, not the server. It does not sweep roles by default.

**Only on a private, disposable cluster:**

- Set `ExactNames` when the test requires a specific database and
  owner. Supply `Database`, `Username` and `Password` explicitly. Container
  defaults apply when omitted. The maintenance login must be a superuser;
  the fixture creates and later drops its own superuser login. Use synthetic
  credentials and configure the server not to log credential-bearing DDL.
  Existing objects cause startup failure. Concurrent opens that need the
  same database or login wait in this process until shutdown or cancellation.
- Set `CleanupCreatedRoles` only if **one test process owns all new roles on
  the entire cluster**. PostgreSQL cannot attribute a role to the database
  that created it. The first opting-in fixture records existing role OIDs
  before creating its login. The last overlapping fixture drops every new
  role, including roles created outside Setup. This covers openings in
  progress and fixtures using other maintenance databases on the same
  cluster. Run test packages serially (`go test -p=1`) and never point this
  mode at a shared service. Concurrent tests must use distinct test-role
  names. A working directory, schema or database is not a cluster boundary.

Reserve the fixture names exclusively for this process. Do not create,
rename, replace or transfer those objects through another client. Use a
stable endpoint and close application pools before calling `Shutdown`.
Keep the test service available until cleanup completes. If a CREATE loses
its acknowledgement,
cleanup rechecks the reserved, previously absent name on the same cluster.
The exact login gains privileges only after the database and login OIDs are
known. After a connection loss with uncertain DDL ownership, a cleanup
timeout or a failed drop, inspect the disposable cluster
before reusing it. The helper does not adopt objects left over by an earlier
process. External startup errors omit native diagnostics. External setup errors
preserve `errors.Is` but do not expose callback text or an unwrapped error
chain. Do not include secrets in panic values; these propagate unchanged.

The package's integration tests create their own disposable server unless
`POSTGRESTEST_DISPOSABLE_URL` supplies an exclusive cluster with an
administrative login. That setting is for this repository's tests only, not a
default read by either opener.

## Transaction isolation helper

`postgrestest.RunIsolated` begins a real pgx transaction, invokes the callback
once, and always rolls back with a fresh five-second cleanup context. Callback
and rollback failures are joined, while a panic is rolled back before the
original value is re-panicked. A callback that calls `testing.T.FailNow` also
rolls back before its goroutine terminates. A cleanup panic cannot replace a
returned callback error or either terminal callback path. With no earlier
callback cause, the cleanup panic propagates rather than returning success:

```go
err := postgrestest.RunIsolated(ctx, pool.Raw(), func(ctx context.Context, tx pgx.Tx) error {
    queries := sqlcgen.New(tx)
    return queries.CreateWidget(ctx, sqlcgen.CreateWidgetParams{
        ID:   1,
        Name: "isolated",
    })
})
```

Use it only when the code under test remains on the supplied transaction. It
cannot isolate code that commits, opens another connection, uses
non-transactional DDL, or produces process-external side effects.

Transaction-isolated tests are appropriate only when code does not commit,
open additional connections, use non-transactional DDL, or depend on session
state outside the test transaction. Otherwise create isolated schema/database
fixtures and clean them explicitly.

Choose the next guide in the [documentation index](README.md)
or return to the [repository entry](../README.md) for installation and ownership.
