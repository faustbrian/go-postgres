//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/faustbrian/go-postgres/v3"
	"github.com/faustbrian/go-postgres/v3/postgrestest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestMigrateReleasesCleanSessions applies the embedded history twice on a
// two-connection pool, then checks that every pooled session is back at the
// server defaults with no advisory lock left, and that the pool shuts down
// without waiting on a leased migration session.
func TestMigrateReleasesCleanSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	database, err := postgrestest.Open(ctx, postgrestest.Config{})
	if err != nil {
		t.Fatalf("start PostgreSQL: %v", err)
	}
	t.Cleanup(func() {
		if err := database.Shutdown(context.Background()); err != nil {
			t.Errorf("stop PostgreSQL: %v", err)
		}
	})

	config := postgres.NativeConfig(database.DSN())
	config.MaxConns = 2
	pool, err := postgres.Connect(ctx, config)
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	shutdown := func() error {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		return pool.Shutdown(closeCtx)
	}
	shut := false
	t.Cleanup(func() {
		if !shut {
			_ = shutdown()
		}
	})

	for run := 1; run <= 2; run++ {
		if err := migrate(ctx, pool); err != nil {
			t.Fatalf("migrate() run %d error = %v", run, err)
		}
	}

	var indexed bool
	if err := pool.Raw().QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE tablename = 'widgets' AND indexname = 'widgets_name_idx')`,
	).Scan(&indexed); err != nil {
		t.Fatalf("inspect schema: %v", err)
	}
	if !indexed {
		t.Fatal("migrate() did not create widgets_name_idx")
	}

	var defaultStatementTimeout, defaultLockTimeout string
	if err := pool.Raw().QueryRow(ctx,
		`SELECT (SELECT reset_val FROM pg_settings WHERE name = 'statement_timeout'),
		        (SELECT reset_val FROM pg_settings WHERE name = 'lock_timeout')`,
	).Scan(&defaultStatementTimeout, &defaultLockTimeout); err != nil {
		t.Fatalf("read setting defaults: %v", err)
	}
	// Hold both connections at once so every pooled session is inspected.
	first, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire() first error = %v", err)
	}
	second, err := pool.Acquire(ctx)
	if err != nil {
		first.Release()
		t.Fatalf("Acquire() second error = %v", err)
	}
	for index, conn := range []*pgxpool.Conn{first, second} {
		var statementTimeout, lockTimeout string
		var advisoryLocks int
		if err := conn.QueryRow(ctx,
			`SELECT current_setting('statement_timeout'), current_setting('lock_timeout'),
			        (SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid())`,
		).Scan(&statementTimeout, &lockTimeout, &advisoryLocks); err != nil {
			t.Fatalf("inspect session %d: %v", index, err)
		}
		if statementTimeout != defaultStatementTimeout || lockTimeout != defaultLockTimeout {
			t.Errorf("session %d settings = statement_timeout %q, lock_timeout %q; want server defaults %q, %q",
				index, statementTimeout, lockTimeout, defaultStatementTimeout, defaultLockTimeout)
		}
		if advisoryLocks != 0 {
			t.Errorf("session %d holds %d advisory locks after migrate()", index, advisoryLocks)
		}
	}
	first.Release()
	second.Release()

	shut = true
	if err := shutdown(); err != nil {
		t.Fatalf("Shutdown() after migrate() error = %v", err)
	}
}
