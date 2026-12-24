package postgres_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
)

// TestMain clears the developer's PG* variables: pgx merges them into every parse.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "PG") {
			os.Unsetenv(name) //nolint:errcheck // cannot fail for a name taken from the environment
		}
	}
	os.Exit(m.Run())
}

const invalidMessage = "DATABASE_URI is not a valid PostgreSQL connection URI"

func TestParseURIReadsDatabaseAndPort(t *testing.T) {
	cases := []struct {
		uri      string
		database string
		port     uint16
	}{
		{"postgresql://u:p@h:5433/app?sslmode=disable", "app", 5433},
		{"host=h dbname=app user=u sslmode=disable", "app", 5432},
		{"postgresql://u:p@h:5432?sslmode=disable", "", 5432},
	}
	for _, c := range cases {
		cfg, err := postgres.ParseURI(c.uri)
		if err != nil {
			t.Fatalf("ParseURI(%q): %v", c.uri, err)
		}
		if got := postgres.DatabaseName(cfg); got != c.database {
			t.Errorf("DatabaseName(%q) = %q, want %q", c.uri, got, c.database)
		}
		if cfg.Port != c.port {
			t.Errorf("Port(%q) = %d, want %d", c.uri, cfg.Port, c.port)
		}
	}
}

func TestParseURIDropsLibpqOnlyOptions(t *testing.T) {
	uri := "postgresql://u:p@h/app?sslmode=disable&application_name=x&search_path=s" +
		"&keepalives=1&keepalives_idle=30&keepalives_interval=5&keepalives_count=3&tcp_user_timeout=100" +
		"&gssencmode=disable&gsslib=gssapi&gssdelegation=0&sslcompression=0&load_balance_hosts=disable&fallback_application_name=y"
	cfg, err := postgres.ParseURI(uri)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.RuntimeParams) != 3 || cfg.RuntimeParams["application_name"] != "x" || cfg.RuntimeParams["search_path"] != "s" {
		t.Errorf("RuntimeParams = %v, want only application_name, search_path and client_encoding", cfg.RuntimeParams)
	}
}

func TestParseURIKeepsChannelBinding(t *testing.T) {
	cfg, err := postgres.ParseURI("postgresql://u:p@h/app?channel_binding=require")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ChannelBinding != "require" {
		t.Errorf("ChannelBinding = %q, want require", cfg.ChannelBinding)
	}
}

func TestParseURIRefusesOptionsItCannotHonour(t *testing.T) {
	for _, key := range []string{
		"sslcrl", "sslcrldir", "requirepeer", "hostaddr", "requiressl",
		"oauth_issuer", "oauth_client_id", "oauth_client_secret", "oauth_scope",
		"sslkeylogfile", "scram_client_key", "scram_server_key", "ssl_max_protocol_version",
	} {
		for _, uri := range []string{
			"postgresql://u:s3cret@h/app?" + key + "=1",
			"host=h password=s3cret " + key + "=1",
		} {
			_, err := postgres.ParseURI(uri)
			if err == nil {
				t.Errorf("%s accepted in %q", key, uri)
				continue
			}
			if want := "connection option " + key + " is not supported"; err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
		}
	}
}

func TestParseURIFailureIsFixedAndHidesPassword(t *testing.T) {
	for _, uri := range []string{
		"postgresql://u:s3cret@h:bad/app",
		"postgresql://u:s3cret@h/app?sslmode=bogus",
		"host=h password=s3cret port=bad",
		"garbage",
		"",
		"   ",
	} {
		cfg, err := postgres.ParseURI(uri)
		if err == nil || cfg != nil {
			t.Errorf("ParseURI(%q) = %v, %v; want failure", uri, cfg, err)
			continue
		}
		if err.Error() != invalidMessage {
			t.Errorf("ParseURI(%q) error = %q", uri, err)
		}
		if errors.Unwrap(err) != nil {
			t.Errorf("ParseURI(%q) error unwraps to %v", uri, errors.Unwrap(err))
		}
		var as interface{ Unwrap() error }
		if errors.As(err, &as) {
			t.Errorf("ParseURI(%q) error exposes Unwrap", uri)
		}
		for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
			if strings.Contains(fmt.Sprintf(f, err), "s3cret") {
				t.Errorf("ParseURI(%q) leaks the password through %s", uri, f)
			}
		}
	}
}

func TestParseURIRejectsMalformedURIsPgxReadsAsKeywords(t *testing.T) {
	for _, uri := range []string{
		"Postgresql://u:s3cret@h/app?sslmode=disable",
		"mysql://u:s3cret@h/app?sslmode=disable",
		"postgresql:/u:s3cret@h/app?sslmode=disable",
		"jdbc:postgresql://h/app?user=u&password=s3cret",
		"'postgresql://u:s3cret@h/app?sslmode=disable'",
		`"postgresql://u:s3cret@h/app?sslmode=disable"`,
		" postgresql://u:s3cret@h/app?sslmode=disable",
	} {
		cfg, err := postgres.ParseURI(uri)
		if err == nil || cfg != nil || err.Error() != invalidMessage {
			t.Errorf("ParseURI(%q) = %v, %v; want the fixed message", uri, cfg, err)
		}
	}
}

func TestParseURIKeepsServerSettingNames(t *testing.T) {
	cfg, err := postgres.ParseURI("host=h pgscope.mode=x _a$b=1 sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeParams["pgscope.mode"] != "x" || cfg.RuntimeParams["_a$b"] != "1" {
		t.Errorf("RuntimeParams = %v", cfg.RuntimeParams)
	}
}

func TestParseURIGSSEncryptionOnlyDisableAndPreferAreDropped(t *testing.T) {
	for _, uri := range []string{
		"host=h gssencmode=disable", "host=h gssencmode=prefer",
		"postgresql://h/app?gssencmode=prefer&gssencmode=disable",
		"postgresql://h/app?gssencmode=require&gssencmode=disable",
	} {
		cfg, err := postgres.ParseURI(uri)
		if err != nil {
			t.Fatalf("ParseURI(%q): %v", uri, err)
		}
		if _, ok := cfg.RuntimeParams["gssencmode"]; ok {
			t.Errorf("gssencmode kept for %q", uri)
		}
	}
	for _, uri := range []string{
		"host=h gssencmode=require",
		"postgresql://h/app?gssencmode=require",
		"postgresql://h/app?gssencmode=disable&gssencmode=require",
		"postgresql://h/app?gssencmode=bogus",
	} {
		if _, err := postgres.ParseURI(uri); err == nil || err.Error() != "connection option gssencmode is not supported" {
			t.Errorf("ParseURI(%q) error = %v", uri, err)
		}
	}
}

func TestParseURIAcceptsLibpqDefaultTLSMinVersion(t *testing.T) {
	cfg, err := postgres.ParseURI("postgresql://h/app?ssl_min_protocol_version=TLSv1.2")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.RuntimeParams["ssl_min_protocol_version"]; ok {
		t.Error("ssl_min_protocol_version kept")
	}
	if _, err := postgres.ParseURI("postgresql://h/app?ssl_min_protocol_version=TLSv1.3"); err == nil {
		t.Error("TLSv1.3 accepted")
	}
}

func TestParseURIRefusesEnvironmentOptions(t *testing.T) {
	for _, c := range []struct{ env, value string }{
		{"PGGSSENCMODE", "require"},
		{"PGHOSTADDR", "10.0.0.1"},
		{"PGSSLCRL", "/x"},
		{"PGSSLCRLDIR", "/x"},
		{"PGREQUIREPEER", "postgres"},
		{"PGSSLMINPROTOCOLVERSION", "TLSv1.3"},
		{"PGSSLMAXPROTOCOLVERSION", "TLSv1.3"},
		{"PGREQUIRESSL", "1"},
	} {
		t.Run(c.env, func(t *testing.T) {
			t.Setenv(c.env, c.value)
			_, err := postgres.ParseURI("host=h")
			if want := "connection option " + c.env + " is not supported"; err == nil || err.Error() != want {
				t.Errorf("error = %v, want %q", err, want)
			}
		})
	}
}

func TestParseURIAcceptsHarmlessOrEmptyEnvironmentOptions(t *testing.T) {
	for _, c := range []struct{ env, value string }{
		{"PGGSSENCMODE", "disable"},
		{"PGGSSENCMODE", "prefer"},
		{"PGSSLMINPROTOCOLVERSION", "TLSv1.2"},
		{"PGGSSENCMODE", ""},
		{"PGHOSTADDR", ""},
		{"PGSSLCRL", ""},
		{"PGREQUIRESSL", ""},
	} {
		t.Setenv(c.env, c.value)
		if _, err := postgres.ParseURI("host=h"); err != nil {
			t.Errorf("%s=%q: %v", c.env, c.value, err)
		}
	}
}

func TestDatabaseNameIncludesPGDATABASE(t *testing.T) {
	t.Setenv("PGDATABASE", "envdb")
	cfg, err := postgres.ParseURI("host=h")
	if err != nil {
		t.Fatal(err)
	}
	if got := postgres.DatabaseName(cfg); got != "envdb" {
		t.Errorf("DatabaseName = %q, want envdb", got)
	}
}

func TestParseURIRejectsAConnectionStringInPGDATABASE(t *testing.T) {
	for _, pasted := range []string{"host=h2 password=s3cret dbname=x", "password = s3cret", "postgresql://u:s3cret@h2/x"} {
		t.Setenv("PGDATABASE", pasted)
		if _, err := postgres.ParseURI("postgresql://u@h"); err == nil || err.Error() != invalidMessage {
			t.Errorf("PGDATABASE=%q: error = %v, want the fixed message", pasted, err)
		}
	}
}

func TestParseURIRejectsCredentialsThatLandInAnotherField(t *testing.T) {
	for _, uri := range []string{
		"DATABASE_URI=postgresql://u:s3cret@h/app?sslmode=disable",
		"url=postgresql://u:s3cret@h/app?sslmode=disable",
		"DATABASE_URI=postgresql://u:s3cret@h/app",
		"url=postgresql://u:s3cret@h/app",
		"postgresql:///u:s3cret@h/app",
		"postgresql://postgresql://u:s3cret@h/app",
		"dbname=postgresql://u:s3cret@h/app",
		"user=postgresql://u:s3cret@h/app",
		"host=postgresql://u:s3cret@h/app",
		"postgresql://u:s3@cret@h/app",
		"postgresql://u:123/cret@h/app",
		"postgres://u:s3cret@h1,u:s3cret@h2/app",
		"postgresql://h/app?host=postgresql://u:s3cret@h2/x",
	} {
		cfg, err := postgres.ParseURI(uri)
		if err == nil || cfg != nil || err.Error() != invalidMessage {
			t.Errorf("ParseURI(%q) = %v, %v; want the fixed message", uri, cfg, err)
		}
	}
}

func TestParseURIKeepsLegitimateAtSignsAndSlashes(t *testing.T) {
	cases := []struct {
		uri, user, password, database string
	}{
		{"postgresql://u:s3%40cret@h/app", "u", "s3@cret", "app"},
		{"postgresql://u:p@h/a%40b", "u", "p", "a@b"},
		{"postgresql:///app?host=/tmp", "", "", "app"},
		{"postgresql://u:p@h1:5432,h2:5433/app", "u", "p", "app"},
		{"postgresql://u:p@h/app?application_name=https://example.com", "u", "p", "app"},
	}
	for _, c := range cases {
		cfg, err := postgres.ParseURI(c.uri)
		if err != nil {
			t.Errorf("ParseURI(%q): %v", c.uri, err)
			continue
		}
		if c.user != "" && (cfg.User != c.user || cfg.Password != c.password) {
			t.Errorf("ParseURI(%q) user/password = %q/%q", c.uri, cfg.User, cfg.Password)
		}
		if cfg.Database != c.database {
			t.Errorf("ParseURI(%q) database = %q, want %q", c.uri, cfg.Database, c.database)
		}
	}
}

func TestParseURIAlwaysAsksForUTF8(t *testing.T) {
	for _, uri := range []string{
		"postgresql://u:p@h/app?sslmode=disable",
		"postgresql://u:p@h/app?sslmode=disable&client_encoding=latin1",
		"host=h dbname=app user=u sslmode=disable client_encoding=LATIN1",
	} {
		cfg, err := postgres.ParseURI(uri)
		if err != nil {
			t.Fatalf("ParseURI(%q): %v", uri, err)
		}
		if got := cfg.RuntimeParams["client_encoding"]; got != "UTF8" {
			t.Errorf("ParseURI(%q) client_encoding = %q", uri, got)
		}
	}
	t.Setenv("PGCLIENTENCODING", "latin1")
	cfg, err := postgres.ParseURI("postgresql://u:p@h/app?sslmode=disable")
	if err != nil || cfg.RuntimeParams["client_encoding"] != "UTF8" {
		t.Errorf("with PGCLIENTENCODING: %v, %v", cfg, err)
	}
}
