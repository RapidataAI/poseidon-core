package maintenance

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type admins struct {
	ids []string
}

func (a admins) Can(_ context.Context, userID string, _ moduleapi.Permission) bool {
	return slices.Contains(a.ids, userID)
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	ends := time.Date(2026, 11, 2, 19, 0, 0, 0, time.UTC)
	on := State{On: true, Message: "Moving to a new cluster.", EndsAt: &ends}
	cases := []struct {
		name    string
		st      State
		admins  admins
		email   string
		refused bool
	}{
		{"off lets anyone in", State{}, admins{}, "u-x", false},
		{"on lets an admin in", on, admins{ids: []string{"u-riley"}}, " u-riley ", false},
		{"on refuses everyone else", on, admins{ids: []string{"u-riley"}}, "u-x", true},
		{"on refuses nobody's request", on, admins{ids: []string{""}}, "", true},
	}
	for _, tc := range cases {
		err := Fixed(tc.st, tc.admins).Check(ctx, tc.email)
		if refused := err != nil; refused != tc.refused {
			t.Errorf("%s: Check = %v, want refused %v", tc.name, err, tc.refused)
		}
		if err != nil && (!errors.Is(err, moduleapi.ErrMaintenance) ||
			err.Error() != "Moving to a new cluster. Expected back by Mon 2 Nov 19:00 UTC.") {
			t.Errorf("%s: refusal %q does not tell the person why", tc.name, err)
		}
	}
	if got := (State{On: true}).Notice(); got != DefaultMessage {
		t.Errorf("empty message notice = %q, want the default", got)
	}
}

type interrupts []string

func (i *interrupts) InterruptChat(_ context.Context, name, chatID string) error {
	*i = append(*i, name+"/"+chatID)
	return nil
}

// Only a non-admin's running vessel with work in flight is interrupted, once per busy chat.
func TestStopOthers(t *testing.T) {
	v := func(name, owner string, phase poseidonv1alpha1.VesselPhase, st poseidonv1alpha1.VesselStatus) *poseidonv1alpha1.Vessel {
		st.Phase = phase
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "s"},
			Spec: poseidonv1alpha1.VesselSpec{OwnerID: owner, Chat: "own"}, Status: st}
	}
	busy := poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{
		"own": {Activity: poseidonv1alpha1.VesselActivityBusy},
		"c1":  {Session: "k1", Activity: poseidonv1alpha1.VesselActivityIdle},
		"c2":  {Session: "k2", Activity: poseidonv1alpha1.VesselActivityBusy},
	}}
	queued := poseidonv1alpha1.VesselStatus{Chats: map[string]poseidonv1alpha1.VesselChat{"c3": {Session: "k3"}},
		PendingPrompts: []poseidonv1alpha1.QueuedPrompt{{SessionKey: "k3"}}}
	c := k8stest.NewBuilder().WithObjects(
		v("ves-other-busy", "u-x", poseidonv1alpha1.VesselPhaseRunning, busy),
		v("ves-other-queued", "u-x", poseidonv1alpha1.VesselPhaseRunning, queued),
		v("ves-other-idle", "u-x", poseidonv1alpha1.VesselPhaseRunning, poseidonv1alpha1.VesselStatus{}),
		v("ves-other-asleep", "u-x", poseidonv1alpha1.VesselPhaseSleeping, queued),
		v("ves-admin-busy", "u-riley", poseidonv1alpha1.VesselPhaseRunning, busy),
		v("ves-admin-shared", "u-riley", poseidonv1alpha1.VesselPhaseRunning, queued),
	).Build()

	var got interrupts
	m := Fixed(State{On: true}, admins{ids: []string{"u-riley"}})
	m.SharedVessel = func(_ context.Context, vessel, _ string) (bool, error) { return vessel == "ves-admin-shared", nil }
	if n := m.StopOthers(context.Background(), c, "s", &got); n != 4 {
		t.Errorf("StopOthers = %d, want 4", n)
	}
	slices.Sort(got)
	if want := "ves-admin-shared/c3,ves-other-busy/c2,ves-other-busy/own,ves-other-queued/c3"; strings.Join(got, ",") != want {
		t.Errorf("interrupted %v, want %s", got, want)
	}
}

// An edit while maintenance stays on keeps who turned it on and when: the banner's "changes
// after" time. Turning it off records who did.
func TestSetKeepsTheTurnOnTime(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	m := New(database, admins{ids: []string{"u-riley"}})

	_, on, err := m.Set(ctx, true, "Moving.", nil, "Riley@example.com")
	if err != nil || !on.On || on.ChangedBy != "riley@example.com" {
		t.Fatalf("turn on = %+v, %v", on, err)
	}
	prev, edited, err := m.Set(ctx, true, "Moving, back at 20:00.", nil, "jordan@example.com")
	if err != nil || !prev.On || edited.ChangedBy != on.ChangedBy || !edited.ChangedAt.Equal(on.ChangedAt) ||
		edited.Message != "Moving, back at 20:00." {
		t.Fatalf("edit while on = %+v, %v; want the turn-on kept from %+v", edited, err, on)
	}
	if err := m.Check(ctx, "u-x"); !errors.Is(err, moduleapi.ErrMaintenance) {
		t.Errorf("Check while on = %v", err)
	}
	if _, off, err := m.Set(ctx, false, "", nil, "jordan@example.com"); err != nil || off.On || off.ChangedBy != "jordan@example.com" {
		t.Fatalf("turn off = %+v, %v", off, err)
	}
}
