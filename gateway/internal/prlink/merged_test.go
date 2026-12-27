package prlink

import (
	"context"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type recordingMergeNotifier struct{ calls []Merged }

func (r *recordingMergeNotifier) notify(_ context.Context, ev Merged) {
	r.calls = append(r.calls, ev)
}

type recordedLog []moduleapi.PRRecorded

func (r *recordedLog) PublishPRRecorded(_ context.Context, ev moduleapi.PRRecorded) error {
	*r = append(*r, ev)
	return nil
}

type fixedLines []string

func (l fixedLines) SettledLines(context.Context, moduleapi.ChatRef) []string { return l }

func TestLinkPR_NotifiesChatOnceOnMerge(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkReview, nil)
	repo := name + "/r"
	seedPRs(t, h, name, moduleapi.WorkReview, []productitems.PR{
		{Repo: repo, Number: 42, State: "open", SessionKey: "chat-abc", URL: "https://github.com/a/b/pull/42"},
	})

	rec, recorded := &recordingMergeNotifier{}, &recordedLog{}
	link := LinkPR(h.router, "", recorded, rec.notify)
	merged := moduleapi.PREvent{Repo: repo, Number: 42, Action: "closed", Merged: true}
	if err := link(context.Background(), merged); err != nil {
		t.Fatalf("link: %v", err)
	}
	// GitHub re-delivers and the external-PR sweeper re-polls: neither may re-announce.
	if err := link(context.Background(), merged); err != nil {
		t.Fatalf("link re-fire: %v", err)
	}

	if len(rec.calls) != 1 {
		t.Fatalf("notified %d time(s), want 1: %+v", len(rec.calls), rec.calls)
	}
	got := rec.calls[0]
	if got.VesselName != name || got.SessionKey != "chat-abc" || got.PR.Number != 42 || !got.FeatureDone || !got.Settled {
		t.Fatalf("notification = %+v, want vessel %s, session chat-abc, PR #42, feature done, settled", got, name)
	}
	if ev := *recorded; len(ev) != 2 || ev[0].Chat != (moduleapi.ChatRef{Vessel: name, SessionKey: "chat-abc"}) ||
		ev[0].Was != "open" || ev[0].PR.State != "merged" || len(ev[0].PRs) != 1 || ev[1].Was != "merged" {
		t.Fatalf("recorded = %+v, want the open→merged edge, then its re-fire", ev)
	}
	if state, _ := readStatus(t, h, name); state != moduleapi.WorkDone {
		t.Fatalf("workState = %q, want done", state)
	}
}

func TestNotifyMerged_DeliversToOpeningSession(t *testing.T) {
	name := uniqueVesselName(t)
	h := newHarness(t, vesNoChat(name))
	d := &recordingDeliverer{}
	// Nil replier and store: a CLI-origin vessel still tells its agent, then returns
	// before touching either.
	NotifyMerged(h.router, d, nil, nil, noChat, fixedLines{"Close it if nothing is left."})(context.Background(), Merged{
		VesselName: name, SessionKey: "chat-abc", Settled: true,
		PR: productitems.PR{Repo: "a/b", Number: 1, URL: "https://github.com/a/b/pull/1"},
	})
	if d.calls != 1 || d.vessel != name || d.session != "chat-abc" {
		t.Fatalf("delivered %d time(s) to %q/%q, want once to %s/chat-abc", d.calls, d.vessel, d.session, name)
	}
	if !strings.HasPrefix(d.prompt, MergedOpening) || !strings.Contains(d.prompt, "a/b PR#1") ||
		!strings.Contains(d.prompt, "https://github.com/a/b/pull/1") || !strings.HasSuffix(d.prompt, "\n\nClose it if nothing is left.") {
		t.Fatalf("prompt = %q", d.prompt)
	}
}

func TestNotifyMerged_ChildCompletionLeavesItToReportUp(t *testing.T) {
	name := uniqueVesselName(t)
	v := vesNoChat(name)
	h := newHarness(t, v)
	if h.router.Items == nil {
		h.router.Items = productitems.New(&db.DB{})
	}
	h.router.Items.WorkHooks().AddLineages("splits", func(context.Context, []string) (map[string]moduleapi.Lineage, error) {
		return map[string]moduleapi.Lineage{name: {Parent: "conductor", Feature: "conductor"}}, nil
	})
	d := &recordingDeliverer{}
	notify := NotifyMerged(h.router, d, nil, nil, noChat, nil)
	notify(context.Background(), Merged{VesselName: name, PR: productitems.PR{Repo: "a/b", Number: 1}, FeatureDone: true})
	if d.calls != 0 {
		t.Fatalf("child's final merge delivered a prompt next to the report-up nudge: %q", d.prompt)
	}
	notify(context.Background(), Merged{VesselName: name, PR: productitems.PR{Repo: "a/b", Number: 2}})
	if d.calls != 1 {
		t.Fatalf("child's partial merge delivered %d prompt(s), want 1", d.calls)
	}
}

// roomChannel records what it posts; detached is the one chat id kept in the dashboard.
type roomChannel struct {
	detached string
	posted   []string
}

func (c *roomChannel) Reply(context.Context, moduleapi.ChannelChat, string) error { return nil }

func (c *roomChannel) Notify(_ context.Context, _ moduleapi.ChannelChat, text string) error {
	c.posted = append(c.posted, text)
	return nil
}

func (c *roomChannel) Link(moduleapi.ChannelChat) string { return "" }

func (c *roomChannel) AcceptsDashboard(_ context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	out := make([]bool, len(chats))
	for i, chat := range chats {
		out[i] = chat.ID != "" && chat.ID == c.detached
	}
	return out, nil
}

func TestNotifyMerged_ChannelChat(t *testing.T) {
	for _, tc := range []struct {
		name              string
		detached, watcher bool
	}{
		{"attached owner", false, false},
		{"detached owner", true, false},
		{"attached watcher", false, true},
		{"detached watcher", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, name := setupPR(t, moduleapi.WorkReview, nil)
			uid, err := h.chats.EnsureUser(ctx, name+"@example.com", "PR Tester")
			if err != nil {
				t.Fatal(err)
			}
			id, err := h.chats.EnsureChatBySourceKey(ctx, uid, "room", name, "")
			if err != nil {
				t.Fatal(err)
			}
			ch := &roomChannel{}
			if tc.detached {
				ch.detached = id
			}
			channels := extpoints.NewChannels()
			if err := channels.Claim("example-room", "room", ch); err != nil {
				t.Fatal(err)
			}
			key := func(*poseidonv1alpha1.Vessel, string) (string, string, bool) { return "room", name, true }
			ev := Merged{VesselName: name, PR: productitems.PR{Repo: "a/b", Number: 1}}
			if tc.watcher {
				ev.VesselName, ev.Watchers = "", []productitems.PRWatch{{Vessel: name}}
			}
			NotifyMerged(h.router, nil, channels, h.chats, key, nil)(ctx, ev)

			msgs, err := h.chats.Messages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			posted, recorded := 1, 0
			if tc.detached {
				posted, recorded = 0, 1
			}
			if len(ch.posted) != posted || len(msgs) != recorded {
				t.Fatalf("posted %q, recorded %+v; want %d posted, %d recorded", ch.posted, msgs, posted, recorded)
			}
		})
	}
}

func TestBuildMergedText(t *testing.T) {
	ev := Merged{
		PR:          productitems.PR{Repo: "example-org/poseidon", Number: 7, URL: "https://github.com/example-org/poseidon/pull/7"},
		FeatureDone: true,
	}
	event := buildMergedEventText(ev)
	if !strings.Contains(event, "[example-org/poseidon#7](https://github.com/example-org/poseidon/pull/7) was merged") ||
		!strings.Contains(event, "every PR has landed") {
		t.Fatalf("event text = %q", event)
	}
	chatText := buildMergedChatText(ev)
	if !strings.Contains(chatText, "example-org/poseidon#7 was merged.") ||
		!strings.Contains(chatText, "\nhttps://github.com/example-org/poseidon/pull/7") {
		t.Fatalf("chat text = %q", chatText)
	}

	ev.FeatureDone = false
	if strings.Contains(buildMergedEventText(ev), "landed") || strings.Contains(buildMergedChatText(ev), "landed") {
		t.Fatalf("a partial merge must not claim every PR landed")
	}
}

func TestLinkPR_NotifiesAndConsumesWatchersOnMergeAndClose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		owned   bool
		merged  bool
		opening string
	}{
		{"owned PR merged", true, true, WatchedMergedOpening},
		{"owned PR closed", true, false, WatchedClosedOpening},
		{"unowned PR merged", false, true, WatchedMergedOpening},
		{"unowned PR closed", false, false, WatchedClosedOpening},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, owner := setupPR(t, moduleapi.WorkReview, nil)
			repo := owner + "/r"
			ctx := context.Background()
			if tc.owned {
				seedPRs(t, h, owner, moduleapi.WorkReview, []productitems.PR{
					{Provider: "github", Repo: repo, Number: 19, State: "open", URL: "https://github.com/" + repo + "/pull/19"},
				})
			}
			wName := owner + "-watcher"
			wv := vesWork(wName)
			id, err := h.chats.EnsureUser(ctx, wv.Spec.OwnerEmail, wv.Spec.OwnerName)
			if err != nil {
				t.Fatal(err)
			}
			wv.Spec.OwnerID = id
			if err := h.router.K8s.Create(ctx, wv); err != nil {
				t.Fatal(err)
			}
			if _, err := WatchVessel(ctx, h.router, nil, wv, WatchRequest{Provider: "github", Repo: repo, Number: 19}); err != nil {
				t.Fatal(err)
			}

			d := &recordingDeliverer{}
			notify := NotifyMerged(h.router, d, nil, nil, noChat, nil)
			link := LinkPR(h.router, "", nil, notify)
			ev := moduleapi.PREvent{Provider: "github", Repo: repo, Number: 19, Action: "closed", Merged: tc.merged, URL: "https://github.com/" + repo + "/pull/19"}
			if err := link(ctx, ev); err != nil {
				t.Fatal(err)
			}
			// Re-fire must not notify watchers a second time.
			if err := link(ctx, ev); err != nil {
				t.Fatal(err)
			}
			var gotWatcher []delivery
			for _, del := range d.deliveries {
				if del.vessel == wName {
					gotWatcher = append(gotWatcher, del)
				}
			}
			if len(gotWatcher) != 1 {
				t.Fatalf("watcher notified %d time(s), want 1: %+v", len(gotWatcher), d.deliveries)
			}
			if !strings.HasPrefix(gotWatcher[0].prompt, tc.opening) {
				t.Errorf("watcher prompt = %q, want prefix %q", gotWatcher[0].prompt, tc.opening)
			}
			if left, err := Watchers(ctx, h.router, "github", repo, 19, Target{}); err != nil || len(left) != 0 {
				t.Fatalf("watches left after terminal event = %+v (err=%v), want empty", left, err)
			}
		})
	}
}
