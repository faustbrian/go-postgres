//go:build integration

package postgrestest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Use a single private server for the suite. A local disposable PostgreSQL
// URL exercises the container-free path, including the readiness check.
func TestExternalFixtures(t *testing.T) {
	if strings.TrimSpace(os.Getenv(externalEnv)) == "" {
		server, err := Open(t.Context(), Config{})
		if err != nil {
			t.Fatal(err)
		}
		releaseFixture(t, server)
		t.Setenv(externalEnv, server.DSN())
	}
	t.Run("GeneratedDatabases", externalGeneratedDatabases)
	t.Run("ExactNamesAndWaitCancellation", externalExactNamesAndWaitCancellation)
	t.Run("CollisionNeverAdoptsExistingObjects", externalCollisionNeverAdoptsExistingObjects)
	t.Run("CleanupWaitsForOpeningFixture", externalCleanupWaitsForOpeningFixture)
	t.Run("SetupFailureCleanup", externalSetupFailureCleanup)
	t.Run("RefusesReservedLogin", externalRefusesReservedLogin)
	t.Run("ClusterSweepKeepsRenamedBaseline", externalClusterSweepKeepsRenamedBaseline)
	t.Run("SameNamedReplacementSurvives", externalSameNamedReplacementSurvives)
	t.Run("RestrictedServiceLogin", externalRestrictedServiceLogin)
	t.Run("CanceledDuringCreate", externalCanceledDuringCreate)
	t.Run("LostCreateAcknowledgement", externalLostCreateAcknowledgement)
	t.Run("ShutdownReleasesNameAfterDropFailure", externalShutdownReleasesNameAfterDropFailure)
}

func fixtureConn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("fixture connection refused")
	}
	t.Cleanup(func() {
		ctx, cancel := cleanupContext(t.Context(), defaultCleanupTimeout)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return conn
}

func openFixture(t *testing.T, config ExternalConfig) *Database {
	t.Helper()
	d, err := OpenExternal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	releaseFixture(t, d)
	if d.Container() != nil {
		t.Fatal("external fixture started a container")
	}
	return d
}

func releaseFixture(t *testing.T, d *Database) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := cleanupContext(t.Context(), defaultCleanupTimeout)
		defer cancel()
		if err := d.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
}

func execFixture(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	ctx, cancel := cleanupContext(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func assertResources(t *testing.T, conn *pgx.Conn, config Config, db, role bool) {
	t.Helper()
	var actualDB, actualRole bool
	err := conn.QueryRow(t.Context(), `select exists(select from pg_database where datname=$1),exists(select from pg_roles where rolname=$2)`, config.Database, config.Username).Scan(&actualDB, &actualRole)
	if err != nil || actualDB != db || actualRole != role {
		t.Fatalf("database present %t, role present %t; want %t, %t: %v", actualDB, actualRole, db, role, err)
	}
}

func exactFixture(name string) ExternalConfig {
	return ExternalConfig{DSNEnv: externalEnv, Config: Config{Database: name, Username: name + "_owner", Password: "a'\\:@/?"}, ExactNames: true, CleanupCreatedRoles: true}
}

func externalGeneratedDatabases(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := ExternalConfig{DSNEnv: externalEnv, Config: Config{Database: strings.Repeat("é", 41), Username: "unused"}}
	d := openFixture(t, cfg)
	second := openFixture(t, cfg)
	got, err := pgx.ParseConfig(d.DSN())
	if err != nil || got.User != admin.Config().User || !strings.HasPrefix(got.Database, strings.Repeat("é", 20)) || len(got.Database) > 63 || d.DSN() == second.DSN() {
		t.Fatal("expected unique, bounded fixture names under the existing login")
	}
	c := fixtureConn(t, d.DSN())
	execFixture(t, c, "CREATE ROLE unswept")
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE unswept") })
	if err = d.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, Config{Database: got.Database, Username: "unswept"}, false, true)
	if err = c.Ping(t.Context()); err == nil {
		t.Fatal("fixture still accessible through an open connection")
	}
	if err = fixtureConn(t, second.DSN()).Ping(t.Context()); err != nil {
		t.Fatal("shutdown interrupted unrelated fixture")
	}
}

func externalExactNamesAndWaitCancellation(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture(`quoted"db`)
	setupCalls := 0
	cfg.Setup = func(ctx context.Context, dsn string) error {
		setupCalls++
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return errors.New("login failed")
		}
		defer conn.Close(ctx)
		var matches bool
		err = conn.QueryRow(ctx, `SELECT current_database()=$1 AND current_user=$2 AND (SELECT rolsuper FROM pg_roles WHERE rolname=current_user)`, cfg.Database, cfg.Username).Scan(&matches)
		if err != nil || !matches {
			return errors.New("wrong database or login")
		}
		return nil
	}
	d := openFixture(t, cfg)
	for _, change := range []func(*ExternalConfig){func(c *ExternalConfig) { c.Database = "other" }, func(c *ExternalConfig) { c.Username = "other" }} {
		other := cfg
		change(&other)
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		_, err := OpenExternal(ctx, other)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("competing Open: %v", err)
		}
	}
	if setupCalls != 1 {
		t.Fatalf("setup ran %d times", setupCalls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = d.Shutdown(ctx)
	if err := d.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, cfg.Config, false, false)
	openFixture(t, cfg)
}

func externalCollisionNeverAdoptsExistingObjects(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("collision")
	execFixture(t, admin, "CREATE DATABASE collision")
	t.Cleanup(func() { execFixture(t, admin, "DROP DATABASE collision") })
	_, err := OpenExternal(t.Context(), cfg)
	if err == nil {
		t.Fatal("accepted a pre-existing database")
	}
	assertResources(t, admin, cfg.Config, true, false)
	execFixture(t, admin, "CREATE ROLE collision_owner")
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE collision_owner") })
	cfg.Database = "other"
	_, err = OpenExternal(t.Context(), cfg)
	if err == nil {
		t.Fatal("accepted an existing role")
	}
	assertResources(t, admin, cfg.Config, false, true)
}

func externalCleanupWaitsForOpeningFixture(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	execFixture(t, admin, "CREATE ROLE baseline")
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE baseline") })
	first := openFixture(t, exactFixture("first"))
	// Block CREATE DATABASE after CREATE ROLE, before the second Open can
	// return. A late registration lets first.Shutdown sweep the new login.
	supervisor, err := pgx.ParseConfig(os.Getenv(externalEnv))
	if err != nil {
		t.Fatal("invalid cluster URL")
	}
	supervisor.Database = "template1"
	block, err := pgx.ConnectConfig(t.Context(), supervisor)
	if err != nil {
		t.Fatal("cannot hold template1 open")
	}
	defer block.Close(t.Context())
	cfg := exactFixture("second")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type result struct {
		db  *Database
		err error
	}
	opened := make(chan result, 1)
	go func() { d, err := OpenExternal(ctx, cfg); opened <- result{d, err} }()
	for {
		var exists bool
		if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", cfg.Username).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := first.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, cfg.Config, false, true)
	if err := block.Close(ctx); err != nil {
		t.Fatal("release template1")
	}
	next := <-opened
	if next.err != nil {
		t.Fatal(next.err)
	}
	releaseFixture(t, next.db)
	conn := fixtureConn(t, next.db.DSN())
	execFixture(t, conn, "CREATE ROLE ephemeral")
	generated := openFixture(t, ExternalConfig{DSNEnv: externalEnv})
	if err := next.db.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, cfg.Config, false, false)
	assertResources(t, admin, Config{Database: cfg.Database, Username: "ephemeral"}, false, true)
	if err := generated.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, Config{Database: cfg.Database, Username: "ephemeral"}, false, false)
	assertResources(t, admin, Config{Database: cfg.Database, Username: "baseline"}, false, true)
}

func externalSetupFailureCleanup(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	for _, kind := range []string{"error", "panic", "goexit"} {
		t.Run(kind, func(t *testing.T) {
			cfg := exactFixture("failed_setup")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cause := errors.New("setup error")
			cfg.Setup = func(_ context.Context, dsn string) error {
				cancel()
				switch kind {
				case "panic":
					panic(cause)
				case "goexit":
					runtime.Goexit()
				}
				return fmt.Errorf("%s: %w", dsn, cause)
			}
			done := make(chan struct{})
			var err error
			var recovered any
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				_, err = OpenExternal(ctx, cfg)
			}()
			<-done
			if err != nil && (strings.Contains(err.Error(), "postgres:") || strings.Contains(err.Error(), cfg.Password) || strings.Contains(err.Error(), url.UserPassword(cfg.Username, cfg.Password).String())) {
				t.Error("exposed secret setup data")
			}
			if kind == "error" && !errors.Is(err, cause) || kind == "panic" && recovered != cause || kind == "goexit" && (err != nil || recovered != nil) {
				t.Fatalf("setup termination: %v, %v", err, recovered)
			}
			assertResources(t, admin, cfg.Config, false, false)
		})
	}
}

func externalRefusesReservedLogin(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("unreachable")
	cfg.Username = "pg_reserved_fixture"
	_, err := OpenExternal(t.Context(), cfg)
	if err == nil || strings.Contains(err.Error(), cfg.Password) {
		t.Fatal("expected redacted CREATE ROLE rejection")
	}
	assertResources(t, admin, cfg.Config, false, false)
}

func externalClusterSweepKeepsRenamedBaseline(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	execFixture(t, admin, "CREATE ROLE original_name")
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE IF EXISTS renamed_baseline") })
	d := openFixture(t, exactFixture("rename_fixture"))
	execFixture(t, admin, "ALTER ROLE original_name RENAME TO renamed_baseline")
	if err := d.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, Config{Database: "rename_fixture", Username: "renamed_baseline"}, false, true)
}

func externalSameNamedReplacementSurvives(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("replacement")
	cfg.CleanupCreatedRoles = false
	d, err := OpenExternal(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, admin, "DROP DATABASE replacement;")
	execFixture(t, admin, "DROP ROLE replacement_owner")
	execFixture(t, admin, "CREATE DATABASE replacement")
	t.Cleanup(func() { execFixture(t, admin, "DROP DATABASE IF EXISTS replacement") })
	execFixture(t, admin, "CREATE ROLE replacement_owner")
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE IF EXISTS replacement_owner") })
	if err = d.Shutdown(t.Context()); err == nil {
		t.Error("expected object identity mismatch")
	}
	assertResources(t, admin, cfg.Config, true, true)
}

func externalRestrictedServiceLogin(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	password := rand.Text()
	if _, err := admin.Exec(t.Context(), "CREATE ROLE fixture_creator LOGIN CREATEDB PASSWORD $1", pgx.QueryExecModeSimpleProtocol, password); err != nil {
		t.Fatal("cannot create service login")
	}
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE fixture_creator") })
	parsed, err := url.Parse(os.Getenv(externalEnv))
	if err != nil {
		t.Fatal("invalid cluster URL")
	}
	parsed.User = url.UserPassword("fixture_creator", password)
	t.Setenv(externalEnv, parsed.String())
	d := openFixture(t, ExternalConfig{DSNEnv: externalEnv})
	if err := d.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func externalCanceledDuringCreate(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("aborted")
	cfg.CleanupCreatedRoles = false
	// Hold pg_database so that context expiry occurs between the creation
	// of the login and completion of the database statement.
	execFixture(t, admin, "BEGIN; LOCK TABLE pg_database IN SHARE MODE")
	t.Cleanup(func() { execFixture(t, admin, "ROLLBACK") })
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	_, err := OpenExternal(ctx, cfg)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	execFixture(t, admin, "ROLLBACK")
	assertResources(t, admin, cfg.Config, false, false)
}

// Commit the DDL before blocking the remaining response on a lock. A
// canceled command is not evidence that the reserved role was never created.
func externalLostCreateAcknowledgement(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("lost_ack")
	f := &externalFixture{
		admin: fixtureConn(t, os.Getenv(externalEnv)), database: cfg.Database, role: cfg.Username,
	}
	if err := f.register(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { execFixture(t, admin, "DROP ROLE IF EXISTS lost_ack_owner") })

	execFixture(t, admin, "SELECT pg_advisory_lock(867541)")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	created := make(chan error, 1)
	go func() {
		const ddl = "BEGIN; CREATE ROLE lost_ack_owner NOLOGIN; COMMIT; SELECT pg_advisory_lock(867541)"
		var err error
		f.roleID, err = f.createObject(ctx, lookupRole, f.role, &f.creatingRole, ddl, cfg.CleanupTimeout)
		created <- err
	}()

	for {
		var exists bool
		if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", f.role).Scan(&exists); err != nil {
			t.Fatal("server did not commit the reserved login")
		}
		if exists {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-created; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted CREATE: %v", err)
	}
	if err := f.shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertResources(t, admin, cfg.Config, false, false)
}

func externalShutdownReleasesNameAfterDropFailure(t *testing.T) {
	admin := fixtureConn(t, os.Getenv(externalEnv))
	cfg := exactFixture("busy_login")
	cfg.CleanupCreatedRoles = false
	d, err := OpenExternal(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, admin, "CREATE SCHEMA other_fixture AUTHORIZATION busy_login_owner")
	t.Cleanup(func() { execFixture(t, admin, "DROP SCHEMA IF EXISTS other_fixture") })
	first := d.Shutdown(t.Context())
	if first == nil || !strings.Contains(first.Error(), "2BP01") {
		t.Fatal("expected role dependency to fail cleanup")
	}
	if second := d.Shutdown(t.Context()); !errors.Is(second, first) {
		t.Fatal("shutdown changed the shared result")
	}
	assertResources(t, admin, cfg.Config, false, true)
	execFixture(t, admin, "DROP SCHEMA other_fixture")
	execFixture(t, admin, "DROP ROLE busy_login_owner")
	openFixture(t, cfg)
}
