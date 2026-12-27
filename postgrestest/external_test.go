package postgrestest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const externalEnv = "POSTGRESTEST_DISPOSABLE_URL"

func TestExternalRefusesInvalidTargetsBeforeStartup(t *testing.T) {
	const secret = "private-marker"
	local := "postgres://user:" + secret + "@/db?host=" + t.TempDir() + "&"
	for _, value := range []string{
		"password=" + secret,
		"postgres://user:" + secret + "@%xz/",
		"postgres://user:" + secret + "@/",
		"postgres://user:" + secret + "@service/#fragment",
		local + "dbname=other",
		local + "user=other",
		local + "password=other",
		local + "role=other",
		local + "options=-crole%3Dother",
		local + "session_authorization=other",
	} {
		t.Setenv(externalEnv, value)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := openExternal(ctx, ExternalConfig{DSNEnv: externalEnv}, func(context.Context, Config) (startedDatabase, error) {
			t.Fatal("configured external server started a container")
			return startedDatabase{}, nil
		})
		cancel()
		if err == nil || !strings.Contains(err.Error(), externalEnv) || strings.Contains(err.Error(), secret) {
			t.Fatal("invalid external URL needs a credential-free configuration error naming the variable")
		}
	}
}

func TestExternalBlankEnvironmentKeepsContainer(t *testing.T) {
	t.Setenv(externalEnv, "  ")
	expected := errors.New("container starter selected")
	_, err := openExternal(t.Context(), ExternalConfig{DSNEnv: externalEnv}, func(context.Context, Config) (startedDatabase, error) {
		return startedDatabase{}, expected
	})
	if !errors.Is(err, expected) {
		t.Fatalf("missing starter error: %v", err)
	}
}

func TestExternalRejectsUnsafeIdentifiers(t *testing.T) {
	for _, bad := range []ExternalConfig{
		{Config: Config{Database: "truncated\x00tail"}},
		{Config: Config{Database: strings.Repeat("ø", 32)}, ExactNames: true},
		{Config: Config{Username: strings.Repeat("x", 64)}, ExactNames: true},
		{Config: Config{Username: "bad\x00name"}, ExactNames: true},
		{Config: Config{Password: "bad\x00password"}, ExactNames: true},
	} {
		if _, err := externalName(bad); err == nil {
			t.Error("accepted a value PostgreSQL could truncate")
		}
	}
}

func TestExternalReadinessHandlesDeadlineWithoutCredentials(t *testing.T) {
	const secret = "redaction-marker"
	t.Setenv(externalEnv, "postgres://user:"+secret+"@/postgres?host="+t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	_, err := OpenExternal(ctx, ExternalConfig{DSNEnv: externalEnv})
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), secret) {
		t.Fatal("expected secret-safe readiness deadline")
	}
}

func TestExternalConfigRejectsMultiServerURLs(t *testing.T) {
	for _, base := range []string{"postgres://user@one,two/db", "postgres://user@/db?host=one%2Ctwo"} {
		if _, err := externalURL(base, ExternalConfig{Config: withDefaults(Config{})}); err == nil {
			t.Error("allowed a fixture to connect to another service")
		}
	}
}

func TestExternalURLPreservesConnectionOptionsAndIdentity(t *testing.T) {
	const base = "postgres://admin:synthetic@service:5433/postgres?sslmode=disable&application_name=fixture"
	config := ExternalConfig{Config: Config{Database: "fixture", Username: "role", Password: "literal'\\:@/?"}, ExactNames: true}
	for _, exact := range []bool{false, true} {
		config.ExactNames = exact
		dsn, err := externalURL(base, config)
		if err != nil {
			t.Fatal(err)
		}
		target, err := pgx.ParseConfig(dsn)
		if err != nil || target.RuntimeParams["application_name"] != "fixture" || target.Port != 5433 || target.Database != config.Database {
			t.Fatal("external connection changed database or connection options")
		}
		if exact && (target.User != config.Username || target.Password != config.Password) {
			t.Fatal("exact fixture did not select its own login")
		}
		if !exact && target.User != "admin" {
			t.Fatal("unique fixture did not preserve the service login")
		}
	}
}
