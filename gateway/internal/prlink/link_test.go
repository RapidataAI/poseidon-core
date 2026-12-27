package prlink

import (
	"context"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestCanRecoverSessionMarker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ev      moduleapi.PREvent
		ownerID string
		want    bool
	}{
		{
			name:    "trusted owner recovers",
			ev:      moduleapi.PREvent{AuthorTrusted: true, AuthorID: "u-owner"},
			ownerID: "u-owner",
			want:    true,
		},
		{
			name:    "untrusted PR rejected even if the author owns it",
			ev:      moduleapi.PREvent{AuthorTrusted: false, AuthorID: "u-owner"},
			ownerID: "u-owner",
			want:    false,
		},
		{
			name:    "trusted PR from another user rejected",
			ev:      moduleapi.PREvent{AuthorTrusted: true, AuthorID: "u-attacker"},
			ownerID: "u-owner",
			want:    false,
		},
		{
			name:    "trusted PR with no linked author rejected",
			ev:      moduleapi.PREvent{AuthorTrusted: true, AuthorID: ""},
			ownerID: "u-owner",
			want:    false,
		},
		{
			name:    "vessel with empty owner rejected",
			ev:      moduleapi.PREvent{AuthorTrusted: true, AuthorID: "u-owner"},
			ownerID: "",
			want:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := canRecoverSessionMarker(tc.ev, tc.ownerID); got != tc.want {
				t.Fatalf("canRecoverSessionMarker = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLinkPR_DraftClearedOnReady(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkReview, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{
		{Repo: repo, Number: 21, State: "open", Draft: true, SessionKey: "chat-fork"},
	})

	link := LinkPR(h.router, "", nil, nil)
	if err := link(context.Background(), moduleapi.PREvent{
		Repo: repo, Number: 21, Action: "ready_for_review", Draft: false,
	}); err != nil {
		t.Fatalf("link: %v", err)
	}

	_, pr := readStatus(t, h, name)
	if pr == nil || pr.Draft || pr.SessionKey != "chat-fork" {
		t.Fatalf("ready_for_review should clear draft and preserve chat-fork, got %+v", pr)
	}
}

func TestLinkPR_OpenedLinksByBranchFallback(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkBuilding, []productitems.PR{
		{Repo: repo, Branch: "feat/y"},
	})

	link := LinkPR(h.router, "", nil, nil)
	if err := link(context.Background(), moduleapi.PREvent{
		Repo: repo, Number: 9, Action: "opened", Branch: "feat/y", URL: "https://github.com/a/b/pull/9",
	}); err != nil {
		t.Fatalf("link: %v", err)
	}

	state, pr := readStatus(t, h, name)
	if state != moduleapi.WorkReview {
		t.Fatalf("workState = %q, want review", state)
	}
	if pr.Number != 9 || pr.State != "open" {
		t.Fatalf("pr = %+v, want #9 open", pr)
	}
}

func TestLinkPR_NoMatchIsNoop(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	seedPRs(t, h, name, moduleapi.WorkBuilding, []productitems.PR{
		{Repo: name + "/owned", Number: 5, State: "open"},
	})

	link := LinkPR(h.router, "", nil, nil)
	if err := link(context.Background(), moduleapi.PREvent{Repo: "x/y-unowned", Number: 1, Action: "closed", Merged: true}); err != nil {
		t.Fatalf("link: %v", err)
	}
	if state, _ := readStatus(t, h, name); state != moduleapi.WorkBuilding {
		t.Fatalf("unmatched event changed workState to %q", state)
	}
}

func TestLinkPR_SelfHealsViaSessionMarker(t *testing.T) {
	const baseDomain = "poseidon.example.internal"
	for _, tc := range []struct {
		name    string
		body    func(name string) string
		trusted bool
		email   func(owner string) string
		linked  bool
	}{
		{
			name: "exposure subdomain from trusted owner",
			body: func(n string) string {
				return "Reworked from scratch.\n\n🔗 Session: [" + n + "](https://" + n + "." + baseDomain + "/)\n"
			},
			trusted: true,
			email:   func(owner string) string { return owner },
			linked:  true,
		},
		{
			name: "dashboard chat link from trusted owner",
			body: func(n string) string {
				return "Siblings: [#114](https://github.com/example-org/example-sdk/pull/114)\n\n" +
					"🔗 Session: [https://" + baseDomain + "/chat/" + n + "](https://" + baseDomain + "/chat/" + n + ")\n"
			},
			trusted: true,
			email:   func(owner string) string { return owner },
			linked:  true,
		},
		{
			name: "untrusted PR cannot hijack live vessel",
			body: func(n string) string {
				return "🔗 Session: [x](https://" + baseDomain + "/chat/" + n + ")\n"
			},
			trusted: false,
			email:   func(owner string) string { return owner },
			linked:  false,
		},
		{
			name: "other user PR cannot hijack live vessel",
			body: func(n string) string {
				return "🔗 Session: [x](https://" + baseDomain + "/chat/" + n + ")\n"
			},
			trusted: true,
			email:   func(string) string { return "u-other" },
			linked:  false,
		},
		{
			name: "trusted PR with empty email cannot hijack live vessel",
			body: func(n string) string {
				return "🔗 Session: [x](https://" + baseDomain + "/chat/" + n + ")\n"
			},
			trusted: true,
			email:   func(string) string { return "" },
			linked:  false,
		},
		{
			name:    "spoofed vessel",
			body:    func(string) string { return "🔗 Session: [session-ghost](https://session-ghost." + baseDomain + "/)" },
			trusted: true,
			email:   func(owner string) string { return owner },
			linked:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, name := setupPR(t, moduleapi.WorkBuilding, nil)
			repo := name + "/r"
			seedPRs(t, h, name, moduleapi.WorkBuilding, []productitems.PR{{Repo: repo, Number: 1, State: "closed"}})
			var cr poseidonv1alpha1.Vessel
			if err := h.router.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &cr); err != nil {
				t.Fatal(err)
			}
			ownerID := cr.Spec.OwnerID

			if err := LinkPR(h.router, baseDomain, nil, nil)(context.Background(), moduleapi.PREvent{
				Repo: repo, Number: 2, Action: "opened", URL: "https://github.com/a/b/pull/2", Body: tc.body(name),
				AuthorTrusted: tc.trusted, AuthorID: tc.email(ownerID),
			}); err != nil {
				t.Fatalf("link: %v", err)
			}
			wantState, wantPRs := moduleapi.WorkBuilding, 1
			if tc.linked {
				wantState, wantPRs = moduleapi.WorkReview, 2
			}
			if state, _ := readStatus(t, h, name); state != wantState {
				t.Fatalf("workState = %q, want %q", state, wantState)
			}
			prs := readPRs(t, h, name)
			if len(prs) != wantPRs || (tc.linked && (prs[1].Number != 2 || prs[1].State != "open")) {
				t.Fatalf("tracked PRs = %+v, want %d", prs, wantPRs)
			}
		})
	}
}

func TestVesselFromSessionMarker(t *testing.T) {
	const base = "poseidon.example.internal"
	cases := []struct {
		name, base, body, want string
	}{
		{"dashboard chat link", base, "🔗 Session: [x](https://" + base + "/chat/session-abc)", "session-abc"},
		{"dashboard chat link, trailing path", base, "https://" + base + "/chat/session-abc/transcript", "session-abc"},
		{"session url", base, "🔗 Session: [session-abc](https://session-abc." + base + "/)", "session-abc"},
		{"exposed subdomain", base, "see https://api.session-abc." + base + "/health", "session-abc"},
		{"github link before the marker", base,
			"[#114](https://github.com/example-org/x/pull/114)\n\n🔗 Session: [x](https://" + base + "/chat/session-abc)",
			"session-abc"},
		{"base domain, not a chat path", base, "https://" + base + "/board", ""},
		{"no session link", base, "just a plain description with no link", ""},
		{"unrelated host", base, "https://github.com/example-org/x/pull/1", ""},
		{"base domain itself", base, "https://" + base + "/", ""},
		{"empty base domain (dev)", "", "https://session-abc." + base + "/", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := vesselFromSessionMarker(tc.body, tc.base); got != tc.want {
				t.Fatalf("vesselFromSessionMarker() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLinkPush(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkReview, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{
		{Repo: repo, Number: 7, Branch: "feat/x", State: "open", HeadSHA: "old"},
		{Repo: repo, Number: 8, Branch: "feat/m", State: "merged", HeadSHA: "frozen"},
	})
	link := LinkPush(h.router)
	for _, ev := range []moduleapi.PushEvent{
		{Repo: repo, Branch: "feat/x", SHA: "new"},
		{Repo: repo, Branch: "feat/m", SHA: "post-merge"},
		{Repo: "x/y", Branch: "nope", SHA: "z"},
	} {
		if err := link(context.Background(), ev); err != nil {
			t.Fatalf("link %+v: %v", ev, err)
		}
	}
	got := map[int]string{}
	for _, pr := range readPRs(t, h, name) {
		got[pr.Number] = pr.HeadSHA
	}
	if got[7] != "new" || got[8] != "frozen" {
		t.Fatalf("head SHAs = %v, want #7 new and #8 frozen", got)
	}
}

func TestLinkVessel_UnverifiedCannotOverwriteVerifiedPR(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	v, err := h.router.VesselByName(context.Background(), name)
	if err != nil || v == nil {
		t.Fatalf("vessel %s: %v", name, err)
	}
	repo := name + "/r"
	if err := LinkVessel(context.Background(), h.router, nil, v, Request{
		Provider: "github", Repo: repo, Number: 42,
		Branch: "feat/real", URL: "https://github.com/o/r/pull/42",
		SessionKey: "chat-owner", Draft: true, Verified: true,
	}); err != nil {
		t.Fatalf("verified link: %v", err)
	}
	if err := LinkVessel(context.Background(), h.router, nil, v, Request{
		Provider: "github", Repo: repo, Number: 42,
		Branch: "feat/spoof", URL: "https://evil.example/pull/42",
		SessionKey: "chat-hijack", Draft: false, Verified: false,
	}); err != nil {
		t.Fatalf("unverified re-post: %v", err)
	}

	_, pr := readStatus(t, h, name)
	if pr == nil || !pr.Verified || pr.SessionKey != "chat-owner" || pr.Branch != "feat/real" ||
		pr.URL != "https://github.com/o/r/pull/42" || !pr.Draft {
		t.Fatalf("unverified hook mutated verified PR: %+v", pr)
	}
}

func TestLinkPR_SynchronizeEditedAndConvertedToDraft(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkBuilding, []productitems.PR{
		{Repo: repo, Number: 10, State: moduleapi.PRStateOpen, Draft: false, HeadSHA: "sha1"},
		{Repo: repo, Number: 11, State: moduleapi.PRStateMerged, Draft: false, HeadSHA: "final"},
	})

	link := LinkPR(h.router, "", nil, nil)
	for _, ev := range []moduleapi.PREvent{
		{Repo: repo, Number: 10, Action: "synchronize", HeadSHA: "sha2"},
		{Repo: repo, Number: 10, Action: "edited", Title: "New title"},
		{Repo: repo, Number: 10, Action: "converted_to_draft"},
		{Repo: repo, Number: 11, Action: "synchronize", HeadSHA: "late-sha"},
		{Repo: repo, Number: 11, Action: "edited", Title: "Post-merge edit"},
		{Repo: repo, Number: 11, Action: "converted_to_draft"},
	} {
		if err := link(context.Background(), ev); err != nil {
			t.Fatalf("link %+v: %v", ev, err)
		}
	}

	// None of synchronize/edited/converted_to_draft should trigger an opened work-state transition.
	if state, _ := readStatus(t, h, name); state != moduleapi.WorkBuilding {
		t.Fatalf("workState = %q, want building", state)
	}
	byNum := map[int]productitems.PR{}
	for _, pr := range readPRs(t, h, name) {
		byNum[pr.Number] = pr
	}
	if p := byNum[10]; p.State != moduleapi.PRStateOpen || p.HeadSHA != "sha2" || !p.Draft {
		t.Fatalf("PR #10 = %+v, want open, sha2, draft=true", p)
	}
	if p := byNum[11]; p.State != moduleapi.PRStateMerged || p.HeadSHA != "final" || p.Draft {
		t.Fatalf("PR #11 = %+v, want merged, final, draft=false", p)
	}
}

func TestApplyLinkVessel_UnverifiedPreservesVerifiedIdentity(t *testing.T) {
	prs, ref, _, next := applyLinkVessel(nil, moduleapi.WorkBuilding, Request{
		Provider: "github", Repo: "o/r", Number: 42,
		Branch: "feat/real", URL: "https://github.com/o/r/pull/42",
		SessionKey: "chat-owner", Draft: true, Verified: true,
	})
	if next != moduleapi.WorkReview || !ref.Verified || ref.SessionKey != "chat-owner" {
		t.Fatalf("initial verified = %+v next=%q", ref, next)
	}
	prs, ref, _, _ = applyLinkVessel(prs, moduleapi.WorkReview, Request{
		Provider: "github", Repo: "o/r", Number: 42,
		Branch: "feat/spoof", URL: "https://evil.example/pull/42",
		SessionKey: "chat-hijack", Draft: false, Verified: false,
	})
	if !ref.Verified || ref.SessionKey != "chat-owner" || ref.Branch != "feat/real" ||
		ref.URL != "https://github.com/o/r/pull/42" || !ref.Draft {
		t.Fatalf("unverified re-post mutated verified PR: %+v", ref)
	}
	// A subsequent verified link may still update fields.
	_, ref, _, _ = applyLinkVessel(prs, moduleapi.WorkReview, Request{
		Provider: "github", Repo: "o/r", Number: 42,
		Branch: "feat/v2", URL: "https://github.com/o/r/pull/42",
		SessionKey: "chat-v2", Draft: false, Verified: true,
	})
	if ref.SessionKey != "chat-v2" || ref.Branch != "feat/v2" || ref.Draft {
		t.Fatalf("verified update failed: %+v", ref)
	}
}

func TestApplyLinkPREvent_SynchronizeEditedAndConvertedToDraft(t *testing.T) {
	prs := []productitems.PR{
		{Provider: "github", Repo: "o/r", Number: 10, State: moduleapi.PRStateOpen, Draft: false, HeadSHA: "sha1"},
		{Provider: "github", Repo: "o/r", Number: 11, State: moduleapi.PRStateMerged, Draft: false, HeadSHA: "final"},
	}
	for _, ev := range []moduleapi.PREvent{
		{Provider: "github", Repo: "o/r", Number: 10, Action: "synchronize", HeadSHA: "sha2"},
		{Provider: "github", Repo: "o/r", Number: 10, Action: "edited", Title: "Renamed"},
		{Provider: "github", Repo: "o/r", Number: 10, Action: "converted_to_draft"},
		{Provider: "github", Repo: "o/r", Number: 11, Action: "synchronize", HeadSHA: "late-sha"},
		{Provider: "github", Repo: "o/r", Number: 11, Action: "edited", Title: "Late edit"},
		{Provider: "github", Repo: "o/r", Number: 11, Action: "converted_to_draft"},
	} {
		var next moduleapi.WorkState
		prs, _, _, next = applyLinkPREvent(prs, moduleapi.WorkBuilding, ev)
		if next != "" {
			t.Fatalf("action %q returned workState %q, want empty", ev.Action, next)
		}
	}
	if p := prs[0]; p.State != moduleapi.PRStateOpen || p.HeadSHA != "sha2" || !p.Draft {
		t.Fatalf("PR #10 = %+v, want open, sha2, draft=true", p)
	}
	if p := prs[1]; p.State != moduleapi.PRStateMerged || p.HeadSHA != "final" || p.Draft {
		t.Fatalf("PR #11 = %+v, want merged, final, draft=false", p)
	}
}

func TestLinkPR_ClosedUnmergedDismissesOnlyOwnersClose(t *testing.T) {
	for _, tc := range []struct {
		name      string
		closer    func(owner string) string
		dismissed bool
	}{
		{name: "owner closed it", closer: func(owner string) string { return owner }, dismissed: true},
		{name: "someone else closed it", closer: func(string) string { return "u-other" }},
		{name: "closer unknown", closer: func(string) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, name := setupPR(t, moduleapi.WorkReview, nil)
			repo := name + "/r"
			seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{{Repo: repo, Number: 4, State: "open"}})
			key := client.ObjectKey{Namespace: "poseidon", Name: name}
			var cr poseidonv1alpha1.Vessel
			if err := h.router.K8s.Get(context.Background(), key, &cr); err != nil {
				t.Fatal(err)
			}

			if err := LinkPR(h.router, "", nil, nil)(context.Background(), moduleapi.PREvent{
				Repo: repo, Number: 4, Action: "closed", ClosedByID: tc.closer(cr.Spec.OwnerID),
			}); err != nil {
				t.Fatalf("link: %v", err)
			}
			if err := h.router.K8s.Get(context.Background(), key, &cr); err != nil {
				t.Fatal(err)
			}
			got := cr.Annotations[vessel.BlockedDismissAnnotation]
			want := ""
			if tc.dismissed {
				want = "closed:" + repo + "#4"
			}
			if got != want {
				t.Fatalf("dismissed signature = %q, want %q", got, want)
			}
		})
	}
}
