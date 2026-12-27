package db

import (
	"context"
	"testing"
)

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://x"}
	cfg := ConfigFromEnv(func(k string) string { return env[k] })
	if cfg.URL != "postgres://x" {
		t.Fatalf("URL = %q, want postgres://x", cfg.URL)
	}
	if !cfg.AutoMigrate {
		t.Fatal("AutoMigrate should default true")
	}

	env["DATABASE_DISABLE_AUTOMIGRATE"] = "1"
	cfg = ConfigFromEnv(func(k string) string { return env[k] })
	if cfg.AutoMigrate {
		t.Fatal("AutoMigrate should be false when DATABASE_DISABLE_AUTOMIGRATE set")
	}
}

func TestParsePoolConfigMaxConns(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want int32
	}{
		{url: "postgres://u:p@db:5432/poseidon?sslmode=disable", want: defaultMaxConns},
		{url: "postgres://u:p@db:5432/poseidon?sslmode=disable&pool_max_conns=7", want: 7},
		{url: "host=db user=u dbname=poseidon pool_max_conns=3", want: 3},
	} {
		cfg, err := parsePoolConfig(tc.url)
		if err != nil {
			t.Fatalf("parsePoolConfig(%q): %v", tc.url, err)
		}
		if cfg.MaxConns != tc.want {
			t.Errorf("parsePoolConfig(%q).MaxConns = %d, want %d", tc.url, cfg.MaxConns, tc.want)
		}
	}
}

func TestOpenRequiresURL(t *testing.T) {
	if _, err := Open(context.Background(), Config{URL: ""}, nil); err == nil {
		t.Fatal("Open with empty URL returned no error")
	}
}
