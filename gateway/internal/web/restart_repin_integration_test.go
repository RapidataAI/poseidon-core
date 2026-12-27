package web

import (
	"context"
	"net/http"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
)

// A restart re-pins a running session to its owner's newest revisions; a legacy one restarts as it is.
func TestRestartRepinsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	const owner = "update-packs-it@example.com"
	_, _ = database.Pool.Exec(ctx, "DELETE FROM users WHERE email = $1", owner)
	ownerID := testUserID(owner)
	pack := packs.UserPack(ownerID)
	clean := func() {
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_files WHERE pack = $1", pack)
		_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_revisions WHERE pack = $1", pack)
	}
	clean()
	t.Cleanup(clean)
	store := packs.NewStore(database)
	body := "---\nname: upd\ndescription: Update test. Use for tests.\n---\n"
	rev, err := store.Publish(ctx, pack, 0, map[string]*string{"skills/upd/SKILL.md": &body},
		packs.Author{ID: ownerID, Kind: packs.KindHuman}, "", packs.LoadCatalog(t.TempDir()).ImageTree)
	if err != nil {
		t.Fatal(err)
	}

	v := cliVessel("session-upd", poseidonv1alpha1.VesselPhaseRunning)
	v.Spec.OwnerID, v.Spec.OwnerEmail = ownerID, owner
	v.Spec.Snapshot = &poseidonv1alpha1.Snapshot{Image: "img:pinned", Packs: []poseidonv1alpha1.PackRef{{Name: "org/example"}}}
	legacy := cliVessel("session-legacy", poseidonv1alpha1.VesselPhaseRunning)
	h := newChatHandler(t, true, v, legacy)
	withPacks(h, &packs.Resolver{Store: store, Org: "example", Enabled: true, Pinned: true}, store, packs.LoadCatalog(t.TempDir()))

	if rr := post(t, h, "/api/sessions/session-upd/restart", ``); rr.Code != http.StatusAccepted {
		t.Fatalf("restart = %d: %s", rr.Code, rr.Body.String())
	}
	var got poseidonv1alpha1.Vessel
	if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "session-upd"}, &got); err != nil {
		t.Fatal(err)
	}
	s := got.Spec.Snapshot
	if s.Image != "img:pinned" || len(s.Packs) != 2 || s.Packs[1].Name != pack || s.Packs[1].Rev != rev.Rev {
		t.Errorf("re-pinned snapshot = %+v", s)
	}
	if got.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || got.Status.LastActivityTime == nil {
		t.Errorf("session-upd status = %+v, want Sleeping with LastActivityTime", got.Status)
	}
	if rr := post(t, h, "/api/sessions/session-legacy/restart", ``); rr.Code != http.StatusAccepted {
		t.Errorf("legacy session restart = %d, want 202", rr.Code)
	}
	if leg := readVessel(t, h, "session-legacy"); leg.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || leg.Status.LastActivityTime == nil {
		t.Errorf("session-legacy status = %+v, want Sleeping with LastActivityTime", leg.Status)
	}
}
