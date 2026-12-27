package renovate_test

import (
	"context"
	"testing"

	github "github.com/RapidataAI/poseidon-core/gateway/modules/github"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/renovate"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// TestStoreIntegration runs the ledger queries against a real Postgres.
// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestStoreIntegration(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t, github.New())
	const repo = "example-org/renovate-triage-it"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM github.renovate_triages WHERE repo = $1", repo)
	})
	s := renovate.New(pool)

	claim := func(sha string) bool {
		t.Helper()
		ok, err := s.Claim(ctx, repo, 1, sha, 2)
		if err != nil {
			t.Fatalf("Claim(%s): %v", sha, err)
		}
		return ok
	}
	if !claim("a") {
		t.Fatal("first claim refused")
	}
	if claim("a") {
		t.Fatal("same commit claimed twice")
	}
	if err := s.Release(ctx, repo, 1, "a"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if !claim("a") {
		t.Fatal("released claim not re-claimable")
	}
	if err := s.Bind(ctx, repo, 1, "a", "v-1"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if err := s.Release(ctx, repo, 1, "a"); err != nil {
		t.Fatalf("Release after bind: %v", err)
	}
	if v, _ := s.LastVessel(ctx, repo, 1); v != "v-1" {
		t.Fatalf("LastVessel = %q, want v-1 (release must not undo a bound claim)", v)
	}
	if !claim("b") {
		t.Fatal("second session refused")
	}
	if claim("c") {
		t.Fatal("third session claimed past the budget")
	}
}
