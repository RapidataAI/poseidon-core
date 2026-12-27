package testdb

import (
	"context"
	"os"
	"testing"
)

// TestSeedTemplate applies all core migrations to POSEIDON_TEST_DATABASE_URL from scratch
// so hack/dbtests.sh can clone per-package databases from a single migrated template.
func TestSeedTemplate(t *testing.T) {
	url := os.Getenv(EnvDatabaseURL)
	if url == "" {
		t.Skip(EnvDatabaseURL + " not set; skipping template seed")
	}
	pool, err := Open(context.Background(), url)
	if err != nil {
		t.Fatalf("seed core template database: %v", err)
	}
	pool.Close()
}
