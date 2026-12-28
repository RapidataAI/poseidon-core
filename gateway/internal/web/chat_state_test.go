package web

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestStateInputReadsOverlayAsks(t *testing.T) {
	asks := map[string]func(string, json.RawMessage) string{
		"proposal": func(_ string, v json.RawMessage) string { return "Approve " + string(v) },
	}
	for _, tc := range []struct {
		name      string
		extra     map[string]json.RawMessage
		wantAsks  string
		wantHeld  bool
		pendingOn []string
	}{
		{"an overlay with Asks words the ask", map[string]json.RawMessage{"proposal": json.RawMessage(`"split"`)}, `Approve "split"`, false, nil},
		{"an empty value asks nothing", map[string]json.RawMessage{"proposal": json.RawMessage(`null`)}, "", false, nil},
		{"a Pending key without Asks is a held write", map[string]json.RawMessage{"pendingRuns": json.RawMessage(`[1]`)}, "", true, []string{"pendingRuns"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &chatResponse{Live: &sessionResponse{extra: tc.extra}}
			in := stateInput(c, tc.pendingOn, asks, nil)
			if in.Asks != tc.wantAsks || in.HeldWrite != tc.wantHeld {
				t.Fatalf("Asks = %q, HeldWrite = %v; want %q, %v", in.Asks, in.HeldWrite, tc.wantAsks, tc.wantHeld)
			}
		})
	}
}

func TestHeldWriteLiftsParent(t *testing.T) {
	ext := extpoints.NewSessions(nil, nil)
	read := func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]map[string]any, error) {
		return nil, nil
	}
	summary := func(context.Context, moduleapi.Viewer, []moduleapi.OverlayRow) ([]moduleapi.SessionSummaryPatch, error) {
		return nil, nil
	}
	overlay := moduleapi.SessionOverlay{Keys: []string{"pendingRuns"}, Pending: true, Read: read, ReadSummary: summary}
	if err := ext.Register("write-runs", extpoints.Contribution{Overlays: []moduleapi.SessionOverlay{overlay}}); err != nil {
		t.Fatal(err)
	}
	busy := &sessionResponse{Phase: "Running", Chat: "parent", Chats: map[string]chatStateResponse{"parent": {Activity: "busy"}}}
	items := []chatResponse{
		{ID: "parent", Live: busy},
		{ID: "child", ParentChatID: "parent", Live: &sessionResponse{Phase: "Running", Chat: "child", Chats: map[string]chatStateResponse{"child": {Activity: "busy"}},
			extra: map[string]json.RawMessage{"pendingRuns": json.RawMessage(`[1]`)}}},
	}
	(&sessionsHandler{deps: &deps{ext: ext}}).attachState(context.Background(), "alice@example.com", items, time.Now())
	for _, c := range items {
		if c.State != "you" {
			t.Errorf("%s: state %q (%s), want you", c.ID, c.State, c.StateReason)
		}
	}
}

func TestAttachStatePersonalPRReview(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prs        []prResponse
		roles      map[moduleapi.PRRef]moduleapi.PRViewerRole
		wantState  string
		wantReason string
		wantCalled bool
	}{
		{
			name:       "review requested of viewer moves chat from waiting to you",
			prs:        []prResponse{{Repo: "ExampleOrg/poseidon", Number: 42, State: "open"}},
			roles:      map[moduleapi.PRRef]moduleapi.PRViewerRole{{Repo: "exampleorg/poseidon", Number: 42}: {ReviewRequested: true}},
			wantState:  "you",
			wantReason: "Review poseidon#42",
			wantCalled: true,
		},
		{
			name:       "self-actionable PR stays open instead of waiting",
			prs:        []prResponse{{Repo: "ExampleOrg/poseidon", Number: 42, State: "open"}},
			roles:      map[moduleapi.PRRef]moduleapi.PRViewerRole{{Repo: "exampleorg/poseidon", Number: 42}: {CanActSelf: true}},
			wantState:  "open",
			wantCalled: true,
		},
		{
			name:       "changes requested on the viewer's PR moves chat from waiting to you",
			prs:        []prResponse{{Repo: "ExampleOrg/poseidon", Number: 42, State: "open"}},
			roles:      map[moduleapi.PRRef]moduleapi.PRViewerRole{{Repo: "exampleorg/poseidon", Number: 42}: {ChangesRequested: true}},
			wantState:  "you",
			wantReason: "Changes requested on poseidon#42",
			wantCalled: true,
		},
		{
			name:       "unrelated open PR stays waiting",
			prs:        []prResponse{{Repo: "ExampleOrg/poseidon", Number: 42, State: "open"}},
			roles:      map[moduleapi.PRRef]moduleapi.PRViewerRole{{Repo: "ExampleOrg/poseidon", Number: 99}: {ReviewRequested: true}},
			wantState:  "waiting",
			wantCalled: true,
		},
		{
			name:       "draft PR skips viewer-roles lookup and stays open",
			prs:        []prResponse{{Repo: "ExampleOrg/poseidon", Number: 42, State: "open", Draft: true}},
			roles:      map[moduleapi.PRRef]moduleapi.PRViewerRole{{Repo: "ExampleOrg/poseidon", Number: 42}: {ReviewRequested: true}},
			wantState:  "open",
			wantCalled: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			h := &sessionsHandler{deps: &deps{
				ext: extpoints.NewSessions(nil, nil),
				prViewerRoles: func(_ context.Context, email string, refs []moduleapi.PRRef) map[moduleapi.PRRef]moduleapi.PRViewerRole {
					called = true
					if email != "alice@example.com" || len(refs) != 1 {
						t.Errorf("email=%q refs=%+v", email, refs)
					}
					return tc.roles
				},
			}}
			items := []chatResponse{{ID: "c1", PRs: tc.prs}}
			h.attachState(context.Background(), "alice@example.com", items, time.Now())
			if called != tc.wantCalled {
				t.Errorf("prViewerRoles called = %v, want %v", called, tc.wantCalled)
			}
			if items[0].State != tc.wantState || items[0].StateReason != tc.wantReason {
				t.Errorf("got state=%q reason=%q, want %q %q", items[0].State, items[0].StateReason, tc.wantState, tc.wantReason)
			}
		})
	}
}
