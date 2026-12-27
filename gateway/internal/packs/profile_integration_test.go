package packs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/fstest"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/packs/packstest"
)

// A publish that dangles a profile is refused; a valid one is what a profiled spawn pins and reads.
// Skipped without POSEIDON_TEST_DATABASE_URL.
func TestProfileIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const pack = "org/example"
	clean := func() {
		for _, q := range []string{"DELETE FROM pack_files WHERE pack = $1", "DELETE FROM pack_revisions WHERE pack = $1"} {
			_, _ = database.Pool.Exec(ctx, q, pack)
		}
	}
	clean()
	t.Cleanup(clean)

	s := NewStore(database)
	cat := LoadCatalog(packstest.Root(t))
	author := Author{ID: testUser(t, database, "admin@example.com"), Kind: KindHuman}
	path := "profiles/growth-research/profile.yaml"
	dangling, valid := "skills: [no-such-skill]\n", "skills: [metrics-report, daily-recap]\nmodel: opus\neffort: high\n"

	agent := Author{ID: author.ID, Kind: KindAgent, Vessel: "node-1"}
	if _, err := s.Publish(ctx, pack, 0, map[string]*string{path: &valid}, agent, "x", cat.ImageTree); !errors.Is(err, ErrAgentProposes) {
		t.Fatalf("an agent changed a profile: %v", err)
	}
	var lint *LintError
	if _, err := s.Publish(ctx, pack, 0, map[string]*string{path: &dangling}, author, "x", cat.ImageTree); !errors.As(err, &lint) {
		t.Fatalf("dangling profile published: %v", err)
	}
	rev, err := s.Publish(ctx, pack, 0, map[string]*string{path: &valid}, author, "profile", cat.ImageTree)
	if err != nil {
		t.Fatal(err)
	}

	r := &Resolver{Store: s, Org: "example", Enabled: true, Pinned: true}
	snap, err := r.Profile(ctx, testUser(t, database, "someone@example.com"), moduleapi.Profile{Name: "growth-research", Pack: pack, Web: true})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(snap.Packs, func(p poseidonv1alpha1.PackRef) bool { return p.Name == pack })
	if i < 0 || snap.Packs[i].Rev != rev.Rev || len(snap.Packs) != 1 {
		t.Errorf("packs = %+v, want %s@%d alone", snap.Packs, pack, rev.Rev)
	}
	if p := snap.Profile; !slices.Equal(p.Skills, []string{"daily-recap", "metrics-report"}) || p.Model != "opus" ||
		p.Effort != "high" || !p.Web || p.Pack != pack {
		t.Errorf("profile = %+v", p)
	}
	fullTree, _, err := s.Tree(ctx, pack, rev.Rev)
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	cut := fullTree.Cut(pack, *ProfileOf(snap))
	if _, rules := cut["rules/rules.md"]; err != nil || rules || cut[path] == nil || cut["skills/metrics-report/SKILL.md"] == nil ||
		cut["skills/open-pull-request/SKILL.md"] != nil {
		t.Errorf("profile tree = %v, %v; want the profile and metrics-report only", slices.Collect(maps.Keys(cut)), err)
	}
	seeded := moduleapi.Profile{Name: "growth-seeded", Pack: pack, Seed: fstest.MapFS{
		"profile.yaml": {Data: []byte("skills: [metrics-report]\n")}, "AGENTS.md": {Data: []byte("# Seeded\n")}}}
	for range 2 {
		if err := s.SeedProfiles(ctx, []moduleapi.Profile{seeded}, cat.ImageTree); err != nil {
			t.Fatal(err)
		}
	}
	if revs, _ := s.Revisions(ctx, pack); len(revs) != 2 || revs[0].AuthorKind != KindSystem {
		t.Errorf("revisions after seeding twice = %+v, want one system seed on top", revs)
	}
	if _, err := r.Profile(ctx, testUser(t, database, "someone@example.com"), moduleapi.Profile{Name: "nope", Pack: pack}); err == nil {
		t.Error("a profile its pack does not hold resolved")
	}
}
