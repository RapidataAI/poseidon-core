package github

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/prsync"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/renovate"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestMigrationCreatesTheTablesOnAFreshDatabase(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t)
	moduletest.DropSchema(t, pool, "github")
	moduletest.Migrate(t, New())
	for _, table := range []string{"webhook_deliveries", "renovate_triages", "pr_watermarks"} {
		if n := moduletest.Count(t, pool, `SELECT count(*) FROM pg_tables WHERE schemaname = 'github' AND tablename = $1`, table); n != 1 {
			t.Fatalf("%s: %d module tables after a fresh migration, want 1", table, n)
		}
	}
	if ok, err := renovate.New(pool).Claim(ctx, "o/fresh", 1, "a", 2); err != nil || !ok {
		t.Fatalf("triage claim on a fresh table = %v, %v", ok, err)
	}
	marks := prsync.NewWatermarkStore(pool)
	if err := marks.SeedWatermark(ctx, "o/fresh", 1, "https://github.com/o/fresh/pull/1"); err != nil {
		t.Fatal(err)
	}
	if w, err := marks.Watermark(ctx, "o/fresh", 1); err != nil || !w.Seeded {
		t.Fatalf("watermark on fresh table = %+v, %v", w, err)
	}
	// A database already at LATEST (migrated by the same stream) runs nothing and keeps its rows.
	moduletest.Migrate(t, New())
	if n := moduletest.Count(t, pool, `SELECT count(*) FROM github.schema_migrations WHERE version = 21 AND NOT dirty`); n != 1 {
		t.Fatalf("github.schema_migrations after a second run: %d rows at version 21, want 1", n)
	}
	if w, err := marks.Watermark(ctx, "o/fresh", 1); err != nil || !w.Seeded {
		t.Fatalf("watermark after a second migration = %+v, %v", w, err)
	}
}

// Skipped unless POSEIDON_TEST_DATABASE_URL is set. Only a PR the gateway opened and the sweeper owns is watermarked at link.
func TestPRLinkWatermarksOnlySweptPRs(t *testing.T) {
	pool := moduletest.Database(t, New())
	for _, tc := range []struct {
		name, secret, repo, interval string
		verified, want               bool
	}{
		{"in-org with a webhook", "s", "example-org/link-a", "", true, false},
		{"outside the org with a webhook", "s", "elsewhere/link-b", "", true, true},
		{"in-org without a webhook", "", "example-org/link-c", "", true, true},
		{"self-reported without a webhook", "", "example-org/link-d", "", false, false},
		{"sweeper switched off", "", "example-org/link-e", "0", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := vcsbus.New()
			moduletest.New(t, New(), moduletest.WithDB(pool), moduletest.WithVCS(bus), moduletest.WithEnv("GITHUB_WEBHOOK_SECRET", tc.secret),
				moduletest.WithEnv("GITHUB_TOKEN", "ghp_test"), moduletest.WithEnv("POSEIDON_EXTERNAL_PR_SYNC_INTERVAL", tc.interval),
				moduletest.WithVCSProvider(&moduletest.VCSProvider{Org: "example-org"}))
			if err := bus.PublishPRLinked(context.Background(), moduleapi.PRLinked{Provider: ID, Vessel: "v", Repo: tc.repo, Number: 1, URL: "https://github.com/" + tc.repo + "/pull/1", Verified: tc.verified}); err != nil {
				t.Fatal(err)
			}
			n := moduletest.Count(t, pool, `SELECT count(*) FROM github.pr_watermarks WHERE repo = $1`, tc.repo)
			if (n == 1) != tc.want {
				t.Fatalf("%s: %d watermarks, want seeded = %v", tc.repo, n, tc.want)
			}
		})
	}
}
