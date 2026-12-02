// Command migrations applies embedded schema changes as a deployment job using
// an independently versioned, published-v1 postgres dependency, not this root
// module. DATABASE_URL and a reachable database are required; the application
// owns migration locking, native SQL bridging and pool cleanup.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	migrations "github.com/faustbrian/go-migrations/v2"
	migrationpostgres "github.com/faustbrian/go-migrations/v2/postgres"
	postgres "github.com/faustbrian/go-postgres"
	"github.com/jackc/pgx/v5/stdlib"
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
	pool, err := postgres.Connect(ctx, postgres.Config{
		DSN:             dsn,
		MaxConns:        2,
		AcquireTimeout:  30 * time.Second,
		ShutdownTimeout: 30 * time.Second,
	})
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

	database := stdlib.OpenDBFromPool(pool.Raw())
	defer func() { _ = database.Close() }()
	source, err := migrations.NewFSSource(embeddedSourceFileSystem{files: migrationFiles}, "schema")
	if err != nil {
		return fmt.Errorf("create migration source: %w", err)
	}
	backend, err := migrationpostgres.New(
		database,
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

// embeddedSourceFileSystem admits entry counts and aggregate names before
// conversion, and reads at most maxBytes+1 to distinguish overflow from EOF.
type embeddedSourceFileSystem struct {
	files embed.FS
}

func (filesystem embeddedSourceFileSystem) ReadDir(
	ctx context.Context,
	root string,
	limits migrations.SourceDirectoryLimits,
) ([]migrations.SourceEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(filesystem.files, root)
	if err != nil {
		return nil, err
	}
	if len(entries) > limits.MaxEntries {
		return nil, migrations.ErrSourceLimit
	}
	converted := make([]migrations.SourceEntry, 0, len(entries))
	totalNameBytes := 0
	for _, entry := range entries {
		name := entry.Name()
		if len(name) > limits.MaxNameBytes || len(name) > limits.MaxTotalNameBytes-totalNameBytes {
			return nil, migrations.ErrSourceLimit
		}
		totalNameBytes += len(name)
		converted = append(converted, migrations.SourceEntry{Name: name, Directory: entry.IsDir()})
	}

	return converted, ctx.Err()
}

func (filesystem embeddedSourceFileSystem) ReadFile(
	ctx context.Context,
	name string,
	maxBytes int,
) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes < 0 {
		return nil, migrations.ErrInvalidEncoding
	}
	file, err := filesystem.files.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	contents, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(contents) > maxBytes {
		return nil, migrations.ErrInvalidEncoding
	}

	return contents, ctx.Err()
}
