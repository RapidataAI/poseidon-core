package agentapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	gwpacks "github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

func snapshotReq(v *poseidonv1alpha1.Vessel) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/agent/snapshot", nil)
	return r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, v))
}

func TestHandleSnapshot(t *testing.T) {
	unresolvable := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{PlatformImage: "platform:1"}}
	w := httptest.NewRecorder()
	(&SnapshotHandler{}).Handle(w, snapshotReq(unresolvable))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unpinned vessel without a resolver: %d, want 503", w.Code)
	}

	v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Snapshot: &poseidonv1alpha1.Snapshot{
		Image: "img", Packs: []poseidonv1alpha1.PackRef{{Name: "org/example"}, {Name: "team/growth", Rev: 3, SHA256: "ab"},
			{Name: "user/riley", Rev: 2, SHA256: "cd"}},
	}}}
	w = httptest.NewRecorder()
	(&SnapshotHandler{}).Handle(w, snapshotReq(v))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var got packs.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Image != "img" {
		t.Errorf("snapshot = %+v", got)
	}

	w = httptest.NewRecorder()
	(&SnapshotHandler{}).Handle(w, httptest.NewRequest(http.MethodGet, "/agent/snapshot", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no vessel: %d, want 401", w.Code)
	}
}

// An unpinned vessel is pinned on any boot, and the pin is persisted.
func TestSnapshot_PinsUnpinnedVesselAtFirstBoot(t *testing.T) {
	database := dbtest.OpenDB(t)
	fresh := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "ves-fresh", Namespace: "poseidon",
			Annotations: map[string]string{vesselspec.StartupAnnotation: vesselspec.StartupPending}},
		Spec: poseidonv1alpha1.VesselSpec{OwnerID: "unpinned@example.com", OwnerEmail: "unpinned@example.com", Image: "img:1"},
	}
	prePlatform := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "ves-pre-platform", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: "unpinned@example.com", OwnerEmail: "unpinned@example.com", Image: "img:0"},
	}
	booted := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "ves-booted", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: "unpinned@example.com", OwnerEmail: "unpinned@example.com", PlatformImage: "platform:1"},
	}
	hh := newHarness(t, fresh, prePlatform, booted)
	h := &SnapshotHandler{K8s: hh.client, Packs: &gwpacks.Resolver{Store: gwpacks.NewStore(database), Org: "example", Enabled: true}}

	w := httptest.NewRecorder()
	h.Handle(w, snapshotReq(fresh.DeepCopy()))
	if w.Code != http.StatusOK {
		t.Fatalf("first boot = %d %s", w.Code, w.Body.String())
	}
	var got poseidonv1alpha1.Vessel
	if err := hh.client.Get(context.Background(), client.ObjectKeyFromObject(fresh), &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Snapshot == nil || got.Spec.Snapshot.Image != "img:1" || len(got.Spec.Snapshot.Packs) != 1 {
		t.Errorf("persisted snapshot = %+v", got.Spec.Snapshot)
	}

	w = httptest.NewRecorder()
	h.Handle(w, snapshotReq(prePlatform.DeepCopy()))
	if err := hh.client.Get(context.Background(), client.ObjectKeyFromObject(prePlatform), &got); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || got.Spec.Snapshot == nil || len(got.Spec.Snapshot.Packs) != 1 {
		t.Errorf("booted vessel without platformImage = %d, snapshot %+v; want an org pin", w.Code, got.Spec.Snapshot)
	}

	w = httptest.NewRecorder()
	h.Handle(w, snapshotReq(booted.DeepCopy()))
	if err := hh.client.Get(context.Background(), client.ObjectKeyFromObject(booted), &got); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || got.Spec.Snapshot == nil {
		t.Errorf("already-booted unpinned vessel = %d, snapshot %+v; want an org pin", w.Code, got.Spec.Snapshot)
	}
}

// Unreadable store revisions pin nothing: a vessel pinned to the image copy would keep it. First boot waits, a
// re-pin fails and leaves the old pins, and a profile is not resolved.
func TestSnapshotPinsNothingWhileRevisionsAreUnreadable(t *testing.T) {
	ctx, database := context.Background(), dbtest.OpenDB(t)
	unpinned := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-unpinned", Namespace: "poseidon"}}
	pinned := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-pinned", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{Snapshot: &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "org/example", Rev: 7}}}}}
	hh := newHarness(t, unpinned, pinned)
	resolver := &gwpacks.Resolver{Store: gwpacks.NewStore(database), Org: "example", Enabled: true, Pinned: true}
	h := &SnapshotHandler{K8s: hh.client, Packs: resolver}
	rename := func(from, to string) {
		if _, err := database.Pool.Exec(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("pack_revisions", "pack_revisions_gone")
	t.Cleanup(func() { rename("pack_revisions_gone", "pack_revisions") })
	for _, tc := range []struct {
		method string
		v      *poseidonv1alpha1.Vessel
		want   int
	}{
		{http.MethodGet, unpinned, http.StatusServiceUnavailable},
		{http.MethodPost, pinned, http.StatusInternalServerError},
	} {
		r := snapshotReq(tc.v.DeepCopy())
		r.Method = tc.method
		w := httptest.NewRecorder()
		h.Handle(w, r)
		var got poseidonv1alpha1.Vessel
		if err := hh.client.Get(ctx, client.ObjectKeyFromObject(tc.v), &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != tc.want || !reflect.DeepEqual(got.Spec.Snapshot, tc.v.Spec.Snapshot) {
			t.Errorf("%s %s = %d with snapshot %+v, want %d and the pins as they were", tc.method, tc.v.Name, w.Code, got.Spec.Snapshot, tc.want)
		}
	}
	if s, err := resolver.Profile(ctx, "", moduleapi.Profile{Name: "x"}); err == nil {
		t.Errorf("Profile = %+v, want the read's error", s)
	}
}
