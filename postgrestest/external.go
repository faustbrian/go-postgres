package postgrestest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// PostgreSQL's stock NAMEDATALEN is 64 including the trailing NUL.
	// Reject truncation: DROP would otherwise address a different identifier.
	identifierBytes        = 63
	externalStartupTimeout = 2 * time.Minute
)

var errInvalidURL = errors.New("expected a PostgreSQL URL without identity overrides")

func externalURL(base string, config Config) (string, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" || parsed.Fragment != "" || parsed.Opaque != "" {
		return "", errInvalidURL
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	host := query.Get("host")
	if err != nil || parsed.Hostname() == "" && host == "" || len(query["host"]) > 1 || strings.Contains(host, ",") || strings.Contains(parsed.Hostname(), ",") {
		return "", errInvalidURL
	}
	// pgx lets query values override the path and userinfo. Never let a
	// fixture DSN route setup to the maintenance database or its login.
	for key := range query {
		switch strings.ToLower(key) {
		case "dbname", "database", "user", "password", "service", "role", "options", "session_authorization":
			return "", errInvalidURL
		}
	}
	parsed.Path = "/" + config.Database
	parsed.RawPath = ""
	if config.ExternalExactNames {
		parsed.User = url.UserPassword(config.Username, config.Password)
	}
	dsn := parsed.String()
	target, err := pgx.ParseConfig(dsn)
	if err != nil || target.Database != config.Database {
		return "", errInvalidURL
	}
	if config.ExternalExactNames && (target.User != config.Username || target.Password != config.Password) {
		return "", errInvalidURL
	}
	for _, fallback := range target.Fallbacks {
		if fallback.Host != target.Host || fallback.Port != target.Port {
			return "", errInvalidURL
		}
	}
	return dsn, nil
}

func externalName(config Config) (string, error) {
	name := config.Database
	if strings.ContainsRune(name, 0) || !utf8.ValidString(name) {
		return "", errors.New("invalid database identifier")
	}
	if config.ExternalExactNames {
		if len(name) > identifierBytes || len(config.Username) > identifierBytes || !utf8.ValidString(config.Username) ||
			strings.ContainsRune(config.Username, 0) || strings.ContainsRune(config.Password, 0) || !utf8.ValidString(config.Password) {
			return "", errors.New("invalid exact database or login")
		}
		return name, nil
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errors.New("generate fixture suffix")
	}
	suffix := "_" + hex.EncodeToString(random[:])
	if available := identifierBytes - len(suffix); len(name) > available {
		name = name[:available]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	return name + suffix, nil
}

func startExternal(parent context.Context, config Config, base string) (*Database, error) {
	ctx, cancel := context.WithTimeout(parent, externalStartupTimeout)
	defer cancel()
	name, err := externalName(config)
	if err != nil {
		return nil, fmt.Errorf("postgrestest: %w", err)
	}
	config.Database = name
	dsn, err := externalURL(base, config)
	if err != nil {
		return nil, fmt.Errorf("postgrestest: %s: %w", config.ExternalDSNEnv, err)
	}
	adminConfig, err := pgx.ParseConfig(base)
	if err != nil {
		return nil, fmt.Errorf("postgrestest: %s: %w", config.ExternalDSNEnv, errInvalidURL)
	}
	admin, err := connectAdmin(ctx, adminConfig)
	if err != nil {
		return nil, err
	}
	fixture := &externalFixture{admin: admin, database: name}
	if config.ExternalExactNames {
		fixture.role = config.Username
	}
	database := &Database{
		cleanup: fixture.shutdown, dsn: dsn,
		cleanupTimeout: config.CleanupTimeout, shutdownDone: make(chan struct{}),
	}
	if err := fixture.create(ctx, config, dsn); err != nil {
		cleanup, cancelCleanup := cleanupContext(ctx, config.CleanupTimeout)
		defer cancelCleanup()
		return nil, errors.Join(err, database.Shutdown(cleanup))
	}
	if config.Setup != nil {
		if err := setupDatabase(parent, database, func(ctx context.Context, dsn string) error {
			if err := config.Setup(ctx, dsn); err != nil {
				return &externalSetupError{cause: err}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return database, nil
}

// A callback may include the complete DSN in its error. Preserve errors.Is
// matching without exposing credentials through Error or an unwrapped chain.
type externalSetupError struct{ cause error }

func (*externalSetupError) Error() string          { return "external setup callback failed" }
func (e *externalSetupError) Is(target error) bool { return errors.Is(e.cause, target) }

func connectAdmin(ctx context.Context, config *pgx.ConnConfig) (*pgx.Conn, error) {
	for {
		admin, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			return admin, nil
		}
		if server, ok := errors.AsType[*pgconn.PgError](err); ok && server.Code != "57P03" {
			return nil, externalError(ctx, "connect to external PostgreSQL", err)
		}
		select {
		case <-ctx.Done():
			return nil, externalError(ctx, "wait for external PostgreSQL", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Native errors can contain the connection URL or fragments of the CREATE
// ROLE statement. Retain the operation and SQLSTATE, not native diagnostics.
func externalError(ctx context.Context, operation string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("postgrestest: %s: %w", operation, ctx.Err())
	}
	if server, ok := errors.AsType[*pgconn.PgError](err); ok {
		return fmt.Errorf("postgrestest: %s: SQLSTATE %s", operation, server.Code)
	}
	return fmt.Errorf("postgrestest: %s failed", operation)
}

type externalFixture struct {
	admin              *pgx.Conn
	database, role     string
	databaseID, roleID uint32
	batch              *fixtureBatch
}

func (f *externalFixture) create(ctx context.Context, config Config, dsn string) error {
	if err := f.register(ctx, config.CleanupCreatedRoles); err != nil {
		return err
	}
	owner := ""
	if f.role != "" {
		role := pgx.Identifier{f.role}.Sanitize()
		// CREATE ROLE does not support protocol parameters. pgx's simple
		// protocol binds the password as a safely escaped SQL literal.
		_, err := f.admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN SUPERUSER PASSWORD $1", pgx.QueryExecModeSimpleProtocol, config.Password)
		if err != nil {
			return externalError(ctx, "create fixture login", err)
		}
		f.roleID, err = f.createdID(ctx, lookupRole, f.role, config.CleanupTimeout)
		if err != nil {
			return err
		}
		owner = " OWNER " + role
	}
	if _, err := f.admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{f.database}.Sanitize()+owner); err != nil {
		return externalError(ctx, "create fixture database", err)
	}
	id, err := f.createdID(ctx, lookupDatabase, f.database, config.CleanupTimeout)
	if err != nil {
		return err
	}
	f.databaseID = id
	target, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return externalError(ctx, "connect fixture database", err)
	}
	return externalError(ctx, "close fixture probe", target.Close(ctx))
}

const (
	lookupDatabase = `SELECT oid FROM pg_catalog.pg_database WHERE datname=$1`
	lookupRole     = `SELECT oid FROM pg_catalog.pg_roles WHERE rolname=$1`
)

func (f *externalFixture) objectID(ctx context.Context, query, name string) (uint32, error) {
	var oid uint32
	err := f.admin.QueryRow(ctx, query, name).Scan(&oid)
	return oid, externalError(ctx, "identify fixture object", err)
}

// A successful CREATE transfers ownership. Caller cancellation must not close
// the session before we have recorded the identifier needed for cleanup.
func (f *externalFixture) createdID(parent context.Context, query, name string, timeout time.Duration) (uint32, error) {
	ctx, cancel := cleanupContext(parent, timeout)
	defer cancel()
	return f.objectID(ctx, query, name)
}

func (f *externalFixture) drop(ctx context.Context, query, name string, owned uint32, statement string) error {
	if owned == 0 {
		return nil
	}
	id, err := f.objectID(ctx, query, name)
	if err != nil {
		return err
	}
	if id != owned {
		return errors.New("postgrestest: refusing to drop a replacement object")
	}
	_, err = f.admin.Exec(ctx, statement)
	return externalError(ctx, "drop fixture object", err)
}

func (f *externalFixture) shutdown(ctx context.Context) error {
	// Cancellation during startup can close the pgx session after the role
	// was created. Cleanup must not inherit that broken session.
	if f.admin.IsClosed() && f.batch != nil {
		replacement, err := connectAdmin(ctx, f.admin.Config())
		if err != nil {
			return errors.Join(err, f.release(ctx))
		}
		identity, err := clusterID(ctx, replacement)
		if err != nil || identity != f.batch.server {
			_ = replacement.Close(ctx)
			return errors.Join(errors.New("postgrestest: cannot verify original fixture cluster"), f.release(ctx))
		}
		f.admin = replacement
	}
	defer f.admin.Close(ctx)
	databaseErr := f.drop(ctx, lookupDatabase, f.database, f.databaseID, "DROP DATABASE "+pgx.Identifier{f.database}.Sanitize()+" WITH (FORCE)")
	roleErr := f.drop(ctx, lookupRole, f.role, f.roleID, "DROP ROLE "+pgx.Identifier{f.role}.Sanitize())
	return errors.Join(databaseErr, roleErr, f.release(ctx))
}
