package splits

import (
	"context"
	"net/http"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// POST /api/sessions/{id}/decomposition answers as core did, spawns the approved set through
// the Spawner, places each child, records the decision and tells the proposer.
func TestDecisionAction(t *testing.T) {
	alice := &moduleapi.Viewer{Email: "alice@example.com", Surface: moduleapi.SurfaceDashboard}
	for _, tc := range []struct {
		name, body  string
		sharedWith  bool
		propose     []Subtask
		code        int
		answer      string
		decided     string
		children    int
		told        string
		requestsSeq string
	}{
		{name: "no proposal", body: `{"action":"approve"}`, code: http.StatusConflict, answer: "no_proposal"},
		{name: "bad action", body: `{"action":"maybe"}`, propose: []Subtask{{Goal: "a"}}, code: http.StatusBadRequest, answer: "bad_action"},
		{name: "malformed harness", body: `{"action":"approve","subtasks":[{"goal":"x","harness":"Emacs!"}]}`,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusBadRequest, answer: "invalid_harness"},
		{name: "harness no module declares", body: `{"action":"approve","subtasks":[{"goal":"x","harness":"emacs"}]}`,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusBadRequest, answer: "invalid_harness"},
		{name: "pinned harness no module declares", body: `{"action":"approve","harness":"grok"}`,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusBadRequest, answer: "bad_harness"},
		{name: "one subtask no pod boots refuses the whole split", body: `{"action":"approve"}`,
			propose: []Subtask{{Goal: "fine"}, {Goal: "refuse me"}}, code: http.StatusBadRequest, answer: "bad_subtask"},
		{name: "edited subtasks over cap",
			body:    `{"action":"approve","subtasks":[` + strings.TrimSuffix(strings.Repeat(`{"goal":"x"},`, maxProposedSubtasks+1), ",") + `]}`,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusBadRequest, answer: "too_many_subtasks"},
		{name: "oversized JSON body", body: `{"action":"approve","model":"` + strings.Repeat("x", maxSplitBodyBytes) + `"}`,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusRequestEntityTooLarge, answer: "too_large"},
		{name: "reject", body: `{"action":"reject"}`, propose: []Subtask{{Goal: "a"}}, code: http.StatusNoContent,
			decided: "rejected", told: rejectedOpening},
		{name: "a collaborator cannot approve", body: `{"action":"approve"}`, sharedWith: true,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusForbidden, answer: "not_owner"},
		{name: "a collaborator can reject", body: `{"action":"reject"}`, sharedWith: true,
			propose: []Subtask{{Goal: "a"}}, code: http.StatusNoContent, decided: "rejected", told: rejectedOpening},
		{name: "approve a child and a detached root", body: `{"action":"approve"}`,
			propose: []Subtask{{Repo: "example-org/poseidon", Goal: "child"}, {Goal: "root", Detached: true}},
			code:    http.StatusCreated, answer: `"spawned"`, decided: "approved", children: 1, told: approvedOpening,
			requestsSeq: "spawn:proposer,spawn-detached:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSplitsTest(t, "proposer")
			if err := s.pool.QueryRow(context.Background(), `INSERT INTO public.users (email, display_name) VALUES ($1, $1)
				ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, alice.Email).Scan(&alice.UserID); err != nil {
				t.Fatal(err)
			}
			if !tc.sharedWith {
				s.own("proposer", alice.UserID)
			}
			s.track("proposer")
			if tc.propose != nil {
				s.propose("proposer", tc.propose...)
			}
			rec := s.host.DoAction(alice, "decomposition", s.name("proposer"), tc.body)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.answer) {
				t.Fatalf("answered %d %s, want %d %s", rec.Code, rec.Body, tc.code, tc.answer)
			}
			if tc.decided != "" {
				n := moduletest.Count(t, s.pool, `SELECT count(*) FROM splits.decompositions d JOIN public.users u ON u.id = d.decided_by
					WHERE d.vessel_name = $1 AND d.status = $2 AND u.email = 'alice@example.com' AND d.decided_at IS NOT NULL`,
					s.name("proposer"), tc.decided)
				if n != 1 {
					t.Fatalf("decision %s by alice recorded %d times", tc.decided, n)
				}
				if st := s.work.States(); len(st) == 0 || st[len(st)-1] != (moduleapi.WorkChange{Vessel: s.name("proposer"), To: "building", Derived: true}) {
					t.Fatalf("proposer's work-state = %+v, want back to building", st)
				}
			}
			kids := 0
			for _, p := range s.parents("child1", "child2") {
				if p == s.name("proposer") {
					kids++
				}
			}
			if kids != tc.children {
				t.Fatalf("%d children placed under the proposer, want %d", kids, tc.children)
			}
			if got := s.host.Injected(); tc.told != "" && (len(got) != 1 || !strings.HasPrefix(got[0].Prompt, tc.told)) {
				t.Fatalf("told the proposer %+v, want %q", got, tc.told)
			}
			var seq []string
			for _, r := range s.spawner.reqs {
				seq = append(seq, r.Source+":"+strings.TrimSuffix(r.Chat.ParentVessel, "-"+s.run))
			}
			if got := strings.Join(seq, ","); tc.requestsSeq != "" && got != tc.requestsSeq {
				t.Fatalf("spawns = %s, want %s", got, tc.requestsSeq)
			}
		})
	}
}

// TestApplyPins covers the decision-wide harness/model/provider fold, which is
// where a human's pick beats the agent's proposal — and where a backend switch
// is made safe by dropping a model id that backend could not resolve.
func TestApplyPins(t *testing.T) {
	const claude = poseidonv1alpha1.VesselProvider(moduleapi.NativeProvider)
	const relay = poseidonv1alpha1.VesselProvider("relay")
	for _, tc := range []struct {
		name           string
		parent         poseidonv1alpha1.VesselProvider
		dec            Decision
		subs           []ProposedSubtask
		wantModel      string
		wantProvider   poseidonv1alpha1.VesselProvider
		wantHarness    poseidonv1alpha1.VesselHarness
		wantEffort     poseidonv1alpha1.VesselEffort
		wantBadRequest bool
		wantCode       string
	}{
		{
			name:   "no pins leaves the agent's proposal alone",
			parent: claude,
			subs:   []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			// Inheritance is resolved at spawn time, so an unpinned provider stays empty.
			wantModel: "claude-haiku-4-5",
		},
		{
			name:      "model pin overrides every subtask",
			parent:    claude,
			dec:       Decision{Model: "claude-opus-5"},
			subs:      []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			wantModel: "claude-opus-5",
		},
		{
			// The model is CLEARED, not defaulted: an id of the backend being left
			// behind cannot travel, and which default replaces it depends on the
			// harness the child lands on — settled at spawn time by
			// vessel.ResolveChildAgent, the one place that knows all three.
			name:         "provider switch without a model drops the old backend's id",
			parent:       claude,
			dec:          Decision{Provider: "relay"},
			subs:         []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			wantModel:    "",
			wantProvider: relay,
		},
		{
			name:        "a harness pin lands on every subtask",
			parent:      claude,
			dec:         Decision{Harness: "relay"},
			subs:        []ProposedSubtask{{Goal: "x"}, {Goal: "y"}},
			wantModel:   "",
			wantHarness: "relay",
		},
		{
			name:           "a malformed harness is refused",
			parent:         claude,
			dec:            Decision{Harness: "Grok!"},
			subs:           []ProposedSubtask{{Goal: "x"}},
			wantBadRequest: true,
			wantCode:       "bad_harness",
		},
		{
			name:         "provider switch keeps the model the human picked with it",
			parent:       claude,
			dec:          Decision{Provider: "relay", Model: "relay-luna"},
			subs:         []ProposedSubtask{{Goal: "x"}},
			wantModel:    "relay-luna",
			wantProvider: relay,
		},
		{
			name:      "picking the node's own backend is not a switch",
			parent:    claude,
			dec:       Decision{Provider: moduleapi.NativeProvider},
			subs:      []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			wantModel: "claude-haiku-4-5",
		},
		{
			// A CR predating the provider field stores "" for the native backend; reading that
			// as "no backend" would flatten a native split onto another backend's default.
			name:      "an unset parent provider reads as native",
			parent:    "",
			dec:       Decision{Provider: moduleapi.NativeProvider},
			subs:      []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			wantModel: "claude-haiku-4-5",
		},
		{
			name:      "the stored native id and the native alias are the same backend",
			parent:    "claude",
			dec:       Decision{Provider: "native"},
			subs:      []ProposedSubtask{{Goal: "x", Model: "claude-haiku-4-5"}},
			wantModel: "claude-haiku-4-5",
		},
		{
			name:           "a malformed backend is refused",
			parent:         claude,
			dec:            Decision{Provider: "Relay!"},
			subs:           []ProposedSubtask{{Goal: "x"}},
			wantBadRequest: true,
		},
		{
			// The human deciding is later than the agent that proposed, so their
			// level wins over one the split already carried.
			name:       "an effort pin lands on every subtask and beats the proposal",
			parent:     claude,
			dec:        Decision{Effort: "max"},
			subs:       []ProposedSubtask{{Goal: "x", Effort: poseidonv1alpha1.VesselEffortLow}, {Goal: "y"}},
			wantEffort: poseidonv1alpha1.VesselEffortMax,
		},
		{
			name:       "no effort pin leaves the agent's proposed level alone",
			parent:     claude,
			subs:       []ProposedSubtask{{Goal: "x", Effort: poseidonv1alpha1.VesselEffortLow}},
			wantEffort: poseidonv1alpha1.VesselEffortLow,
		},
		{
			name:           "an unknown effort is refused",
			parent:         claude,
			dec:            Decision{Effort: "ultra"},
			subs:           []ProposedSubtask{{Goal: "x"}},
			wantBadRequest: true,
			wantCode:       "bad_effort",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			derr := applyPins(tc.subs, tc.dec, tc.parent)
			if tc.wantBadRequest {
				code := tc.wantCode
				if code == "" {
					code = "bad_provider"
				}
				if derr == nil || derr.Status != http.StatusBadRequest || derr.Code != code {
					t.Fatalf("applyPins → %+v, want 400 %s", derr, code)
				}
				return
			}
			if derr != nil {
				t.Fatalf("applyPins → %+v, want success", derr)
			}
			if got := tc.subs[0].Model; got != tc.wantModel {
				t.Errorf("model = %q, want %q", got, tc.wantModel)
			}
			if got := tc.subs[0].Provider; got != tc.wantProvider {
				t.Errorf("provider = %q, want %q", got, tc.wantProvider)
			}
			for i := range tc.subs {
				if got := tc.subs[i].Harness; got != tc.wantHarness {
					t.Errorf("subtask %d harness = %q, want %q", i, got, tc.wantHarness)
				}
				if got := tc.subs[i].Effort; got != tc.wantEffort {
					t.Errorf("subtask %d effort = %q, want %q", i, got, tc.wantEffort)
				}
			}
		})
	}
}

func TestAutoApproveRefusal(t *testing.T) {
	parent := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{
		Model: "claude-sonnet-5-5", Effort: poseidonv1alpha1.VesselEffortHigh,
	}}
	sub := func(s ProposedSubtask) []ProposedSubtask {
		s.Goal = "x"
		return []ProposedSubtask{s}
	}
	for _, tc := range []struct {
		name                        string
		parent                      *poseidonv1alpha1.Vessel
		subs                        []ProposedSubtask
		depth, autoSpawned, granted int
		gated                       bool
	}{
		{name: "inherit everything", subs: sub(ProposedSubtask{}), depth: 2, autoSpawned: 4},
		{name: "children past depth 3", subs: sub(ProposedSubtask{}), depth: 3, gated: true},
		{name: "sixth auto vessel", subs: sub(ProposedSubtask{}), autoSpawned: 5, gated: true},
		{name: "sixth auto vessel, one granted", subs: sub(ProposedSubtask{}), autoSpawned: 5, granted: 1},
		{name: "past the grant", subs: sub(ProposedSubtask{}), autoSpawned: 6, granted: 1, gated: true},
		{name: "detached", subs: sub(ProposedSubtask{Detached: true}), gated: true},
		{name: "same model, lower effort", subs: sub(ProposedSubtask{Model: "claude-sonnet-5-5", Effort: "low"})},
		{name: "other model", subs: sub(ProposedSubtask{Model: "claude-opus-5-5"}), gated: true},
		{name: "higher effort", subs: sub(ProposedSubtask{Effort: "max"}), gated: true},
		{name: "high-memory machine", subs: sub(ProposedSubtask{Machine: "highmem"}), gated: true},
		{name: "any effort over a default parent", parent: &poseidonv1alpha1.Vessel{},
			subs: sub(ProposedSubtask{Effort: "low"}), gated: true},
	} {
		p := tc.parent
		if p == nil {
			p = parent
		}
		if got := AutoApproveRefusal(p, tc.subs, tc.depth, tc.autoSpawned, tc.granted); (got != "") != tc.gated {
			t.Errorf("%s: refusal = %q, want gated=%v", tc.name, got, tc.gated)
		}
	}
}
