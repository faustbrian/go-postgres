package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/faustbrian/go-postgres/v3/internal/txscope"
	"github.com/jackc/pgx/v5"
)

const (
	// DefaultTransactionCleanupTimeout bounds rollback after cancellation.
	DefaultTransactionCleanupTimeout = 5 * time.Second
)

var (
	// ErrNilBegin reports a missing transaction opener.
	ErrNilBegin = errors.New("postgres: begin function is nil")

	// ErrNilTransactionCallback reports a missing transaction body.
	ErrNilTransactionCallback = errors.New("postgres: transaction callback is nil")
)

// RollbackError identifies a rollback failure, alone for a successful
// RunRollbackOnly callback or joined to the original callback failure.
// It does not describe a commit failure.
type RollbackError struct {
	// Cause is the error returned by Rollback. It may contain sensitive data.
	Cause error
}

// Error includes the native diagnostic. Do not log it without redaction.
func (e *RollbackError) Error() string {
	return fmt.Sprintf("postgres: rollback transaction: %v", e.Cause)
}

// Unwrap exposes the original rollback failure for errors.Is and errors.As.
func (e *RollbackError) Unwrap() error { return e.Cause }

// Beginner is implemented by pgx.Conn, pgxpool.Pool, pgxpool.Conn, and other
// native pgx values that can begin a transaction with explicit options.
type Beginner interface {
	// BeginTx returns a transaction whose finalization is delegated to the runner.
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// TransactionOptions controls native pgx modes, rollback and observation for
// RunTransaction and RunRollbackOnly.
type TransactionOptions struct {
	// TxOptions passes native transaction modes through without validation.
	pgx.TxOptions
	// CleanupTimeout bounds cooperative rollback; zero selects 5s, negative
	// expires immediately.
	CleanupTimeout time.Duration
	// Observer receives the final synchronous transaction observation; nil disables it.
	Observer Observer
}

// SavepointOptions controls cleanup and observation for a nested transaction.
type SavepointOptions struct {
	// CleanupTimeout bounds cooperative rollback; zero selects 5s, negative
	// expires immediately.
	CleanupTimeout time.Duration
	// Observer receives the final synchronous savepoint observation; nil disables it.
	Observer Observer
}

// RunTransaction begins a transaction and invokes fn once after a successful
// begin. A nil callback is refused before begin. A non-nil ctx and usable
// beginner are required. The callback borrows tx for this invocation: do not
// retain it or finalize it yourself. A nil callback result requests commit; an
// error requests rollback. A returned commit error is preserved without another
// rollback attempt or a durability guarantee. It never retries fn.
//
// A rollback failure is joined to the callback error as a *RollbackError.
// An already closed transaction (pgx.ErrTxClosed) adds no cleanup failure.
// This does not prove that the work was rolled back. A cleanup panic cannot replace
// a returned callback error, callback panic, or goroutine termination. A panic
// during commit triggers bounded rollback before the original value propagates.
//
// Rollback uses context.WithoutCancel(ctx) plus CleanupTimeout, preserving values
// but not caller cancellation/deadlines. Begin, body and commit retain the caller
// context and native semantics; deadlines cannot preempt uncooperative code.
// External callback effects are not undone by rollback.
func RunTransaction(
	ctx context.Context,
	beginner Beginner,
	options TransactionOptions,
	fn func(context.Context, pgx.Tx) error,
) error {
	return runConfiguredTransaction(ctx, beginner, options, false, fn)
}

// RunRollbackOnly begins a transaction, calls fn once and rolls back even on
// success. It never requests a commit. A nil fn is rejected before begin.
// The callback must not retain or finalize tx. Use pgx.ReadOnly in options to
// restrict writes; rollback cannot undo external effects or sequence advances.
//
// A cleanup failure after successful work returns a *RollbackError. Discard
// tentative results on error. As in RunTransaction, an isolated pgx.ErrTxClosed
// adds no error but does not prove rollback. A rollback panic after successful
// work propagates. Context, cleanup bounds, callback failures, panic and Goexit
// follow RunTransaction. The observer sees one transaction outcome after cleanup.
func RunRollbackOnly(
	ctx context.Context,
	beginner Beginner,
	options TransactionOptions,
	fn func(context.Context, pgx.Tx) error,
) error {
	return runConfiguredTransaction(ctx, beginner, options, true, fn)
}

func runConfiguredTransaction(
	ctx context.Context,
	beginner Beginner,
	options TransactionOptions,
	rollbackOnly bool,
	fn func(context.Context, pgx.Tx) error,
) error {
	return RunWithBegin(ctx, func(ctx context.Context) (pgx.Tx, error) {
		return beginner.BeginTx(ctx, options.TxOptions)
	}, BeginOptions{
		RollbackOnly:   rollbackOnly,
		CleanupTimeout: options.CleanupTimeout,
		Observer:       options.Observer,
	}, fn)
}

// BeginOptions controls finalization for RunWithBegin. It does not configure
// the transaction itself. The supplied begin function owns the start mode.
type BeginOptions struct {
	// RollbackOnly discards successful work instead of committing it.
	RollbackOnly bool
	// CleanupTimeout limits rollback from the moment cleanup starts.
	// Zero selects five seconds; a negative duration expires immediately.
	CleanupTimeout time.Duration
	// CleanupDeadline also limits rollback to this absolute time. A zero
	// time imposes no extra limit. An elapsed deadline stays expired.
	CleanupDeadline time.Time
	// Observer receives one transaction observation after finalization.
	Observer Observer
}

// RunWithBegin calls begin(ctx) once and owns the returned pgx transaction.
// Pass a pool's Begin for default modes or a transaction's Begin for a
// nested scope. In the latter case a successful commit releases only the
// child savepoint. The caller still owns the parent transaction.
//
// Begin, fn and commit use the work context. Only rollback detaches from
// cancellation. Its deadline is the earlier of the explicit cleanup deadline
// and the timeout measured from rollback. A work deadline is not a cleanup
// deadline unless the caller also sets CleanupDeadline.
//
// Ownership, callback errors, panic and commit outcomes follow RunTransaction.
// With RollbackOnly set, successful work follows RunRollbackOnly instead.
// Nil functions are rejected before acquisition. The runner never retries.
func RunWithBegin(
	ctx context.Context,
	begin func(context.Context) (pgx.Tx, error),
	options BeginOptions,
	fn func(context.Context, pgx.Tx) error,
) error {
	if fn == nil {
		return ErrNilTransactionCallback
	}

	if begin == nil {
		return ErrNilBegin
	}

	return runTransaction(ctx, begin, options, OperationTransaction, fn)
}

// RunSavepoint executes fn in an observed pgx pseudo-nested transaction with
// bounded rollback cleanup. pgx implements this with SAVEPOINT, RELEASE
// SAVEPOINT, and ROLLBACK TO SAVEPOINT. The callback borrows the child
// transaction; it must not finalize or retain it. The parent stays caller-owned
// and must still be finalized independently. Context, retry and failure-window
// rules are the same as RunTransaction; releasing a savepoint is not a durable
// commit of its parent. A failed release or rollback can close the child
// while leaving its parent in a failed state. A subsequent pgx.ErrTxClosed
// from cleanup does not establish that the parent is usable.
func RunSavepoint(
	ctx context.Context,
	parent pgx.Tx,
	options SavepointOptions,
	fn func(context.Context, pgx.Tx) error,
) error {
	if fn == nil {
		return ErrNilTransactionCallback
	}
	return runTransaction(ctx, parent.Begin, BeginOptions{CleanupTimeout: options.CleanupTimeout, Observer: options.Observer}, OperationSavepoint, fn)
}

func runTransaction(
	ctx context.Context,
	begin func(context.Context) (pgx.Tx, error),
	options BeginOptions,
	operation Operation,
	fn func(context.Context, pgx.Tx) error,
) (err error) {
	started := time.Now()
	completed := false
	defer func() {
		panicValue := recover()
		switch {
		case panicValue != nil:
			observation := observationFor(operation, started, nil)
			observation.Outcome = OutcomePanic
			safeObserve(ctx, options.Observer, observation)
			panic(panicValue)
		case !completed:
			observation := observationFor(operation, started, nil)
			observation.Outcome = OutcomeAborted
			safeObserve(ctx, options.Observer, observation)
		default:
			safeObserve(ctx, options.Observer, observationFor(operation, started, err))
		}
	}()

	err = runInTransaction(ctx, begin, options, operation, fn)
	completed = true
	return err
}

func runInTransaction(
	ctx context.Context,
	begin func(context.Context) (pgx.Tx, error),
	options BeginOptions,
	operation Operation,
	fn func(context.Context, pgx.Tx) error,
) error {
	tx, err := begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin %s: %w", operation, err)
	}

	// The runner owns rollback if a tracer panics after PostgreSQL commits.
	// Keep the lease until that cleanup finishes, even if the session already
	// appears idle. Otherwise ROLLBACK can hit a new borrower's transaction.
	if lease, ok := tx.(*leasedTx); ok && lease.conn != nil {
		lease.managed = true
		defer lease.release(ctx)
	}

	policy := txscope.Policy{
		CleanupTimeout:  valueOrDefault(options.CleanupTimeout, DefaultTransactionCleanupTimeout),
		CleanupDeadline: options.CleanupDeadline,
		RollbackError:   ClassifyRollbackError,
	}
	if !options.RollbackOnly {
		policy.Commit = func(ctx context.Context) error {
			if err := tx.Commit(ctx); err != nil {
				return fmt.Errorf("postgres: commit %s: %w", operation, err)
			}
			return nil
		}
	}
	return txscope.Run(ctx, tx, policy, fn)
}

// ClassifyRollbackError applies the transaction runner's policy to the
// result of a caller-owned pgx rollback. It returns nil for success or an
// isolated pgx.ErrTxClosed, including a single-cause wrapper. A joined
// failure remains a *RollbackError with the original error as its cause.
//
// Pass only the direct rollback result, not a joined operation and cleanup
// error. The caller still owns the cleanup context and the connection.
func ClassifyRollbackError(err error) error {
	if err == nil {
		return nil
	}

	// Match a wrapped closed transaction, but keep a compound failure
	// intact: ErrTxClosed in one branch says nothing about its siblings.
	var multiple interface{ Unwrap() []error }
	if errors.Is(err, pgx.ErrTxClosed) && !errors.As(err, &multiple) {
		return nil
	}

	return &RollbackError{Cause: err}
}
