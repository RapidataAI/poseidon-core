package vessel

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/packs/packstest"
)

// A child spawned after an org publish pins that newest revision, not the one its parent pinned,
// so a feature tree never runs a new platform image on stale org skills.
func TestSpawnedChildPinsTheNewestOrgRevision(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const pack, owner = "org/example", "alice@example.com"
	clean := func() {
		for _, q := range []string{"DELETE FROM pack_files WHERE pack = $1", "DELETE FROM pack_revisions WHERE pack = $1"} {
			_, _ = database.Pool.Exec(ctx, q, pack)
		}
	}
	clean()
	t.Cleanup(clean)

	store := packs.NewStore(database)
	image := packs.LoadCatalog(packstest.Root(t)).ImageTree
	author := packs.Author{Kind: packs.KindHuman}
	if err := database.Pool.QueryRow(ctx, `INSERT INTO users (email, display_name) VALUES ($1, $1)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, "admin@example.com").Scan(&author.ID); err != nil {
		t.Fatal(err)
	}
	publish := func(base int64, body string) {
		t.Helper()
		if _, err := store.Publish(ctx, pack, base, map[string]*string{"skills/fresh/SKILL.md": &body}, author, "x", image); err != nil {
			t.Fatalf("publish on %d: %v", base, err)
		}
	}
	orgRev := func(s *poseidonv1alpha1.Snapshot) int64 {
		for _, p := range s.Packs {
			if p.Name == pack {
				return p.Rev
			}
		}
		return -1
	}

	resolver := &packs.Resolver{Store: store, Org: "example", Enabled: true, Pinned: true}
	publish(0, "---\nname: fresh\ndescription: First. Use for tests.\n---\n")
	parent := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-parent", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{OwnerEmail: owner, Snapshot: resolver.ResolveOrUnpinned(ctx, owner)}}
	if got := orgRev(parent.Spec.Snapshot); got != 1 {
		t.Fatalf("parent pinned org rev %d, want 1", got)
	}
	publish(1, "---\nname: fresh\ndescription: Second. Use for tests.\n---\n")

	r := newTreeRouter(t, parent)
	r.Packs = resolver
	spec := IntentSpec{Prompt: "child", OwnerID: author.ID, OwnerEmail: owner, OwnerName: "Alice", Harness: agentstest.Harness}
	if err := r.ApplySpawn(ctx, "node-fresh", spec); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var child poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-fresh"}, &child); err != nil {
		t.Fatal(err)
	}
	if got := orgRev(child.Spec.Snapshot); got != 2 {
		t.Fatalf("child pinned org rev %d, want the newest, 2", got)
	}
}
