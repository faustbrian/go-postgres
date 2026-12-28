package postgrestest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/faustbrian/go-postgres/v3/internal/txscope"
	"github.com/jackc/pgx/v5"
)

const (
	// DefaultIsolationCleanupTimeout bounds the rollback that restores test
	// isolation after cancellation, panic, or goroutine termination.
	DefaultIsolationCleanupTimeout = 5 * time.Second
)

var (
	// ErrNilIsolationCallback reports a missing isolated test body.
	ErrNilIsolationCallback = errors.New("postgrestest: isolation callback is nil")
)

// IsolationBeginner is implemented by pgx.Conn, pgxpool.Pool, pgxpool.Conn,
// and pgx.Tx values that can begin a transaction.
type IsolationBeginner interface {
	// Begin returns a transaction to be borrowed by the isolation callback and
	// then rolled back.
	Begin(context.Context) (pgx.Tx, error)
}

// RunIsolated executes fn once in a transaction that is always rolled back.
// It is suitable only when the code under test does not commit, open other
// connections, execute non-transactional DDL, or depend on external side
// effects. Callback and rollback errors remain inspectable through errors.Is
// and errors.As. A panic triggers bounded rollback before the original value
// is re-panicked, and goroutine termination cannot skip rollback. A cleanup
// panic cannot replace a returned callback error or either terminal callback
// path. With no earlier callback cause, a rollback panic propagates rather than
// reporting successful isolation. A non-nil ctx and usable beginner are required;
// the callback must not retain or finalize tx. Cleanup detaches caller cancellation
// and deadlines but retains context values. The callback itself is not forcibly
// bounded and this helper performs no retries.
func RunIsolated(
	ctx context.Context,
	beginner IsolationBeginner,
	fn func(context.Context, pgx.Tx) error,
) error {
	if fn == nil {
		return ErrNilIsolationCallback
	}

	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgrestest: begin isolated transaction: %w", err)
	}

	return txscope.Run(ctx, tx, txscope.Policy{
		CleanupTimeout: DefaultIsolationCleanupTimeout,
		RollbackError: func(err error) error {
			return fmt.Errorf("postgrestest: rollback isolated transaction: %w", err)
		},
	}, fn)
}
