// Command migrations applies embedded schema changes as a deployment job on a
// dedicated small pool. DATABASE_URL and a reachable database are required.
// The pool owns the database/sql handle the runner uses, and go-migrations
// reads the embedded SQL files; the application owns pool cleanup.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	migrations "github.com/faustbrian/go-migrations/v4"
	migrationpostgres "github.com/faustbrian/go-migrations/v4/postgres"
	"github.com/faustbrian/go-postgres/v3"
)

//go:embed schema/*.sql
var migrationFiles embed.FS

func main() {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		syscall.SIGINT,
		syscall.SIGTERM,
	)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	// A dedicated small pool keeps migration session state (SET, SET ROLE)
	// away from the application's serving pool.
	config := postgres.NativeConfig(dsn)
	config.MaxConns = 2
	config.AcquireTimeout = 30 * time.Second
	config.ShutdownTimeout = 30 * time.Second
	pool, err := postgres.Connect(ctx, config)
	if err != nil {
		return fmt.Errorf("open migration pool: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := pool.Shutdown(closeCtx); err != nil {
			log.Printf("close migration pool: %v", err)
		}
	}()

	source, err := migrations.NewEmbedSource(migrationFiles, "schema")
	if err != nil {
		return fmt.Errorf("create migration source: %w", err)
	}
	backend, err := migrationpostgres.New(
		pool.SQLDB(),
		migrationpostgres.WithLockTimeout(30*time.Second),
		migrationpostgres.WithStatementTimeout(5*time.Minute),
	)
	if err != nil {
		return fmt.Errorf("create migration backend: %w", err)
	}
	runner, err := migrations.NewRunner(source, backend)
	if err != nil {
		return fmt.Errorf("create migration runner: %w", err)
	}
	plan, err := runner.Plan(ctx)
	if err != nil {
		return fmt.Errorf("plan migrations: %w", err)
	}
	for _, step := range plan.Steps() {
		log.Printf(
			"planned action=%d version=%s name=%s",
			step.Action(),
			step.Migration().Version(),
			step.Migration().Name(),
		)
	}
	result, err := runner.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	log.Printf("completed migrations=%d", len(result.Records()))

	return nil
}
