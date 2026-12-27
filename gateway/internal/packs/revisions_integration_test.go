package packs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/packs/packstest"
)

type memCache struct{ m map[string][]byte }

func (c *memCache) Get(_ context.Context, k string) ([]byte, error) { return c.m[k], nil }
func (c *memCache) Put(_ context.Context, k string, b []byte) error { c.m[k] = b; return nil }

// TestRevisionsIntegration: an API-created skill becomes a live revision built on the image
// copy, the resolver pins it, and its archive verifies. Skipped without POSEIDON_TEST_DATABASE_URL.
func TestRevisionsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const pack = "org/example"
	member := testUser(t, database, "packs-rev-it@example.com")
	clean := func() {
		for _, q := range []string{
			"DELETE FROM pack_files WHERE pack = $1", "DELETE FROM pack_revisions WHERE pack = $1",
		} {
			_, _ = database.Pool.Exec(ctx, q, pack)
		}
	}
	clean()
	t.Cleanup(clean)

	s := NewStore(database)
	cat := LoadCatalog(packstest.Root(t))
	image, ok := cat.ImageTree(pack)
	if !ok {
		t.Fatal("fixture packs have no org/example")
	}
	body := "---\nname: api-created\ndescription: Made through the API. Use for tests.\n---\nbody\n"
	author := Author{ID: testUser(t, database, "admin@example.com"), Kind: KindHuman}

	var stale *StaleError
	if _, err := s.Publish(ctx, pack, 3, map[string]*string{"skills/api-created/SKILL.md": &body}, author, "x", cat.ImageTree); !errors.As(err, &stale) || stale.Current != 0 {
		t.Fatalf("publish on a base that never existed: err = %v", err)
	}
	bad := "---\nname: wrong\ndescription: d\n---\n"
	var lint *LintError
	if _, err := s.Publish(ctx, pack, 0, map[string]*string{"skills/api-created/SKILL.md": &bad}, author, "x", cat.ImageTree); !errors.As(err, &lint) {
		t.Fatalf("lint error expected, got %v", err)
	}

	r1, err := s.Publish(ctx, pack, 0, map[string]*string{"skills/api-created/SKILL.md": &body}, author, "add api-created", cat.ImageTree)
	if err != nil || r1.Rev != 1 || r1.AuthorEmail != "admin@example.com" || r1.AuthorID != author.ID {
		t.Fatalf("publish = %+v, %v", r1, err)
	}
	tree, sha, err := s.Tree(ctx, pack, 1)
	if err != nil || sha != r1.SHA256 || sha != tree.Hash() || len(tree) != len(image)+1 {
		t.Fatalf("tree = %d files (image %d), sha %s vs %s, %v", len(tree), len(image), sha, r1.SHA256, err)
	}
	for p, b := range image {
		if p != "rules/rules.md" && !bytes.Equal(tree[p], b) {
			t.Errorf("%s differs from the image copy", p)
		}
	}
	if _, err := s.Publish(ctx, pack, 0, nil, author, "x", cat.ImageTree); !errors.As(err, &stale) || stale.Current != 1 || len(stale.Files) != len(tree) {
		t.Fatalf("stale base after rev 1: err = %v", err)
	}
	del := map[string]*string{"skills/api-created/SKILL.md": nil}
	if r2, err := s.Publish(ctx, pack, 1, del, author, "drop it", cat.ImageTree); err != nil || r2.Rev != 2 || r2.ParentRev != 1 {
		t.Fatalf("delete publish = %+v, %v", r2, err)
	}
	if r3, err := s.Publish(ctx, pack, 2, map[string]*string{"skills/api-created/SKILL.md": &body}, author, "back", cat.ImageTree); err != nil || r3.SHA256 != r1.SHA256 {
		t.Fatalf("re-adding the skill should give rev 1's tree hash: %+v, %v", r3, err)
	}

	cache := &memCache{m: map[string][]byte{}}
	refs := []poseidonv1alpha1.PackRef{{Name: pack, Rev: 3}, {Name: "user/gone", Rev: 9}}
	profile := &poseidonv1alpha1.SnapshotProfile{Name: "growth-research", Pack: pack, Skills: []string{"metrics-report"}}
	for _, c := range []struct {
		name  string
		snap  *poseidonv1alpha1.Snapshot
		has   string
		lacks string
	}{
		{"full", &poseidonv1alpha1.Snapshot{Packs: refs}, "orgs/example/skills/api-created/SKILL.md", ""},
		{"profiled", &poseidonv1alpha1.Snapshot{Packs: refs, Profile: profile},
			"orgs/example/skills/metrics-report/SKILL.md", "orgs/example/skills/api-created/SKILL.md"},
	} {
		b, sha, err := s.Bundle(ctx, cache, c.snap)
		got, uerr := packs.Unarchive(bytes.NewReader(b), packs.MaxBundleBytes)
		if err != nil || uerr != nil || got.Hash() != sha || got[c.has] == nil || got[c.lacks] != nil ||
			!bytes.Contains(got[packs.BundleFile], []byte(`"user/gone"`)) {
			t.Errorf("%s bundle = %v, %v; want %s without %s, user/gone skipped", c.name, err, uerr, c.has, c.lacks)
		}
		if again, _, _ := s.Bundle(ctx, cache, c.snap); !bytes.Equal(again, b) {
			t.Errorf("%s: cache hit returned different bytes", c.name)
		}
	}
	if len(cache.m) != 2 {
		t.Errorf("cache holds %d entries, want the two bundles", len(cache.m))
	}
	org := &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "org/example"}}}
	if _, _, err := s.Bundle(ctx, cache, org); !errors.Is(err, packs.ErrIncomplete) {
		t.Errorf("org on its image copy: %v, want ErrIncomplete", err)
	}

	pinned := (&Resolver{Store: s, Org: "example", Enabled: true, Pinned: true}).ResolveOrUnpinned(ctx, member)
	i := slices.IndexFunc(pinned.Packs, func(p poseidonv1alpha1.PackRef) bool { return p.Name == pack })
	if i < 0 || pinned.Packs[i].Rev != 3 || pinned.Packs[i].SHA256 != r1.SHA256 || len(pinned.Packs) != 1 {
		t.Errorf("pinned = %+v, want org/example@3 alone: a user pack with no revision is not pinned", pinned.Packs)
	}
	unpinned := (&Resolver{Store: s, Org: "example", Enabled: true}).ResolveOrUnpinned(ctx, member)
	for _, p := range unpinned.Packs {
		if p.Rev != 0 {
			t.Errorf("store flag off but %s pinned rev %d", p.Name, p.Rev)
		}
	}

	over, revs := cat.Overlay(ctx, s)
	if revs[pack] != 3 {
		t.Errorf("overlay revs = %v", revs)
	}
	for _, e := range over.Entries("example", "") {
		if e.Name == pack && !slices.ContainsFunc(e.Skills, func(si SkillInfo) bool { return si.Name == "api-created" }) {
			t.Errorf("overlay entry lacks the API-created skill: %+v", e.Skills)
		}
	}
	if b, err := over.File(pack, "skills/api-created/SKILL.md"); err != nil || string(b) != body {
		t.Errorf("overlay file = %q, %v", b, err)
	}

	// The session header computes shadows from the revisions the session pinned.
	dup := "---\nname: dup\ndescription: Dup. Use for tests.\n---\n"
	clean2 := func() {
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_files WHERE pack IN ('org/hdr', 'user/hdr')")
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_revisions WHERE pack IN ('org/hdr', 'user/hdr')")
	}
	clean2()
	t.Cleanup(clean2)
	o, err := s.Publish(ctx, "org/hdr", 0, map[string]*string{"skills/dup/SKILL.md": &dup}, author, "x", cat.ImageTree)
	if err != nil {
		t.Fatal(err)
	}
	um, err := s.Publish(ctx, "user/hdr", 0, map[string]*string{"skills/dup/SKILL.md": &dup}, author, "x", cat.ImageTree)
	if err != nil {
		t.Fatal(err)
	}
	hdr := cat.HeaderFor(ctx, s, &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{
		{Name: "org/hdr", Rev: o.Rev}, {Name: "user/hdr", Rev: um.Rev},
	}})
	if len(hdr.Shadows) != 1 || hdr.Shadows[0].Skill != "dup" || hdr.Shadows[0].Winner != "user/hdr" {
		t.Errorf("header shadows = %+v, want user/hdr's dup over org/hdr's", hdr.Shadows)
	}
}

func TestImportImageIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	clean := func() {
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_files")
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_revisions")
	}
	clean()
	t.Cleanup(clean)
	s := NewStore(database)
	cat := LoadCatalog(packstest.Root(t))

	// A baked org pack must never be shadowed by an empty rev 1 even before ImportImage runs.
	if seeded, err := s.EnsureOrg(ctx, "example", cat); err != nil || seeded {
		t.Fatalf("EnsureOrg on baked org = %t, %v; want false, nil", seeded, err)
	}
	if revs, _ := s.Revisions(ctx, "org/example"); len(revs) != 0 {
		t.Fatalf("baked org got revisions before ImportImage: %+v", revs)
	}

	imported, err := s.ImportImage(ctx, cat)
	if err != nil || len(imported) != 1 {
		t.Fatalf("imported = %v, %v; want org/example alone", imported, err)
	}
	for _, name := range imported {
		img, _ := cat.ImageTree(name)
		tree, sha, err := s.Tree(ctx, name, 1)
		if err != nil || sha != img.Hash() || tree.Hash() != img.Hash() {
			t.Errorf("%s@1 is not the image copy: %v", name, err)
		}
		revs, _ := s.Revisions(ctx, name)
		if len(revs) != 1 || revs[0].AuthorKind != KindSystem {
			t.Errorf("%s history = %+v", name, revs)
		}
	}
	if again, _ := s.ImportImage(ctx, cat); len(again) != 0 {
		t.Errorf("second import = %v, want none", again)
	}
	if seeded, err := s.EnsureOrg(ctx, "example", cat); err != nil || seeded {
		t.Errorf("EnsureOrg after ImportImage = %t, %v; want false, nil", seeded, err)
	}

	// Fresh self-host org with no baked image pack seeds empty rev 1 and boots cleanly.
	if seeded, err := s.EnsureOrg(ctx, "fresh", cat); err != nil || !seeded {
		t.Fatalf("EnsureOrg fresh = %t, %v; want true, nil", seeded, err)
	}
	if seeded, err := s.EnsureOrg(ctx, "fresh", cat); err != nil || seeded {
		t.Errorf("second EnsureOrg fresh = %t, %v; want false, nil", seeded, err)
	}
	snap := (&Resolver{Store: s, Org: "fresh", Enabled: true, Pinned: true}).ResolveOrUnpinned(ctx, testUser(t, database, "a@example.com"))
	if snap == nil || len(snap.Packs) != 1 || snap.Packs[0].Name != "org/fresh" || snap.Packs[0].Rev != 1 {
		t.Fatalf("fresh resolve = %+v, want org/fresh@1", snap)
	}
	bundleBytes, bundleSHA, err := s.Bundle(ctx, nil, snap)
	if err != nil || bundleSHA == "" {
		t.Fatalf("fresh bundle = %q, %v; want valid bundle", bundleSHA, err)
	}
	gotBundle, err := packs.Unarchive(bytes.NewReader(bundleBytes), packs.MaxBundleBytes)
	if err != nil || gotBundle[packs.BundleFile] == nil {
		t.Fatalf("fresh bundle unarchive = %v, manifest=%v", err, gotBundle[packs.BundleFile] != nil)
	}

	// Missing catalog directory must fail closed without seeding.
	missingCat := LoadCatalog(filepath.Join(t.TempDir(), "missing"))
	if seeded, err := s.EnsureOrg(ctx, "missing", missingCat); err != nil || seeded {
		t.Fatalf("EnsureOrg missing catalog = %t, %v; want false, nil", seeded, err)
	}
	if revs, _ := s.Revisions(ctx, "org/missing"); len(revs) != 0 {
		t.Errorf("missing catalog seeded revisions: %+v", revs)
	}

	// Oversized baked org pack fails ImageTree; neither ImportImage nor EnsureOrg may publish an empty rev 1.
	bigRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bigRoot, "platform"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bigRoot, "orgs", "oversized"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigRoot, "orgs", "oversized", "blob.bin"), make([]byte, packs.MaxPackBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	bigCat := LoadCatalog(bigRoot)
	if imported, err := s.ImportImage(ctx, bigCat); err != nil || len(imported) != 0 {
		t.Fatalf("ImportImage oversized = %v, %v; want none", imported, err)
	}
	if seeded, err := s.EnsureOrg(ctx, "oversized", bigCat); err != nil || seeded {
		t.Fatalf("EnsureOrg oversized = %t, %v; want false, nil", seeded, err)
	}
	if revs, _ := s.Revisions(ctx, "org/oversized"); len(revs) != 0 {
		t.Errorf("oversized org got revisions: %+v", revs)
	}
}
