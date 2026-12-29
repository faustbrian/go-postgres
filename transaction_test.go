package postgres

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestRunTransactionCommitsSuccessWithNativeOptions(t *testing.T) {
	t.Parallel()

	tx := &stubTx{}
	beginner := &stubBeginner{tx: tx}
	options := TransactionOptions{
		TxOptions: pgx.TxOptions{
			IsoLevel:       pgx.Serializable,
			AccessMode:     pgx.ReadOnly,
			DeferrableMode: pgx.Deferrable,
		},
	}

	err := RunTransaction(context.Background(), beginner, options, func(context.Context, pgx.Tx) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RunTransaction() error = %v", err)
	}
	if beginner.options != options.TxOptions {
		t.Fatalf("BeginTx() options = %#v, want %#v", beginner.options, options.TxOptions)
	}
	if tx.commits != 1 || tx.rollbacks != 0 {
		t.Fatalf("finalization calls = commit %d rollback %d, want 1 and 0", tx.commits, tx.rollbacks)
	}
}

func TestRunRollbackOnlyReportsFailedCleanupAfterSuccess(t *testing.T) {
	t.Parallel()
	cleanup := errors.New("snapshot cleanup failed")
	tx := &stubTx{rollbackErr: cleanup}
	db := &stubBeginner{tx: tx}
	var got Observation
	calls := 0
	options := TransactionOptions{
		TxOptions: pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		Observer:  ObserverFunc(func(_ context.Context, obs Observation) { got = obs }),
	}
	err := RunRollbackOnly(t.Context(), db, options, func(_ context.Context, borrowed pgx.Tx) error {
		calls++
		if borrowed != tx {
			t.Fatal("callback received another transaction")
		}
		return nil
	})
	if db.options != options.TxOptions || calls != 1 || tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("calls = %d, commits = %d, rollbacks = %d", calls, tx.commits, tx.rollbacks)
	}
	failure, ok := errors.AsType[*RollbackError](err)
	if !ok || failure.Cause != cleanup || !errors.Is(err, cleanup) || got.Operation != OperationTransaction || got.Outcome != OutcomeError {
		t.Fatalf("cleanup: %v, observation: %+v", err, got)
	}
}

func TestRunRollbackOnlyDetachesCleanupAfterSuccessfulCallback(t *testing.T) {
	t.Parallel()
	type requestID struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), requestID{}, "original"))
	defer cancel()
	var observation Observation
	phase := "body"
	tx := &stubTx{rollback: func(cleanup context.Context) error {
		deadline, bounded := cleanup.Deadline()
		if !bounded || cleanup.Err() != nil || cleanup.Value(requestID{}) != "original" ||
			time.Until(deadline) <= 0 || time.Until(deadline) > time.Second {
			t.Error("rollback did not retain values with a fresh cleanup budget")
		}
		phase = "rolled back"
		return nil
	}}
	err := RunRollbackOnly(ctx, &stubBeginner{tx: tx}, TransactionOptions{
		CleanupTimeout: time.Second,
		Observer: ObserverFunc(func(_ context.Context, result Observation) {
			if phase != "rolled back" {
				t.Error("wrong observation order")
			}
			observation = result
			phase = "observed"
		}),
	}, func(work context.Context, _ pgx.Tx) error {
		if work != ctx {
			t.Error("callback context changed")
		}
		cancel()
		return nil
	})
	if err != nil || phase != "observed" || observation.Outcome != OutcomeSuccess || tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("cleanup: %v, phase %s, observation %+v", err, phase, observation)
	}
}

func TestClassifyRollbackErrorForOwnedTransactions(t *testing.T) {
	t.Parallel()

	for _, closed := range []error{nil, pgx.ErrTxClosed, fmt.Errorf("rollback: %w", pgx.ErrTxClosed)} {
		if err := ClassifyRollbackError(closed); err != nil {
			t.Fatalf("benign rollback: %v", err)
		}
	}

	other := errors.New("connection failed")
	both := errors.Join(pgx.ErrTxClosed, other)
	for _, cause := range []error{other, both, fmt.Errorf("rollback: %w", both)} {
		err := ClassifyRollbackError(cause)
		failure, ok := errors.AsType[*RollbackError](err)
		if !ok || failure.Cause != cause || !errors.Is(err, other) {
			t.Fatalf("lost rollback failure: %v", err)
		}
	}
}

func TestRunRollbackOnlyRetainsIndependentCleanupFailure(t *testing.T) {
	t.Parallel()
	independent := errors.New("cleanup failed")
	compound := errors.Join(pgx.ErrTxClosed, independent)
	for name, rollback := range map[string]error{
		"closed":         pgx.ErrTxClosed,
		"wrapped closed": fmt.Errorf("already done: %w", pgx.ErrTxClosed),
		"compound":       compound,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tx := &stubTx{rollbackErr: rollback}
			err := RunRollbackOnly(t.Context(), &stubBeginner{tx: tx}, TransactionOptions{}, func(context.Context, pgx.Tx) error { return nil })
			if tx.commits != 0 || tx.rollbacks != 1 {
				t.Fatalf("commit %d rollback %d", tx.commits, tx.rollbacks)
			}
			if !errors.Is(rollback, independent) {
				if err != nil {
					t.Fatalf("closed transaction: %v", err)
				}
				return
			}
			failure, ok := errors.AsType[*RollbackError](err)
			if !ok || failure.Cause != compound || !errors.Is(err, independent) {
				t.Fatalf("cleanup failure = %v", err)
			}
		})
	}
}

func TestRunRollbackOnlyRejectsNilAndContainsFailedBegin(t *testing.T) {
	t.Parallel()
	failure := errors.New("begin failed")
	db := &stubBeginner{beginErr: failure}
	if err := RunRollbackOnly(t.Context(), db, TransactionOptions{}, nil); !errors.Is(err, ErrNilTransactionCallback) {
		t.Fatalf("nil callback: %v", err)
	}
	err := RunRollbackOnly(t.Context(), db, TransactionOptions{}, func(context.Context, pgx.Tx) error {
		t.Fatal("callback ran after failed begin")
		return nil
	})
	if !errors.Is(err, failure) {
		t.Fatalf("begin: %v", err)
	}
}

func TestRunRollbackOnlySeparatesBodyAndCleanup(t *testing.T) {
	t.Parallel()
	work := errors.New("reconciliation failed")
	cleanup := errors.New("rollback failed")
	tx := &stubTx{rollbackErr: cleanup}
	err := RunRollbackOnly(t.Context(), &stubBeginner{tx: tx}, TransactionOptions{}, func(context.Context, pgx.Tx) error { return work })
	failure, ok := errors.AsType[*RollbackError](err)
	if !ok || failure.Cause != cleanup || !errors.Is(err, work) || tx.rollbacks != 1 || tx.commits != 0 {
		t.Fatalf("cleanup: %v, commits %d rollbacks %d", err, tx.commits, tx.rollbacks)
	}
}

func TestRunRollbackOnlyDoesNotReplaceCallbackPanic(t *testing.T) {
	t.Parallel()
	tx := &stubTx{rollback: func(context.Context) error { panic("cleanup") }}
	defer func() {
		if recover() != "body" || tx.rollbacks != 1 || tx.commits != 0 {
			t.Errorf("original panic or rollback lost: %+v", tx)
		}
	}()
	_ = RunRollbackOnly(t.Context(), &stubBeginner{tx: tx}, TransactionOptions{}, func(context.Context, pgx.Tx) error { panic("body") })
}

func TestRunRollbackOnlyReportsCleanupPanicOnce(t *testing.T) {
	t.Parallel()
	tx := &stubTx{rollback: func(context.Context) error { panic("cleanup") }}
	var observed Outcome
	defer func() {
		if recover() != "cleanup" || observed != OutcomePanic || tx.commits != 0 || tx.rollbacks != 1 {
			t.Errorf("cleanup panic: observation %q, commits %d rollbacks %d", observed, tx.commits, tx.rollbacks)
		}
	}()
	_ = RunRollbackOnly(t.Context(), &stubBeginner{tx: tx}, TransactionOptions{
		Observer: ObserverFunc(func(_ context.Context, v Observation) { observed = v.Outcome }),
	}, func(context.Context, pgx.Tx) error { return nil })
}

func TestRunTransactionPreservesCallbackAndRollbackErrors(t *testing.T) {
	t.Parallel()

	callbackErr := errors.New("callback failed")
	rollbackErr := errors.New("rollback failed")
	tx := &stubTx{rollbackErr: rollbackErr}

	err := RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { return callbackErr },
	)
	if !errors.Is(err, callbackErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("RunTransaction() error = %v, want callback and rollback errors", err)
	}
	if err.Error() != "callback failed\npostgres: rollback transaction: rollback failed" {
		t.Fatalf("changed callback and cleanup diagnostics: %v", err)
	}
	if tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("finalization calls = commit %d rollback %d, want 0 and 1", tx.commits, tx.rollbacks)
	}
}

func TestAlreadyClosedRollbackDoesNotAddACleanupFailure(t *testing.T) {
	t.Parallel()

	body := errors.New("operation failed")
	tx := &stubTx{rollbackErr: pgx.ErrTxClosed}
	err := RunTransaction(context.Background(), &stubBeginner{tx: tx}, TransactionOptions{},
		func(context.Context, pgx.Tx) error { return body })
	if !errors.Is(err, body) || errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("transaction error = %v, want only the callback failure", err)
	}
	if _, ok := errors.AsType[*RollbackError](err); ok {
		t.Errorf("closed transaction incorrectly marked as a rollback failure: %v", err)
	}

	child := &stubTx{rollbackErr: fmt.Errorf("child: %w", pgx.ErrTxClosed)}
	err = RunSavepoint(context.Background(), &stubTx{beginTx: child}, SavepointOptions{},
		func(context.Context, pgx.Tx) error { return body })
	if !errors.Is(err, body) || errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("savepoint error = %v, want only the callback failure", err)
	}
	if _, ok := errors.AsType[*RollbackError](err); ok {
		t.Errorf("closed savepoint incorrectly marked as a rollback failure: %v", err)
	}
	if tx.rollbacks != 1 || child.rollbacks != 1 || tx.commits != 0 || child.commits != 0 {
		t.Fatal("closed rollback should finalize each callback failure only once")
	}
}

func TestRollbackFailureIdentifiesOnlyTheCleanupCause(t *testing.T) {
	t.Parallel()

	body := fmt.Errorf("callback: %w", pgx.ErrTxClosed)
	failure := errors.New("cleanup failed")
	joined := errors.Join(pgx.ErrTxClosed, failure)
	tx := &stubTx{rollbackErr: joined}
	err := RunTransaction(context.Background(), &stubBeginner{tx: tx}, TransactionOptions{},
		func(context.Context, pgx.Tx) error { return body })
	if !errors.Is(err, body) || !errors.Is(err, failure) {
		t.Fatalf("transaction lost a cause: %v", err)
	}
	cleanup, ok := errors.AsType[*RollbackError](err)
	if !ok || errors.Unwrap(cleanup) != joined || errors.Is(cleanup, body) {
		t.Fatalf("transaction cleanup did not isolate the rollback cause: %v", err)
	}

	child := &stubTx{rollbackErr: context.DeadlineExceeded}
	err = RunSavepoint(context.Background(), &stubTx{beginTx: child}, SavepointOptions{},
		func(context.Context, pgx.Tx) error { return body })
	if !errors.Is(err, body) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("savepoint lost a cause: %v", err)
	}
	cleanup, ok = errors.AsType[*RollbackError](err)
	if !ok || !errors.Is(cleanup, context.DeadlineExceeded) || errors.Is(cleanup, body) {
		t.Fatalf("savepoint cleanup did not isolate the rollback cause: %v", err)
	}
}

func TestRunTransactionRollsBackWithUncanceledContextAfterCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	callbackErr := errors.New("work failed")
	rollbackSawCanceledContext := false
	tx := &stubTx{
		rollback: func(ctx context.Context) error {
			rollbackSawCanceledContext = ctx.Err() != nil

			return nil
		},
	}

	err := RunTransaction(ctx, &stubBeginner{tx: tx}, TransactionOptions{}, func(context.Context, pgx.Tx) error {
		cancel()

		return callbackErr
	})
	if !errors.Is(err, callbackErr) {
		t.Fatalf("RunTransaction() error = %v, want callback error", err)
	}
	if rollbackSawCanceledContext {
		t.Fatal("rollback received canceled context")
	}
}

func TestRunTransactionRollsBackAndRepanics(t *testing.T) {
	t.Parallel()

	tx := &stubTx{}
	const panicValue = "boom"

	defer func() {
		if recovered := recover(); recovered != panicValue {
			t.Fatalf("recovered panic = %v, want %q", recovered, panicValue)
		}
		if tx.commits != 0 || tx.rollbacks != 1 {
			t.Fatalf("finalization calls = commit %d rollback %d, want 0 and 1", tx.commits, tx.rollbacks)
		}
	}()

	_ = RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { panic(panicValue) },
	)
}

func TestRunTransactionPreservesCallbackPanicWhenRollbackPanics(t *testing.T) {
	t.Parallel()

	tx := &stubTx{rollback: func(context.Context) error { panic("rollback panic") }}
	const panicValue = "callback panic"
	defer func() {
		if recovered := recover(); recovered != panicValue {
			t.Fatalf("recovered panic = %v, want %q", recovered, panicValue)
		}
		if tx.rollbacks != 1 {
			t.Fatalf("rollback calls = %d, want 1", tx.rollbacks)
		}
	}()

	_ = RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { panic(panicValue) },
	)
}

func TestRunTransactionPreservesCallbackErrorWhenRollbackPanics(t *testing.T) {
	t.Parallel()

	callbackErr := errors.New("callback failed")
	tx := &stubTx{rollback: func(context.Context) error { panic("rollback panic") }}
	err := RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { return callbackErr },
	)
	if !errors.Is(err, callbackErr) {
		t.Fatalf("RunTransaction() error = %v, want callback error", err)
	}
	if tx.rollbacks != 1 {
		t.Fatalf("rollback calls = %d, want 1", tx.rollbacks)
	}
}

func TestRunTransactionRollsBackAndPreservesCommitPanic(t *testing.T) {
	t.Parallel()

	tx := &stubTx{
		commit: func(context.Context) error { panic("commit panic") },
	}
	defer func() {
		if recovered := recover(); recovered != "commit panic" {
			t.Fatalf("recovered panic = %v, want commit panic", recovered)
		}
		if tx.commits != 1 || tx.rollbacks != 1 {
			t.Fatalf("finalization calls = commit %d rollback %d, want 1 and 1", tx.commits, tx.rollbacks)
		}
	}()

	_ = RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { return nil },
	)
}

func TestRunSavepointRollsBackAndPreservesCommitPanic(t *testing.T) {
	t.Parallel()

	child := &stubTx{
		commit: func(context.Context) error { panic("savepoint commit panic") },
	}
	parent := &stubTx{beginTx: child}
	defer func() {
		if recovered := recover(); recovered != "savepoint commit panic" {
			t.Fatalf("recovered panic = %v, want savepoint commit panic", recovered)
		}
		if child.commits != 1 || child.rollbacks != 1 {
			t.Fatalf("finalization calls = commit %d rollback %d, want 1 and 1", child.commits, child.rollbacks)
		}
	}()

	_ = RunSavepoint(
		context.Background(),
		parent,
		SavepointOptions{},
		func(context.Context, pgx.Tx) error { return nil },
	)
}

func TestRunTransactionPreservesGoexitWhenRollbackPanics(t *testing.T) {
	t.Parallel()

	tx := &stubTx{rollback: func(context.Context) error { panic("rollback panic") }}
	var observation Observation
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_ = RunTransaction(
			context.Background(),
			&stubBeginner{tx: tx},
			TransactionOptions{Observer: ObserverFunc(func(_ context.Context, value Observation) {
				observation = value
			})},
			func(context.Context, pgx.Tx) error {
				runtime.Goexit()

				return nil
			},
		)
	}()
	if panicValue := <-recovered; panicValue != nil {
		t.Fatalf("cleanup replaced Goexit with panic %v", panicValue)
	}
	if tx.rollbacks != 1 || observation.Outcome != OutcomeAborted {
		t.Fatalf("rollback calls and observation = (%d, %#v)", tx.rollbacks, observation)
	}
}

func TestRunTransactionPreservesBeginAndCommitErrors(t *testing.T) {
	t.Parallel()

	beginErr := errors.New("begin failed")
	err := RunTransaction(
		context.Background(),
		&stubBeginner{beginErr: beginErr},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { t.Fatal("callback called"); return nil },
	)
	if !errors.Is(err, beginErr) {
		t.Fatalf("RunTransaction() begin error = %v, want sentinel", err)
	}

	commitErr := errors.New("commit failed")
	tx := &stubTx{commitErr: commitErr}
	err = RunTransaction(
		context.Background(),
		&stubBeginner{tx: tx},
		TransactionOptions{},
		func(context.Context, pgx.Tx) error { return nil },
	)
	if !errors.Is(err, commitErr) {
		t.Fatalf("RunTransaction() commit error = %v, want sentinel", err)
	}
	if tx.commits != 1 || tx.rollbacks != 0 {
		t.Fatalf("finalization calls = commit %d rollback %d, want 1 and 0", tx.commits, tx.rollbacks)
	}
}

func TestRunSavepointUsesNativeNestedTransaction(t *testing.T) {
	t.Parallel()

	child := &stubTx{}
	parent := &stubTx{beginTx: child}

	err := RunSavepoint(context.Background(), parent, SavepointOptions{}, func(context.Context, pgx.Tx) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RunSavepoint() error = %v", err)
	}
	if parent.begins != 1 {
		t.Fatalf("parent Begin() calls = %d, want 1", parent.begins)
	}
	if child.commits != 1 || child.rollbacks != 0 {
		t.Fatalf("child finalization = commit %d rollback %d, want 1 and 0", child.commits, child.rollbacks)
	}
}

func TestRunSavepointRollsBackCallbackFailure(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("nested work failed")
	child := &stubTx{}
	parent := &stubTx{beginTx: child}

	err := RunSavepoint(context.Background(), parent, SavepointOptions{}, func(context.Context, pgx.Tx) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("RunSavepoint() error = %v, want sentinel", err)
	}
	if child.commits != 0 || child.rollbacks != 1 {
		t.Fatalf("child finalization = commit %d rollback %d, want 0 and 1", child.commits, child.rollbacks)
	}
}

func TestRunSavepointReportsObservation(t *testing.T) {
	t.Parallel()

	child := &stubTx{}
	parent := &stubTx{beginTx: child}
	var observation Observation
	err := RunSavepoint(
		context.Background(),
		parent,
		SavepointOptions{Observer: ObserverFunc(func(_ context.Context, value Observation) {
			observation = value
		})},
		func(context.Context, pgx.Tx) error { return nil },
	)
	if err != nil {
		t.Fatalf("RunSavepoint() error = %v", err)
	}
	if observation.Operation != OperationSavepoint || observation.Outcome != OutcomeSuccess {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestRunSavepointReportsPanicAndRepanics(t *testing.T) {
	t.Parallel()

	child := &stubTx{}
	parent := &stubTx{beginTx: child}
	var observation Observation
	const panicValue = "nested panic"
	defer func() {
		if recovered := recover(); recovered != panicValue {
			t.Fatalf("recovered panic = %v", recovered)
		}
		if observation.Operation != OperationSavepoint || observation.Outcome != OutcomePanic {
			t.Fatalf("observation = %#v", observation)
		}
	}()

	_ = RunSavepoint(
		context.Background(),
		parent,
		SavepointOptions{Observer: ObserverFunc(func(_ context.Context, value Observation) {
			observation = value
		})},
		func(context.Context, pgx.Tx) error { panic(panicValue) },
	)
}

func TestTransactionRunnersRejectNilCallback(t *testing.T) {
	t.Parallel()

	err := RunTransaction(context.Background(), &stubBeginner{tx: &stubTx{}}, TransactionOptions{}, nil)
	if !errors.Is(err, ErrNilTransactionCallback) {
		t.Fatalf("RunTransaction() error = %v, want ErrNilTransactionCallback", err)
	}

	err = RunSavepoint(context.Background(), &stubTx{}, SavepointOptions{}, nil)
	if !errors.Is(err, ErrNilTransactionCallback) {
		t.Fatalf("RunSavepoint() error = %v, want ErrNilTransactionCallback", err)
	}
}

func TestRunTransactionReportsBoundedObservation(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("work failed")
	var observation Observation
	err := RunTransaction(
		context.Background(),
		&stubBeginner{tx: &stubTx{}},
		TransactionOptions{
			Observer: ObserverFunc(func(_ context.Context, value Observation) {
				observation = value
			}),
		},
		func(context.Context, pgx.Tx) error { return sentinel },
	)
	if !errors.Is(err, sentinel) {
		t.Fatalf("RunTransaction() error = %v, want sentinel", err)
	}
	if observation.Operation != OperationTransaction || observation.Outcome != OutcomeError ||
		observation.ErrorKind != ErrorUnknown || observation.Duration < 0 {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestRunTransactionRollsBackAndReportsGoexit(t *testing.T) {
	t.Parallel()

	tx := &stubTx{}
	var observation Observation
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = RunTransaction(
			context.Background(),
			&stubBeginner{tx: tx},
			TransactionOptions{Observer: ObserverFunc(func(_ context.Context, value Observation) {
				observation = value
			})},
			func(context.Context, pgx.Tx) error {
				runtime.Goexit()

				return nil
			},
		)
	}()
	<-done

	if tx.commits != 0 || tx.rollbacks != 1 {
		t.Fatalf("finalization calls = commit %d rollback %d, want 0 and 1", tx.commits, tx.rollbacks)
	}
	if observation.Operation != OperationTransaction || observation.Outcome != OutcomeAborted {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestRunSavepointRollsBackAndReportsGoexit(t *testing.T) {
	t.Parallel()

	child := &stubTx{}
	parent := &stubTx{beginTx: child}
	var observation Observation
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = RunSavepoint(
			context.Background(),
			parent,
			SavepointOptions{Observer: ObserverFunc(func(_ context.Context, value Observation) {
				observation = value
			})},
			func(context.Context, pgx.Tx) error {
				runtime.Goexit()

				return nil
			},
		)
	}()
	<-done

	if child.commits != 0 || child.rollbacks != 1 {
		t.Fatalf("finalization calls = commit %d rollback %d, want 0 and 1", child.commits, child.rollbacks)
	}
	if observation.Operation != OperationSavepoint || observation.Outcome != OutcomeAborted {
		t.Fatalf("observation = %#v", observation)
	}
}

type stubBeginner struct {
	tx       pgx.Tx
	beginErr error
	options  pgx.TxOptions
}

func (s *stubBeginner) BeginTx(_ context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	s.options = options

	return s.tx, s.beginErr
}

// stubTx captures finalization and injected terminal paths; native server commit
// outcomes and isolation semantics belong to the tagged integration suite.
type stubTx struct {
	begins      int
	beginTx     pgx.Tx
	beginErr    error
	commits     int
	rollbacks   int
	commitErr   error
	commit      func(context.Context) error
	rollbackErr error
	rollback    func(context.Context) error
}

func (s *stubTx) Begin(context.Context) (pgx.Tx, error) {
	s.begins++

	return s.beginTx, s.beginErr
}
func (s *stubTx) Commit(ctx context.Context) error {
	s.commits++
	if s.commit != nil {
		return s.commit(ctx)
	}

	return s.commitErr
}
func (s *stubTx) Rollback(ctx context.Context) error {
	s.rollbacks++
	if s.rollback != nil {
		return s.rollback(ctx)
	}

	return s.rollbackErr
}
func (s *stubTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.ErrUnsupported
}
func (s *stubTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }
func (s *stubTx) LargeObjects() pgx.LargeObjects                         { return pgx.LargeObjects{} }
func (s *stubTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, errors.ErrUnsupported
}
func (s *stubTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.ErrUnsupported
}
func (s *stubTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.ErrUnsupported
}
func (s *stubTx) QueryRow(context.Context, string, ...any) pgx.Row { return nil }
func (s *stubTx) Conn() *pgx.Conn                                  { return nil }
