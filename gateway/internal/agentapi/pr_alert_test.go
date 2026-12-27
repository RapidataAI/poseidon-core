package agentapi

import (
	"context"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestBuildPRProblemEventText(t *testing.T) {
	base := moduleapi.PRAlert{Repo: "example-org/x", Number: 12, URL: "https://gh/12", Kind: moduleapi.PRAlertCIFailed}

	autofix := buildPRProblemEventText(base, prAlertNote{outcome: outcomeAutoFixing, attempt: 1})
	for _, want := range []string{"CI is failing", "[example-org/x#12](https://gh/12)", "on it", "attempt 1/3"} {
		if !strings.Contains(autofix, want) {
			t.Errorf("auto-fix event text missing %q: %q", want, autofix)
		}
	}

	manual := buildPRProblemEventText(base, prAlertNote{outcome: outcomeManual})
	if !strings.Contains(manual, "@poseidon fix it") {
		t.Errorf("manual event text missing reply affordance: %q", manual)
	}

	capMsg := buildPRProblemEventText(base, prAlertNote{outcome: outcomeCapReached, attempt: maxAutoFixAttempts})
	if !strings.Contains(capMsg, "3 times") || !strings.Contains(capMsg, "@poseidon fix it") {
		t.Errorf("cap-reached event text wrong: %q", capMsg)
	}

	conf := buildPRProblemEventText(moduleapi.PRAlert{Repo: "example-org/x", Number: 12, Kind: moduleapi.PRAlertConflicts}, prAlertNote{outcome: outcomeAutoFixing, attempt: 2})
	if !strings.Contains(conf, "Merge conflicts") || !strings.Contains(conf, "rebasing") {
		t.Errorf("conflict auto-fix event text wrong: %q", conf)
	}
}

func TestBuildPRProblemChatText(t *testing.T) {
	got := buildPRProblemChatText(
		moduleapi.PRAlert{Repo: "example-org/x", Number: 7, URL: "https://gh/7", Title: "refactor auth", Kind: moduleapi.PRAlertConflicts},
		prAlertNote{outcome: outcomeAutoFixing, attempt: 1},
	)
	for _, want := range []string{"Merge conflicts", "example-org/x#7", `"refactor auth"`, "https://gh/7", "On it", "rebasing"} {
		if !strings.Contains(got, want) {
			t.Errorf("conflict chat text missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "](") {
		t.Errorf("chat text should not use markdown links: %q", got)
	}

	// Handoff copy asks the human to step in; no title means no empty quotes.
	ho := buildPRProblemChatText(moduleapi.PRAlert{Repo: "example-org/x", Number: 7, Kind: moduleapi.PRAlertCIFailed}, prAlertNote{outcome: outcomeHandoff})
	if !strings.Contains(ho, "couldn't wake") || !strings.Contains(ho, "@poseidon fix it") {
		t.Errorf("handoff chat text wrong: %q", ho)
	}
	if strings.Contains(ho, `""`) {
		t.Errorf("empty title should be omitted, not quoted: %q", ho)
	}
}

func TestBuildAutoFixPrompt(t *testing.T) {
	hints := moduleapi.PRHints{
		Checks: "Run `vcs ci checks` to inspect failures.",
		Reply:  "post with `vcs pr comment`",
	}
	ci := buildAutoFixPrompt(moduleapi.PRAlert{Repo: "example-org/x", Number: 9, URL: "https://vcs/9", Kind: moduleapi.PRAlertCIFailed}, 1, hints, "")
	for _, want := range []string{"attempt 1 of 3", "example-org/x PR#9", "vcs ci checks", "vcs pr comment", "https://vcs/9"} {
		if !strings.Contains(ci, want) {
			t.Errorf("CI fix prompt missing %q:\n%s", want, ci)
		}
	}

	last := buildAutoFixPrompt(moduleapi.PRAlert{Repo: "example-org/x", Number: 9, Kind: moduleapi.PRAlertCIFailed}, maxAutoFixAttempts, hints, "")
	if !strings.Contains(ci, "end your turn") || strings.Contains(last, "end your turn") || !strings.Contains(last, "watch the checks") {
		t.Errorf("only the last attempt should watch:\n%s\n%s", ci, last)
	}

	neutralCI := buildAutoFixPrompt(moduleapi.PRAlert{Repo: "example-org/x", Number: 9, Kind: moduleapi.PRAlertCIFailed}, 1, moduleapi.PRHints{}, "")
	for _, forbidden := range []string{"gh pr checks", "gh run view", "gh pr comment"} {
		if strings.Contains(neutralCI, forbidden) {
			t.Errorf("neutral CI prompt leaked %q:\n%s", forbidden, neutralCI)
		}
	}

	conf := buildAutoFixPrompt(moduleapi.PRAlert{Repo: "example-org/x", Number: 9, Kind: moduleapi.PRAlertConflicts}, 2, moduleapi.PRHints{}, "")
	for _, want := range []string{"attempt 2 of 3", "conflicts with its base", "git rebase", `git fetch origin "+refs/heads/<base>:refs/remotes/origin/<base>"`, "force-with-lease"} {
		if !strings.Contains(conf, want) {
			t.Errorf("conflict fix prompt missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "gh pr view") {
		t.Errorf("neutral conflict prompt leaked gh pr view:\n%s", conf)
	}

	watched := buildWatchedAlertPrompt(
		moduleapi.PRAlert{Repo: "example-org/x", Number: 9, URL: "https://vcs/9", Kind: moduleapi.PRAlertCIFailed},
		hints, "PR owner session: ves-owner (owner@example.com)\nOther watchers: ves-other (other@example.com)\n", true,
	)
	if !strings.HasPrefix(watched, watchedAlertPromptOpening) || !isCoreRelayEcho(watched) {
		t.Fatalf("watched alert prompt must start with opening and match isCoreRelayEcho:\n%s", watched)
	}
	for _, want := range []string{"example-org/x PR#9", "ves-owner (owner@example.com)", "ves-other (other@example.com)", "vcs ci checks", "https://vcs/9"} {
		if !strings.Contains(watched, want) {
			t.Errorf("watched alert prompt missing %q:\n%s", want, watched)
		}
	}
}

func TestChatWorking(t *testing.T) {
	const key = "chat-2"
	type chats = map[string]poseidonv1alpha1.VesselChat
	busy := poseidonv1alpha1.VesselActivityBusy
	cases := []struct {
		name    string
		chats   chats
		prompts []poseidonv1alpha1.QueuedPrompt
		key     string
		want    bool
	}{
		{"idle own chat", chats{ownChat: {Activity: poseidonv1alpha1.VesselActivityIdle}}, nil, "", false},
		{"own chat before any state", nil, nil, "", false},
		{"own chat mid-turn", chats{ownChat: {Activity: busy}}, nil, "", true},
		{"own chat waiting on the user", chats{ownChat: {Activity: poseidonv1alpha1.VesselActivityWaiting}}, nil, "", true},
		{"own chat left background work", chats{ownChat: {BackgroundTasks: 1}}, nil, "", true},
		{"prompt queued for the chat", chats{key: {Session: key}}, []poseidonv1alpha1.QueuedPrompt{{SessionKey: key}}, key, true},
		{"another chat mid-turn", chats{key: {Session: key, Activity: busy}}, nil, key, true},
		{"another chat left background work", chats{key: {Session: key, BackgroundTasks: 2}}, nil, key, true},
		{"only a sibling chat works", chats{ownChat: {Activity: busy}, key: {Session: key}, "chat-3": {Session: "chat-3", Activity: busy}}, nil, key, false},
		{"a pane no chat runs in", chats{ownChat: {Activity: busy}}, nil, key, false},
	}
	for _, tc := range cases {
		v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: ownChat},
			Status: poseidonv1alpha1.VesselStatus{Chats: tc.chats, PendingPrompts: tc.prompts}}
		if got := chatWorking(v, tc.key); got != tc.want {
			t.Errorf("%s: chatWorking = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAlertPRProblemNotifiesWatchers(t *testing.T) {
	h, owner := setupPR(t, moduleapi.WorkReview, []productitems.PR{
		{Provider: "github", Repo: "example-org/x", Number: 44, State: "open"},
	})
	ctx := context.Background()
	w1 := vesWork(owner+"-w1", owner+"-w1-auth")
	w1.Spec.OwnerID = userRow(t, w1.Spec.OwnerEmail)
	w2 := vesWork(owner+"-w2", owner+"-w2-auth")
	w2.Spec.OwnerID = userRow(t, w2.Spec.OwnerEmail)
	for _, obj := range []client.Object{w1, w2} {
		if err := h.client.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
		if _, err := prlink.WatchVessel(ctx, h.router, nil, obj.(*poseidonv1alpha1.Vessel), prlink.WatchRequest{
			Provider: "github", Repo: "example-org/x", Number: 44,
		}); err != nil {
			t.Fatal(err)
		}
	}

	claims := 0
	alert := AlertPRProblem(h.router, nil, nil, nil)
	err := alert(ctx, moduleapi.PRAlert{
		Provider: "github", Repo: "example-org/x", Number: 44, URL: "https://github.com/example-org/x/pull/44",
		Kind: moduleapi.PRAlertCIFailed,
		ClaimFix: func(context.Context, int) (int, bool, error) {
			claims++
			return claims, true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if claims != 1 {
		t.Fatalf("ClaimFix called %d times, want 1 (owner only)", claims)
	}
	for _, tc := range []struct {
		vessel string
		wants  []string
	}{
		{owner, []string{"Automated PR health check (attempt 1 of 3)", "Also watching this PR:", w1.Name, w2.Name}},
		{w1.Name, []string{watchedAlertPromptOpening, "PR owner session: " + owner, "Other watchers: " + w2.Name}},
		{w2.Name, []string{watchedAlertPromptOpening, "PR owner session: " + owner, "Other watchers: " + w1.Name}},
	} {
		var got poseidonv1alpha1.Vessel
		if err := h.client.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: tc.vessel}, &got); err != nil {
			t.Fatalf("load %s: %v", tc.vessel, err)
		}
		if len(got.Status.PendingPrompts) != 1 {
			t.Fatalf("%s pending prompts = %d, want 1", tc.vessel, len(got.Status.PendingPrompts))
		}
		p := got.Status.PendingPrompts[0].Prompt
		for _, want := range tc.wants {
			if !strings.Contains(p, want) {
				t.Errorf("%s prompt missing %q:\n%s", tc.vessel, want, p)
			}
		}
	}
}

// The channel refuses every post, so a ping that reaches it fails.
func TestPingChatForPR_RecordsInDetachedChat(t *testing.T) {
	ctx := context.Background()
	store := chatstore.New(dbtest.OpenDB(t))
	name := uniqueVesselName(t)
	v := ves(name, name+"-auth")
	v.Annotations["poseidon.codes/chat-thread"] = name
	h := newHarness(t, v)
	id, err := store.EnsureChatBySourceKey(ctx, userRow(t, name+"@example.com"), chatsession.UnlabeledSource, "spaces/ROOM|"+name, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, detached := range []bool{false, true} {
		ch := testChannel{delivers: true, refuses: true}
		if detached {
			ch.detached = []string{id}
		}
		channels := extpoints.NewChannels()
		if err := channels.Claim("example-chat", chatsession.UnlabeledSource, ch); err != nil {
			t.Fatal(err)
		}
		err := pingChatForPR(ctx, h.router, channels, store, name, "", "event", "text")
		msgs, merr := store.Messages(ctx, id)
		if merr != nil {
			t.Fatal(merr)
		}
		if (err == nil) != detached || (len(msgs) == 1) != detached {
			t.Errorf("detached %v: ping = %v, recorded %+v", detached, err, msgs)
		}
	}
}
