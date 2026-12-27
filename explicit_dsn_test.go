package postgres

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitDSNAdmissionAgreesWithNativeIdentity(t *testing.T) {
	t.Parallel()
	for name, dsn := range map[string]string{
		"url":       "postgresql://source:example%40value@localhost:5433/catalogue?sslmode=disable",
		"keyword":   "host=localhost port=5433 dbname=catalogue user=source password=example@value sslmode=disable",
		"quoted":    "password='example@value' user = source host=localhost dbname='catalogue' sslmode=disable port=5433",
		"backslash": "database=catalogue user=source host=localhost port=5433 sslmode=disable password=example\\@value",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateExplicitDSN(dsn); err != nil {
				t.Fatalf("explicit identity refused: %v", err)
			}
			pool, err := PrepareConfig(t.Context(), NativeConfig(dsn))
			if err != nil {
				t.Fatal(err)
			}
			target := pool.ConnConfig
			if target.Host != "localhost" || target.Port != 5433 || target.User != "source" || target.Database != "catalogue" || target.Password != "example@value" {
				t.Fatal("native source identity drift")
			}
		})
	}
}

func TestExplicitDSNDoesNotInheritCredentials(t *testing.T) {
	for key, value := range map[string]string{"PGHOST": "127.0.0.1", "PGDATABASE": "ambient", "PGUSER": "ambient", "PGPASSWORD": "ambient"} {
		t.Setenv(key, value)
	}
	const options = "sslmode=disable"
	const omitted = "host=localhost dbname=catalogue user=source " + options
	cfg, err := ResolveNativeDSN(t.Context(), omitted)
	if err != nil || cfg.ConnConfig.Password != "ambient" {
		t.Fatal("fixture did not exercise ambient native resolution")
	}
	for _, dsn := range []string{
		"postgresql://source@localhost/catalogue?sslmode=disable", omitted,
		"host=localhost dbname=catalogue user=source password=''",
		"host=localhost dbname=catalogue user=source application_name='x password=embedded'",
		"host=localhost dbname=catalogue user=source application_name=x\\ password=embedded",
		"host=localhost dbname=catalogue user=source password=sample password=''",
		"postgres://source:example@localhost/catalogue?user=",
	} {
		var refusal *ConfigError
		if err := ValidateExplicitDSN(dsn); !errors.As(err, &refusal) || refusal.Field != "dsn" || strings.Contains(err.Error(), "embedded") {
			t.Fatal("identity was inherited or the rejection leaked input")
		}
	}
}

func TestExplicitDSNRejectsAmbiguousAndPartialIdentities(t *testing.T) {
	t.Parallel()
	const full = "host=localhost user=source dbname=catalogue password=example"
	for name, dsn := range map[string]string{
		"empty":                   "",
		"only whitespace":         " \t\n",
		"byte budget":             full + " application_name=" + strings.Repeat("x", DefaultMaximumDSNBytes),
		"NUL":                     full + "\x00sslmode=disable",
		"bad host":                "host='' user=source password=example dbname=catalogue",
		"blank db":                "host=localhost database='' user=source password=example",
		"absent database":         "host=localhost user=source password=example",
		"blank login":             "host=localhost dbname=catalogue user='' password=example",
		"invalid key":             "=test " + full,
		"tail without equals":     full + " trailing",
		"missing separator":       "missing key=value " + full,
		"quoted boundary":         full + " options='unterminated",
		"truncated escape":        full + "\\",
		"quoted escape":           full + " application_name='unfinished\\",
		"service indirection":     full + " service=other",
		"service file":            full + " servicefile=/unavailable",
		"keyword database alias":  full + " database=alias",
		"role override":           full + " user=other",
		"URL missing host":        "postgres://source:example@/catalogue",
		"URL missing database":    "postgres://source:example@localhost/",
		"URL without user":        "postgres://localhost/catalogue",
		"URL empty password":      "postgres://source:@localhost/catalogue",
		"URL user escape":         "postgres://%zz:example@localhost/catalogue",
		"URL host ambiguity":      "postgres://source@x:example@localhost/catalogue",
		"URL query redirect":      "postgres://source:example@localhost/catalogue?%68ost=other",
		"URL database override":   "postgres://source:example@localhost/catalogue?dbname=other",
		"URL credential override": "postgres://source:example@localhost/catalogue?password=other",
		"URL service":             "postgres://source:example@localhost/catalogue?service=other",
		"URL invalid option":      "postgres://source:example@localhost/catalogue?bad=%xx",
		"URL fragment":            "postgres://source:example@localhost/catalogue#ambiguous",
		"URL encoded terminator":  "postgres://source:example%00@localhost/catalogue",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := ValidateExplicitDSN(dsn)
			var admission *ConfigError
			if !errors.As(err, &admission) || admission.Field != "dsn" || admission.Cause != nil ||
				strings.Contains(err.Error(), "example") {
				t.Fatal("missing or ambiguous identity was not rejected safely")
			}
		})
	}
}

func TestExplicitDSNIsAdmissionNotResolution(t *testing.T) {
	t.Parallel()
	dsn := "host=127.0.0.1 dbname=prototype user=source password='one quote\\' two' sslmode=verify-full sslrootcert=" + filepath.Join(t.TempDir(), "not-present.pem")
	if err := ValidateExplicitDSN(dsn); err != nil {
		t.Fatalf("credential admission consulted native files: %v", err)
	}
	if _, err := PrepareConfig(t.Context(), NativeConfig(dsn)); err == nil {
		t.Fatal("native configuration ignored inaccessible trust root")
	}
}

func TestExplicitDSNRequiresAnEndpointForEveryHost(t *testing.T) {
	t.Parallel()
	for name, dsn := range map[string]string{
		"missing host":              "user=source dbname=staging password=supplied host=,",
		"missing fallback":          "user=source dbname=staging password=supplied host=source.example,",
		"empty middle":              "user=source dbname=staging password=supplied host=source1.example,,source2.example",
		"quoted whitespace":         "user=source dbname=staging password=supplied host=' '",
		"missing primary with port": "postgres://source:supplied@:5432,source.example:5432/stage",
		"missing middle with port":  "postgres://source:supplied@primary:5432,:5432,other:5432/stage",
		"empty fallback in zone":    "postgres://source:supplied@[fe80::1%25z,]/stage?sslmode=disable",
		"host list in URI":          "postgres://source:supplied@source.example,/stage",
		"identity override":         "postgres://source:supplied@source.example/stage? password =",
		"service indirection":       "postgres://source:supplied@source.example/stage? service =other",
		"host address override":     "postgres://source:supplied@source.example/stage?hostaddr=198.51.100.1",
		"absent path":               "postgres://source:supplied@source.example/ ",
		"empty query host":          "postgres://source:supplied@source.example/stage?host=",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateExplicitDSN(dsn); err == nil {
				t.Fatal("accepted implicit session identity")
			}
		})
	}
}

func TestExplicitDSNEscapedHostFallback(t *testing.T) {
	t.Parallel()
	if err := ValidateExplicitDSN("user=source dbname=store password=example host=source.example,\\,target.example"); err == nil {
		t.Fatal("escaped separator creates an empty native fallback")
	}
}
