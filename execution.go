package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exec borrows a connection through [Pool.Acquire] for one command. Only the
// wait for the connection uses AcquireTimeout; execution uses the caller's ctx.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer conn.Release()

	return conn.Exec(ctx, sql, args...)
}

// Query acquires like [Pool.Exec]. Close the returned rows or iterate to
// completion and check Err. A scan or decoding error also releases the lease.
// As with pgxpool, a failed call returns rows carrying the same error.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return failedRows{err}, err
	}
	transferred := false
	defer releaseUnlessTransferred(conn, &transferred)

	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return failedRows{err}, err
	}
	transferred = true

	return &leasedRows{Rows: rows, conn: conn}, nil
}

// QueryRow acquires like [Pool.Exec] and defers all errors to Scan. Call Scan
// exactly once, even if the caller has canceled, to return the connection.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return failedRows{err}
	}
	transferred := false
	defer releaseUnlessTransferred(conn, &transferred)

	row := conn.QueryRow(ctx, sql, args...)
	transferred = true

	return &leasedRow{Row: row, conn: conn}
}

// BeginTx acquires like [Pool.Exec] and uses ctx for BEGIN only. Cancellation
// does not roll back an open transaction. Commit or roll back the returned
// transaction to return its connection, or pass the pool to [RunTransaction].
func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	transferred := false
	defer releaseUnlessTransferred(conn, &transferred)

	tx, err := conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	transferred = true

	return &leasedTx{Tx: tx, conn: conn}, nil
}

// Native hooks and query rewriters can panic before a result takes ownership.
func releaseUnlessTransferred(conn *pgxpool.Conn, transferred *bool) {
	if !*transferred {
		conn.Release()
	}
}

type leasedRows struct {
	pgx.Rows
	conn *pgxpool.Conn
}

func (rows *leasedRows) Close() {
	defer rows.conn.Release()
	rows.Rows.Close()
}

func (rows *leasedRows) Next() bool {
	if rows.Rows.Next() {
		return true
	}
	rows.Close()

	return false
}

func (rows *leasedRows) Scan(dest ...any) error {
	if err := rows.Rows.Scan(dest...); err != nil {
		rows.Close()
		return err
	}

	return nil
}

func (rows *leasedRows) Values() ([]any, error) {
	values, err := rows.Rows.Values()
	if err != nil {
		rows.Close()
	}

	return values, err
}

type leasedRow struct {
	pgx.Row
	conn *pgxpool.Conn
}

func (row *leasedRow) Scan(dest ...any) error {
	defer row.conn.Release()

	return row.Row.Scan(dest...)
}

// Savepoints borrow the outer lease. The transaction runner retains the
// connection for its cleanup; standalone finalizers return it themselves.
type leasedTx struct {
	pgx.Tx
	conn    *pgxpool.Conn
	managed bool
	discard bool
}

func (tx *leasedTx) Commit(ctx context.Context) error {
	return tx.finish(ctx, tx.Tx.Commit)
}

func (tx *leasedTx) Rollback(ctx context.Context) error {
	return tx.finish(ctx, tx.Tx.Rollback)
}

func (tx *leasedTx) finish(ctx context.Context, end func(context.Context) error) error {
	if tx.conn == nil {
		return pgx.ErrTxClosed
	}
	completed := false
	defer func() {
		if !completed {
			tx.discard = true
		}
		if !tx.managed {
			tx.release(ctx)
		}
	}()

	err := end(ctx)
	completed = true

	return err
}

func (tx *leasedTx) release(ctx context.Context) {
	conn := tx.conn
	tx.conn = nil
	if !tx.discard {
		conn.Release()
		return
	}

	// A tracer may panic after the server finalized the transaction but
	// before pgx marked it closed. Retire the session so an escaped native
	// savepoint cannot run SQL on a successor's connection.
	native := conn.Hijack()
	cleanup, cancel := context.WithTimeout(ctx, DefaultTransactionCleanupTimeout)
	defer cancel()
	_ = native.Close(cleanup)
}

// pgxpool callers may inspect Rows.Err even when Query itself fails.
type failedRows struct{ err error }

func (failedRows) Close()                                       {}
func (r failedRows) Err() error                                 { return r.err }
func (failedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (failedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (failedRows) Next() bool                                   { return false }
func (r failedRows) Scan(...any) error                          { return r.err }
func (r failedRows) Values() ([]any, error)                     { return nil, r.err }
func (failedRows) RawValues() [][]byte                          { return nil }
func (failedRows) Conn() *pgx.Conn                              { return nil }
func (failedRows) TypeMap() *pgtype.Map                         { return nil }
