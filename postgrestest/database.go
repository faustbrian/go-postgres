// Package postgrestest provides isolated PostgreSQL databases for integration
// tests. Open uses Testcontainers; OpenExternal can use a test server. It never
// substitutes a fake for PostgreSQL semantics. Release test fixtures with
// Shutdown. RunIsolated rolls back only work performed on its supplied transaction.
package postgrestest

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	gopostgres "github.com/faustbrian/go-postgres/v3"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	testcontainerspostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	defaultImage          = "postgres:18-alpine"
	defaultDatabase       = "postgres_test"
	defaultUsername       = "postgres_test"
	defaultPassword       = "postgres_test"
	defaultCleanupTimeout = 30 * time.Second
)

// Config controls an isolated PostgreSQL database. Setup runs exactly once
// after PostgreSQL is accepting connections and receives its complete DSN.
// Setup errors, panics, or goroutine termination trigger bounded fixture
// cleanup. The original setup panic is preserved even if termination also
// panics.
type Config struct {
	// Image selects the container image; empty selects postgres:18-alpine.
	Image string
	// Database selects the initial database; empty selects postgres_test.
	Database string
	// Username selects the test login; empty selects postgres_test.
	Username string
	// Password selects test credentials; empty selects postgres_test. Never
	// log the DSN.
	Password string
	// HostPort optionally binds PostgreSQL to a stable loopback port. It is
	// useful for stop/start tests whose client endpoint must not move.
	HostPort string
	// CleanupTimeout bounds fixture cleanup even when the setup context
	// has already been canceled. Nonpositive values select 30s.
	CleanupTimeout time.Duration
	// Setup runs once after startup. An error, panic, or goroutine termination
	// triggers bounded cleanup. See OpenExternal for diagnostic redaction.
	Setup func(context.Context, string) error
}

// Database owns a PostgreSQL test fixture and its connection string. Acquire
// it with Open; its zero value is not usable and it must not be copied after use.
// Concurrent Shutdown calls share one termination; native Container operations
// require separate application coordination.
type Database struct {
	fixture        databaseFixture
	native         *testcontainerspostgres.PostgresContainer
	dsn            string
	cleanupTimeout time.Duration
	shutdownOnce   sync.Once
	shutdownDone   chan struct{}
	shutdownErr    error
}

// Open creates a PostgreSQL fixture, waits for readiness, obtains a DSN,
// and invokes the optional setup hook synchronously. Nil or already-canceled
// ctx is refused before startup. Startup failures attempt to terminate any
// returned container with an independent cleanup timeout and join cleanup errors.
// A successful result transfers fixture ownership to the caller, who must
// Shutdown it. Container connection-string/setup errors may join cleanup
// errors and can contain native or application credentials. A caller
// panic still propagates.
// Setup must cooperate with ctx; cleanup bounds cannot preempt blocking code.
func Open(ctx context.Context, config Config) (*Database, error) {
	return openDatabase(ctx, config, startPostgreSQL)
}

func openDatabase(ctx context.Context, config Config, starter databaseStarter) (*Database, error) {
	if ctx == nil {
		return nil, gopostgres.ErrContextRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	return startDatabase(ctx, config, starter)
}

// ExternalConfig selects a disposable server for OpenExternal. The embedded
// Config also supplies the container settings when the variable is blank.
type ExternalConfig struct {
	Config
	// DSNEnv names an environment variable holding a PostgreSQL
	// maintenance URL. An empty name or blank value keeps Testcontainers.
	// Otherwise Database is a prefix and the server login is reused. Image,
	// HostPort, Username and Password are ignored for generated databases.
	DSNEnv string
	// ExactNames creates Database and a fresh LOGIN SUPERUSER
	// with Username and Password instead. Use only on disposable test
	// servers. OpenExternal waits for overlapping names in this process until ctx
	// ends. Existing objects are never adopted.
	ExactNames bool
	// CleanupCreatedRoles reserves every new role on a disposable external
	// cluster exclusively for this process. The last overlapping fixture
	// removes roles created since registration. Never enable on a shared
	// server, even when using a separate database.
	CleanupCreatedRoles bool
}

// OpenExternal creates a fixture on the explicitly selected disposable
// cluster. If DSNEnv is blank or unset it uses Open with the embedded Config.
// External errors redact native diagnostics; setup errors retain errors.Is
// matching without exposing callback messages or wrapped causes.
func OpenExternal(ctx context.Context, config ExternalConfig) (*Database, error) {
	return openExternal(ctx, config, startPostgreSQL)
}

func openExternal(ctx context.Context, config ExternalConfig, starter databaseStarter) (*Database, error) {
	if ctx == nil {
		return nil, gopostgres.ErrContextRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	if url := strings.TrimSpace(os.Getenv(config.DSNEnv)); url != "" {
		config.Config = withDefaults(config.Config)
		return startExternal(ctx, config, url)
	}
	return startDatabase(ctx, config.Config, starter)
}

type databaseFixture interface {
	shutdown(context.Context) error
}

func (s startedDatabase) shutdown(ctx context.Context) error {
	return s.container.Terminate(ctx)
}

type testDatabase interface {
	ConnectionString(context.Context, ...string) (string, error)
	Terminate(context.Context, ...testcontainers.TerminateOption) error
}

type startedDatabase struct {
	container testDatabase
	native    *testcontainerspostgres.PostgresContainer
}

type databaseStarter func(context.Context, Config) (startedDatabase, error)

func startPostgreSQL(ctx context.Context, config Config) (startedDatabase, error) {
	options := []testcontainers.ContainerCustomizer{
		testcontainerspostgres.WithDatabase(config.Database),
		testcontainerspostgres.WithUsername(config.Username),
		testcontainerspostgres.WithPassword(config.Password),
		testcontainerspostgres.BasicWaitStrategies(),
	}
	if config.HostPort != "" {
		options = append(options, testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.PortBindings = network.PortMap{
				network.MustParsePort("5432/tcp"): {
					{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: config.HostPort},
				},
			}
		}))
	}
	container, err := testcontainerspostgres.Run(
		ctx,
		config.Image,
		options...,
	)
	if container == nil {
		return startedDatabase{}, err
	}

	return startedDatabase{container: container, native: container}, err
}

func startDatabase(ctx context.Context, config Config, starter databaseStarter) (*Database, error) {
	config = withDefaults(config)
	started, err := starter(ctx, config)
	if err != nil {
		startupErr := fmt.Errorf("postgrestest: start PostgreSQL: %w", err)
		if started.container == nil {
			return nil, startupErr
		}
		// testcontainerspostgres.Run can return an owned container together with
		// a readiness/startup error; it still needs termination before returning.
		cleanupCtx, cancel := cleanupContext(ctx, config.CleanupTimeout)
		defer cancel()
		return nil, errors.Join(startupErr, terminate(cleanupCtx, started.container))
	}

	dsn, err := started.container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		cleanupCtx, cancel := cleanupContext(ctx, config.CleanupTimeout)
		defer cancel()

		return nil, errors.Join(
			fmt.Errorf("postgrestest: obtain connection string: %w", err),
			terminateAfterConnectionStringError(cleanupCtx, started.container),
		)
	}

	database := &Database{
		fixture:        started,
		native:         started.native,
		dsn:            dsn,
		cleanupTimeout: config.CleanupTimeout,
		shutdownDone:   make(chan struct{}),
	}
	if config.Setup != nil {
		if err := setupDatabase(ctx, database, config.Setup); err != nil {
			return nil, err
		}
	}

	return database, nil
}

func terminateAfterConnectionStringError(ctx context.Context, container testDatabase) (err error) {
	defer func() {
		if recover() != nil {
			err = nil
		}
	}()

	return container.Terminate(ctx)
}

func setupDatabase(
	ctx context.Context,
	database *Database,
	setup func(context.Context, string) error,
) (err error) {
	completed := false
	defer func() {
		panicValue := recover()
		if panicValue == nil && completed {
			return
		}

		cleanupCtx, cancel := cleanupContext(ctx, database.cleanupTimeout)
		defer cancel()
		closeAfterTerminalSetup(cleanupCtx, database)
		if panicValue != nil {
			panic(panicValue)
		}
	}()

	setupErr := setup(ctx, database.dsn)
	completed = true
	if setupErr != nil {
		cleanupCtx, cancel := cleanupContext(ctx, database.cleanupTimeout)
		defer cancel()

		return errors.Join(
			fmt.Errorf("postgrestest: setup database: %w", setupErr),
			closeAfterSetupError(cleanupCtx, database),
		)
	}

	return nil
}

func closeAfterSetupError(ctx context.Context, database *Database) error {
	return database.Shutdown(ctx)
}

func closeAfterTerminalSetup(ctx context.Context, database *Database) {
	defer func() {
		_ = recover()
	}()
	_ = database.Shutdown(ctx)
}

// DSN returns the complete pgx-compatible connection string. Treat it as a
// secret because it contains the configured test credentials.
func (d *Database) DSN() string {
	return d.dsn
}

// Container returns nil for external fixtures. Otherwise it borrows the
// native testcontainers PostgreSQL container without transferring ownership.
// Direct stop/start or termination bypasses this helper
// lifecycle; coordinate it explicitly and retain responsibility for Shutdown.
func (d *Database) Container() *testcontainerspostgres.PostgresContainer {
	return d.native
}

// Shutdown starts one caller-independent, bounded fixture cleanup and
// lets each caller wait with its own context. Repeated calls return the shared
// terminal cleanup result. The first caller supplies context values, but
// its cancellation/deadline is detached from cleanup and replaced with the
// configured cleanup timeout. A caller that stops waiting has not proved cleanup
// completed. Native termination must cooperate with its context; it is not
// forcibly interrupted. Nil ctx is refused without starting termination.
func (d *Database) Shutdown(ctx context.Context) error {
	if ctx == nil {
		return gopostgres.ErrContextRequired
	}

	// The termination goroutine publishes shutdownErr by closing shutdownDone;
	// individual waiting callers do not own the terminal result or channel.
	d.shutdownOnce.Do(func() {
		go func() {
			cleanupCtx, cancel := cleanupContext(ctx, d.cleanupTimeout)
			defer cancel()
			d.shutdownErr = safeCleanup(cleanupCtx, d.fixture.shutdown)
			close(d.shutdownDone)
		}()
	})

	select {
	case <-d.shutdownDone:
		return d.shutdownErr
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func terminate(ctx context.Context, database testDatabase) error {
	return safeCleanup(ctx, func(ctx context.Context) error { return database.Terminate(ctx) })
}

func safeCleanup(ctx context.Context, cleanup func(context.Context) error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("postgrestest: container termination panicked")
		}
	}()

	return cleanup(ctx)
}

func withDefaults(config Config) Config {
	if config.Image == "" {
		config.Image = defaultImage
	}
	if config.Database == "" {
		config.Database = defaultDatabase
	}
	if config.Username == "" {
		config.Username = defaultUsername
	}
	if config.Password == "" {
		config.Password = defaultPassword
	}
	if config.CleanupTimeout <= 0 {
		config.CleanupTimeout = defaultCleanupTimeout
	}

	return config
}

func cleanupContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}
