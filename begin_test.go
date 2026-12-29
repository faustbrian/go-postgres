package postgres

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestRunWithBeginCleanupBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		timeout, ceiling, want time.Duration
	}{
		{"absent", 0, 0, 5 * time.Second},
		{"later", 2 * time.Second, 20 * time.Second, 2 * time.Second},
		{"earlier", 0, 4 * time.Second, time.Second},
		{"elapsed", time.Second, time.Second, -2 * time.Second},
		{"equal", time.Second, 4 * time.Second, time.Second},
		{"negative", -time.Second, 0, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				type requestID struct{}
				start := time.Now()
				ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), requestID{}, "value"), time.Second)
				defer cancel()
				opts := BeginOptions{RollbackOnly: true, CleanupTimeout: tc.timeout}
				if tc.ceiling != 0 {
					opts.CleanupDeadline = start.Add(tc.ceiling)
				}
				var called bool
				tx := &stubTx{rollback: func(cleanup context.Context) error {
					deadline, ok := cleanup.Deadline()
					want := start.Add(3*time.Second + tc.want)
					if !ok || !deadline.Equal(want) || cleanup.Value(requestID{}) != "value" {
						t.Fatalf("rollback deadline %v, want %v with original request value", deadline, want)
					}
					if (tc.want <= 0) != errors.Is(cleanup.Err(), context.DeadlineExceeded) {
						t.Fatalf("cleanup cancellation: %v", cleanup.Err())
					}
					return nil
				}}
				db := &stubTx{beginTx: tx}
				err := RunWithBegin(ctx, db.Begin, opts, func(work context.Context, child pgx.Tx) error {
					if work != ctx || child != tx || called {
						t.Fatal("wrong transaction, context, or callback count")
					}
					called = true
					time.Sleep(3 * time.Second)
					return nil
				})
				if err != nil || !called || tx.rollbacks != 1 || tx.commits != 0 || db.rollbacks+db.commits != 0 {
					t.Fatalf("err=%v, called=%t, commits=%d, rollbacks=%d", err, called, tx.commits, tx.rollbacks)
				}
			})
		})
	}
}

func TestRunWithBeginSeparatesWorkFromRollbackFailure(t *testing.T) {
	t.Parallel()
	work := errors.New("query failed")
	secondary := errors.New("connection dropped")
	cleanup := errors.Join(pgx.ErrTxClosed, secondary)
	expired := time.Now().Add(-time.Hour)
	tx := &stubTx{rollback: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(expired) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("rollback regained an expired budget")
		}
		return cleanup
	}}
	var observations []Outcome
	opts := BeginOptions{CleanupDeadline: expired, Observer: ObserverFunc(func(_ context.Context, obs Observation) {
		if tx.rollbacks != 1 {
			t.Error("observed before cleanup")
		}
		observations = append(observations, obs.Outcome)
	})}
	err := RunWithBegin(t.Context(), (&stubTx{beginTx: tx}).Begin, opts, func(context.Context, pgx.Tx) error { return work })
	rollback, ok := errors.AsType[*RollbackError](err)
	if !ok || rollback.Cause != cleanup || !errors.Is(err, work) || errors.Is(rollback, work) || !errors.Is(err, secondary) {
		t.Fatalf("work and rollback = %v", err)
	}
	if len(observations) != 1 || observations[0] != OutcomeError || tx.commits != 0 {
		t.Fatalf("outcomes=%v commits=%d", observations, tx.commits)
	}
}

func TestRunWithBeginOwnsOnlyTheChild(t *testing.T) {
	t.Parallel()
	lost := errors.New("lost commit response")
	ctx := t.Context()
	child := &stubTx{commit: func(commit context.Context) error {
		if commit != ctx {
			t.Error("commit lost the caller context")
		}
		return lost
	}}
	parent := &stubTx{beginTx: child}
	err := RunWithBegin(ctx, parent.Begin, BeginOptions{}, func(context.Context, pgx.Tx) error { return nil })
	if !errors.Is(err, lost) || parent.begins != 1 || parent.rollbacks+parent.commits != 0 || child.commits != 1 || child.rollbacks != 0 {
		t.Fatalf("commit=%d rollback=%d error=%v", child.commits, child.rollbacks, err)
	}
}

func TestRunWithBeginRejectsUnavailableWork(t *testing.T) {
	t.Parallel()
	missing := errors.New("no connection")
	parent := &stubTx{beginErr: missing}
	fn := func(context.Context, pgx.Tx) error { t.Fatal("unexpected work"); return nil }
	if err := RunWithBegin(t.Context(), parent.Begin, BeginOptions{}, nil); !errors.Is(err, ErrNilTransactionCallback) || parent.begins != 0 {
		t.Fatalf("missing callback: %v, begins=%d", err, parent.begins)
	}
	if err := RunWithBegin(t.Context(), nil, BeginOptions{}, fn); !errors.Is(err, ErrNilBegin) {
		t.Fatalf("missing begin: %v", err)
	}
	if err := RunWithBegin(t.Context(), parent.Begin, BeginOptions{}, fn); !errors.Is(err, missing) || parent.begins != 1 {
		t.Fatalf("failed begin: %v, begins=%d", err, parent.begins)
	}
}

func TestRunWithBeginAbnormalExit(t *testing.T) {
	t.Parallel()
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("goexit=%t", abort), func(t *testing.T) {
			parent := &stubTx{beginTx: &stubTx{rollback: func(context.Context) error { panic("cleanup panic") }}}
			cause := errors.New("work panic")
			done := make(chan any, 1)
			var outcome Outcome
			go func() {
				defer func() { done <- recover() }()
				_ = RunWithBegin(t.Context(), parent.Begin, BeginOptions{Observer: ObserverFunc(func(_ context.Context, o Observation) { outcome = o.Outcome })}, func(context.Context, pgx.Tx) error {
					if abort {
						runtime.Goexit()
					}
					panic(cause)
				})
			}()
			got := <-done
			if abort && (got != nil || outcome != OutcomeAborted) || !abort && (got != cause || outcome != OutcomePanic) {
				t.Fatalf("control flow=%v, outcome=%v", got, outcome)
			}
			if child := parent.beginTx.(*stubTx); child.rollbacks != 1 || child.commits != 0 {
				t.Fatalf("commit=%d rollback=%d", child.commits, child.rollbacks)
			}
		})
	}
}
