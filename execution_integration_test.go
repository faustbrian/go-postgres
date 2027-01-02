//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	postgres "github.com/faustbrian/go-postgres/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestStoreCallsUsePoolAdmission(t *testing.T) {
	var acquisitions []postgres.Observation
	pool, err := postgres.Connect(t.Context(), postgres.Config{
		ResolveDSN: postgres.ResolveNativeDSN, DSN: integrationDatabase.DSN(),
		StartupPolicy: postgres.StartupPing, MaxConns: 1, AcquireTimeout: 75 * time.Millisecond,
		Observer: postgres.ObserverFunc(func(_ context.Context, event postgres.Observation) {
			if event.Operation == postgres.OperationAcquire {
				acquisitions = append(acquisitions, event)
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closePool(t, pool)
	held, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"Exec", func() error {
			_, err := pool.Exec(ctx, "SELECT 1")
			return err
		}},
		{"Query", func() error {
			rows, err := pool.Query(ctx, "SELECT 1")
			defer rows.Close()
			_, valueErr := rows.Values()
			if rows.Next() || !errors.Is(rows.Err(), err) || !errors.Is(rows.Scan(), err) || !errors.Is(valueErr, err) {
				t.Fatal("query failure not retained by rows")
			}
			if rows.Conn() != nil || rows.TypeMap() != nil || rows.FieldDescriptions() != nil ||
				rows.RawValues() != nil || rows.CommandTag().String() != "" {
				t.Fatal("failed rows exposed a connection or result")
			}
			return err
		}},
		{"QueryRow", func() error {
			return pool.QueryRow(ctx, "SELECT 1").Scan(new(int))
		}},
		{"RunTransaction", func() error {
			return postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{}, func(context.Context, pgx.Tx) error {
				t.Error("transaction started without the only connection")
				return nil
			})
		}},
	} {
		before := len(acquisitions)
		err := op.run()
		if !errors.Is(err, postgres.ErrAcquireTimeout) || !postgres.IsPoolExhaustion(err) || ctx.Err() != nil {
			t.Fatalf("%s: acquisition = %v, caller = %v", op.name, err, ctx.Err())
		}
		if len(acquisitions) != before+1 || acquisitions[before].Outcome != postgres.OutcomeError {
			t.Fatalf("%s: acquire observations = %+v", op.name, acquisitions[before:])
		}
	}

	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, err := pool.Exec(canceled, "SELECT 1"); !errors.Is(err, context.Canceled) || errors.Is(err, postgres.ErrAcquireTimeout) {
		t.Fatalf("caller cancellation = %v", err)
	}

	held.Release()
	var value int
	if err := pool.QueryRow(ctx, "SELECT $1::integer FROM pg_sleep(0.15)", 42).Scan(&value); err != nil || value != 42 {
		t.Fatalf("SQL outliving connection budget = %d, %v", value, err)
	}
	if err := pool.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT 1").Scan(&value); !errors.Is(err, postgres.ErrPoolClosed) {
		t.Fatalf("after shutdown = %v", err)
	}
}

func TestQueryOwnershipAgainstPostgreSQL(t *testing.T) {
	pool := integrationPool(t, 1)
	ctx := t.Context()
	assertHeld := func(want int32) {
		t.Helper()
		if got := pool.Stats().AcquiredConns; got != want {
			t.Fatalf("acquired connections = %d, want %d", got, want)
		}
	}

	tag, err := pool.Exec(ctx, "SELECT $1::integer", 42)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("Exec: %v, %v", tag, err)
	}
	assertHeld(0)
	_, err = pool.Exec(ctx, "SELECT 1/0")
	if state, ok := postgres.SQLState(err); !ok || state != "22012" {
		t.Fatalf("execution error = %v", err)
	}
	assertHeld(0)

	result := pool.QueryRow(ctx, "SELECT 1 WHERE false")
	assertHeld(1)
	if err := result.Scan(new(int)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("empty row: %v", err)
	}
	assertHeld(0)

	rows, err := pool.Query(ctx, "SELECT $1::integer", 7)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("missing row: %v", rows.Err())
	}
	values, err := rows.Values()
	if err != nil || len(values) != 1 || values[0] != int32(7) {
		t.Fatalf("Values = %#v, %v", values, err)
	}
	assertHeld(1)
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("after first row: %v", rows.Err())
	}
	assertHeld(0)
	rows.Close()

	rows, err = pool.Query(ctx, "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() || rows.Scan(new(time.Time)) == nil {
		t.Fatal("expected incompatible scan to fail")
	}
	assertHeld(0)

	_, err = pool.Query(ctx, "SELECT 1", 42)
	if err == nil {
		t.Fatal("expected excess argument to fail")
	}
	assertHeld(0)
}

func TestPoolTransactionLeaseAgainstPostgreSQL(t *testing.T) {
	pool := integrationPool(t, 1)
	ctx := t.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var access string
	if err := tx.QueryRow(ctx, "SHOW transaction_read_only").Scan(&access); err != nil || access != "on" {
		t.Fatalf("read-only access = %q, %v", access, err)
	}
	if err := postgres.RunSavepoint(ctx, tx, postgres.SavepointOptions{}, func(context.Context, pgx.Tx) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if pool.Stats().AcquiredConns != 1 {
		t.Fatal("releasing a savepoint retired its parent")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("duplicate finalization: %v", err)
	}
	if pool.Stats().AcquiredConns != 0 {
		t.Fatal("commit did not release its connection")
	}

	if _, err := pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "INVALID"}); err == nil {
		t.Fatal("invalid BEGIN succeeded")
	}
	if pool.Stats().AcquiredConns != 0 {
		t.Fatal("failed begin stranded a connection")
	}
	err = postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT 1/0")
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "22012" || pool.Stats().AcquiredConns != 0 {
		t.Fatalf("failed transaction: %v, acquired %d", err, pool.Stats().AcquiredConns)
	}
}

func TestPoolLeaseSurvivesNativePanic(t *testing.T) {
	pool, err := postgres.Connect(t.Context(), postgres.Config{
		ResolveDSN: postgres.ResolveNativeDSN, DSN: integrationDatabase.DSN(),
		StartupPolicy: postgres.StartupPing, MaxConns: 1,
		Configure: func(_ context.Context, config *postgres.PoolConfig) error {
			config.ConnConfig.Tracer = panicQueryTracer{prefix: "panic"}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closePool(t, pool)
	ctx := t.Context()
	for _, op := range []struct {
		name string
		run  func()
	}{
		{"Exec", func() { _, _ = pool.Exec(ctx, "panic") }},
		{"Query", func() { _, _ = pool.Query(ctx, "panic") }},
		{"QueryRow", func() { _ = pool.QueryRow(ctx, "panic").Scan(new(int)) }},
		{"Scan", func() { _ = pool.QueryRow(ctx, "SELECT 1").Scan(panicScanner{}) }},
		{"BeginTx", func() { _, _ = pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "panic"}) }},
	} {
		t.Run(op.name, func(t *testing.T) {
			defer func() {
				if failure := recover(); failure == nil {
					t.Fatal("expected native callback panic")
				}
				// pgx destroys a busy connection asynchronously after a panic.
				// A new command must be able to borrow the sole slot again.
				probe, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if _, err := pool.Exec(probe, "SELECT 1"); err != nil {
					t.Fatalf("acquire after panic: %v", err)
				}
			}()
			op.run()
		})
	}
}

type panicScanner struct{}

func (panicScanner) ScanRow(pgx.Rows) error { panic("application scan panic") }

func TestPoolLeaseEarlyCloseAndFailedCommit(t *testing.T) {
	pool := integrationPool(t, 1)
	ctx := t.Context()
	status := func(want int32) {
		t.Helper()
		if got := pool.Stats().AcquiredConns; got != want {
			t.Fatalf("held = %d, want %d", got, want)
		}
	}
	rows, err := pool.Query(ctx, "SELECT $1::integer", 23)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var id int
	if !rows.Next() || rows.Scan(&id) != nil || id != 23 {
		t.Fatalf("id = %d, rows error = %v", id, rows.Err())
	}
	status(1)
	rows.Close()
	status(0)

	row := pool.QueryRow(ctx, "SELECT $1::integer", 1)
	if err := row.Scan(new(time.Time)); err == nil {
		t.Fatal("expected destination error")
	}
	status(0)
	err = postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT 1/0")
		if err == nil {
			t.Fatal("division succeeded")
		}
		return nil
	})
	if !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("commit aborted: %v", err)
	}
	status(0)
}

func TestPoolLeaseValuesFailure(t *testing.T) {
	pool, err := postgres.Connect(t.Context(), postgres.Config{
		ResolveDSN: postgres.ResolveNativeDSN, DSN: integrationDatabase.DSN(),
		StartupPolicy: postgres.StartupPing, MaxConns: 1,
		SessionInit: func(_ context.Context, conn *pgx.Conn) error {
			conn.TypeMap().RegisterType(&pgtype.Type{Name: "int4", OID: pgtype.Int4OID, Codec: rejectValueCodec{}})
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closePool(t, pool)
	rows, err := pool.Query(t.Context(), "SELECT 12::integer")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("missing row: %v", rows.Err())
	}
	if _, err := rows.Values(); !errors.Is(err, errRejectValue) || !errors.Is(rows.Err(), errRejectValue) {
		t.Fatalf("value decoding = %v, terminal error = %v", err, rows.Err())
	}
	if pool.Stats().AcquiredConns != 0 {
		t.Fatal("failed decode held the connection")
	}
}

var errRejectValue = errors.New("test value rejected")

type rejectValueCodec struct{ pgtype.Int4Codec }

func (rejectValueCodec) DecodeValue(*pgtype.Map, uint32, int16, []byte) (any, error) {
	return nil, errRejectValue
}

type panicAfterCommand struct {
	command         string
	once            sync.Once
	rollbackStarted chan struct{}
	releaseRollback chan struct{}
}

func (tr *panicAfterCommand) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if query.SQL == "rollback" && tr.rollbackStarted != nil {
		close(tr.rollbackStarted)
		<-tr.releaseRollback
	}

	return ctx
}

func (tr *panicAfterCommand) TraceQueryEnd(_ context.Context, _ *pgx.Conn, result pgx.TraceQueryEndData) {
	if result.CommandTag.String() == tr.command && result.Err == nil {
		tr.once.Do(func() { panic("terminal tracer panic") })
	}
}

func terminalPanicPool(t *testing.T, trace *panicAfterCommand) *postgres.Pool {
	t.Helper()
	pool, err := postgres.Connect(t.Context(), postgres.Config{
		ResolveDSN: postgres.ResolveNativeDSN, DSN: integrationDatabase.DSN(),
		StartupPolicy: postgres.StartupPing, MaxConns: 1, AcquireTimeout: 100 * time.Millisecond,
		Configure: func(_ context.Context, config *postgres.PoolConfig) error {
			config.ConnConfig.Tracer = trace
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePool(t, pool) })

	return pool
}

func TestPoolLeaseAfterCommitTracerPanic(t *testing.T) {
	trace := &panicAfterCommand{command: "COMMIT", rollbackStarted: make(chan struct{}), releaseRollback: make(chan struct{})}
	pool := terminalPanicPool(t, trace)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	finished := make(chan any, 1)
	go func() {
		defer func() { finished <- recover() }()
		_ = postgres.RunTransaction(ctx, pool, postgres.TransactionOptions{}, func(context.Context, pgx.Tx) error { return nil })
	}()
	select {
	case <-trace.rollbackStarted:
	case value := <-finished:
		t.Fatalf("commit panic skipped rollback: %v", value)
	case <-ctx.Done():
		t.Fatal("commit did not reach rollback")
	}
	// The driver is idle after a successful COMMIT. Lending the session here
	// would let the pending ROLLBACK abort the next borrower's transaction.
	successor, acquireErr := pool.Acquire(ctx)
	close(trace.releaseRollback)
	if successor != nil {
		successor.Release()
	}
	select {
	case value := <-finished:
		if value != "terminal tracer panic" {
			t.Fatalf("recovered = %v", value)
		}
	case <-ctx.Done():
		t.Fatal("rollback did not return after release")
	}
	if !errors.Is(acquireErr, postgres.ErrAcquireTimeout) {
		t.Fatalf("successor admission during rollback = %v", acquireErr)
	}
	if _, err := pool.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("admission after rollback: %v", err)
	}
}

func TestPoolLeaseRetiresPanickingSession(t *testing.T) {
	for _, command := range []string{"COMMIT", "ROLLBACK"} {
		t.Run(command, func(t *testing.T) {
			pool := terminalPanicPool(t, &panicAfterCommand{command: command})
			ctx := t.Context()
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			original := tx.Conn()
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				if command == "COMMIT" {
					_ = tx.Commit(ctx)
				} else {
					_ = tx.Rollback(ctx)
				}
			}()
			if recovered != "terminal tracer panic" {
				t.Fatalf("recovered = %v", recovered)
			}

			successor, err := pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("slot was not returned after panic: %v", err)
			}
			defer func() { _ = successor.Rollback(ctx) }()
			if !original.IsClosed() || original == successor.Conn() {
				t.Fatal("pool lent the interrupted driver's session again")
			}
			if err := tx.Rollback(ctx); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("stale rollback = %v", err)
			}
			if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("stale commit = %v", err)
			}
			if _, err := tx.Exec(ctx, "SELECT 1/0"); err == nil {
				t.Fatal("stale transaction executed")
			}
			if _, err := savepoint.Exec(ctx, "SELECT 1/0"); err == nil {
				t.Fatal("stale savepoint executed")
			}
			if state := successor.Conn().PgConn().TxStatus(); state != 'T' {
				t.Fatalf("successor state = %c", state)
			}
			if _, err := successor.Exec(ctx, "SELECT 1"); err != nil {
				t.Fatalf("successor failed after attempted stale calls: %v", err)
			}
		})
	}
}
