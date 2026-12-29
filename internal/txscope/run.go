// Package txscope owns finalization of borrowed pgx transactions.
package txscope

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Policy specifies how the owner finishes successful work and reports cleanup.
type Policy struct {
	CleanupTimeout  time.Duration
	CleanupDeadline time.Time
	// Commit is nil for rollback-only work. Any returned commit result is terminal.
	Commit func(context.Context) error
	// RollbackError maps a non-nil driver error to this owner's diagnostic.
	RollbackError func(error) error
}

// Run lends tx to fn once. It owns finalization even across panic and Goexit.
func Run(ctx context.Context, tx pgx.Tx, policy Policy, fn func(context.Context, pgx.Tx) error) (err error) {
	needsRollback := true
	defer func() {
		if !needsRollback {
			return
		}
		if err == nil {
			// Panic or Goexit: do not recover or replace the original control flow.
			_ = rollbackAfterFailure(ctx, tx, policy)
			return
		}
		err = errors.Join(err, rollbackAfterFailure(ctx, tx, policy))
	}()
	err = fn(ctx, tx)
	if err != nil {
		return err
	}
	if policy.Commit == nil {
		// Disarm first: a cleanup panic is observable and must not retry rollback.
		needsRollback = false
		return rollback(ctx, tx, policy)
	}
	// A panic during commit leaves cleanup armed; any returned result is terminal.
	err = policy.Commit(ctx)
	needsRollback = false
	return err
}

func rollbackAfterFailure(ctx context.Context, tx pgx.Tx, policy Policy) (err error) {
	defer func() {
		_ = recover()
	}()
	return rollback(ctx, tx, policy)
}

func rollback(ctx context.Context, tx pgx.Tx, policy Policy) error {
	deadline := time.Now().Add(policy.CleanupTimeout)
	if !policy.CleanupDeadline.IsZero() && policy.CleanupDeadline.Before(deadline) {
		deadline = policy.CleanupDeadline
	}
	cleanup, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	if err := tx.Rollback(cleanup); err != nil {
		return policy.RollbackError(err)
	}
	return nil
}
