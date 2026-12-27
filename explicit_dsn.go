package postgres

import (
	"net/url"
	"strings"
)

// ValidateExplicitDSN checks that a trusted PostgreSQL URL or keyword string
// names a host, database, user and nonempty password itself. It rejects
// repeated identity fields, service indirection and inputs exceeding
// DefaultMaximumDSNBytes. The error never contains the string or any option.
//
// This is an admission check, not a connection parser or a sandbox. It does
// not read ambient settings or files. PrepareConfig with ResolveNativeDSN
// still owns native resolution, including TLS, timeouts and other defaults.
func ValidateExplicitDSN(dsn string) error {
	if len(dsn) > DefaultMaximumDSNBytes || strings.ContainsRune(dsn, 0) || !explicitIdentity(dsn) {
		return configError("dsn", "require an explicit host, database, user and password")
	}
	return nil
}

func explicitIdentity(dsn string) bool {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return explicitURL(dsn)
	}

	// Count declarations rather than extracting secret values. The native
	// resolver remains the only owner of option values and connection defaults.
	present := map[string]bool{"user": false, "password": false, "host": false, "database": false}
	for dsn = strings.TrimLeft(dsn, keywordSpace); dsn != ""; {
		key, rest, ok := strings.Cut(dsn, "=")
		key = strings.TrimRight(key, keywordSpace)
		if !ok || key == "" || strings.ContainsAny(key, keywordSpace) {
			return false
		}
		value, tail, ok := keywordToken(strings.TrimLeft(rest, keywordSpace))
		if !ok {
			return false
		}
		dsn = strings.TrimLeft(tail, keywordSpace)
		switch key {
		case "dbname":
			key = "database"
		case "service", "servicefile", "hostaddr":
			return false
		}
		if seen, required := present[key]; required {
			if seen || value == "" || key == "host" && !explicitEndpoints(value, false) {
				return false
			}
			present[key] = true
		}
	}
	return present["host"] && present["database"] && present["user"] && present["password"]
}

const keywordSpace = " \t\r\n\v\f"

// Keep values opaque. An escape quotes the next byte, including whitespace;
// matching an option name inside a quoted value would admit ambient credentials.
func keywordToken(input string) (value, tail string, ok bool) {
	quoted := strings.HasPrefix(input, "'")
	if quoted {
		input = input[1:]
	}
	for i := 0; i < len(input); i++ {
		switch {
		case input[i] == '\\':
			i++
			if i == len(input) {
				return "", "", false
			}
		case quoted && input[i] == '\'':
			return input[:i], input[i+1:], true
		case !quoted && strings.IndexByte(keywordSpace, input[i]) >= 0:
			return input[:i], input[i:], true
		}
	}
	return input, "", !quoted
}

// pgx fills an empty member of a host list using its implicit local host.
func explicitEndpoints(hosts string, withPorts bool) bool {
	for host := range strings.SplitSeq(hosts, ",") {
		if withPorts {
			host = (&url.URL{Host: host}).Hostname()
		}
		if strings.TrimSpace(host) == "" || strings.ContainsRune(host, '\\') {
			return false
		}
	}
	return true
}

func explicitURL(dsn string) bool {
	// pgx trims literal spaces in raw query names. net/url does not.
	// Require percent encoding rather than disagree on an option's name.
	if strings.Count(dsn, "@") != 1 || strings.ContainsAny(dsn, " #") {
		return false
	}
	location, err := url.Parse(dsn)
	if err != nil || !explicitEndpoints(location.Host, true) ||
		location.User.Username() == "" || len(location.Path) < 2 {
		return false
	}
	// pgx removes IPv6 brackets before splitting decoded hosts. A comma
	// inside a zone could otherwise leave a local fallback after admission.
	if strings.ContainsAny(location.Host, "[]") && strings.Contains(location.Host, ",") {
		return false
	}
	password, _ := location.User.Password()
	if password == "" || strings.ContainsRune(location.Path, 0) || strings.ContainsRune(password, 0) || strings.ContainsRune(location.User.Username(), 0) {
		return false
	}
	options, err := url.ParseQuery(location.RawQuery)
	if err != nil {
		return false
	}
	for _, key := range []string{"user", "password", "host", "dbname", "database", "service", "servicefile", "hostaddr"} {
		if options.Has(key) {
			return false
		}
	}
	return true
}
