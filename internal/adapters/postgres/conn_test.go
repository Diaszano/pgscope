package postgres_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
)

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
	if len(cfg.RuntimeParams) != 2 || cfg.RuntimeParams["application_name"] != "x" || cfg.RuntimeParams["search_path"] != "s" {
		t.Errorf("RuntimeParams = %v, want only application_name and search_path", cfg.RuntimeParams)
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
		"ssl_min_protocol_version", "ssl_max_protocol_version",
		"oauth_issuer", "oauth_client_id", "oauth_client_secret", "oauth_scope",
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
			if !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error %q must name %s and hide the password", err, key)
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
