package modhost

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type queued struct{ vessel, prompt, source string }

type fakePrompts struct{ got []queued }

func (f *fakePrompts) EnqueuePanePrompt(_ context.Context, name, _, prompt, source string) error {
	f.got = append(f.got, queued{name, prompt, source})
	return nil
}

func isTally(t string) bool { return strings.HasPrefix(t, "TALLY ") }

// A module's notes post only under the kinds it claimed — through PostNote, its
// describers, Note and Inject alike — and its relays join the tailer's echo check.
func TestModuleChatsPostOnlyClaimedKinds(t *testing.T) {
	chats, prompts := &fakeChats{}, &fakePrompts{}
	ves := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-a", Annotations: map[string]string{
		vessel.ChatSessionAnnotationPrefix + "chat-1": chatsession.DashboardChatSpace + "|chat-1"}},
	}
	cp := &agentapi.ChatPoint{Rec: chats, Prompts: prompts,
		Vessel: func(context.Context, string) (*poseidonv1alpha1.Vessel, error) { return ves, nil }}

	var polls moduleapi.Host
	mod := func(id, kind string) moduleapi.Module {
		return fakeModule{man: manifest(id, moduleapi.Paths{Agent: []string{"/agent/" + id}}), provision: func(h moduleapi.Host) error {
			h.Chats().Kinds(kind)
			h.Agent().Handle("/agent/"+id, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.Agent().PostNote(r, "", "in handler", moduleapi.ChatAction{Kind: r.URL.Query().Get("kind")})
				_, _ = io.WriteString(w, "{}")
			}), moduleapi.Noted(func(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
				return "described", moduleapi.ChatAction{Kind: c.Query.Get("kind")}, true
			}))
			if id == "polls" {
				h.Chats().Relay("polls", isTally)
				polls = h
			}
			return nil
		}}
	}
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{
		mod("polls", "poll"), mod("grabby", "pack"), mod("copycat", "poll"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Chats: cp})
	for id, want := range map[string]Status{"polls": StatusOK, "grabby": StatusFailed, "copycat": StatusFailed} {
		if got := h.byID[id].status(); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	mux := http.NewServeMux()
	agent := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(agentapi.WithVessel(r.Context(), ves)))
		})
	}
	pass := func(next http.Handler) http.Handler { return next }
	h.Mount(mux, Surfaces{Dashboard: pass, Agent: agent, Notes: &agentapi.ActionNotes{Chats: chats}})

	serve(mux, "POST", "/agent/polls?kind=poll.vote", map[string]string{agentapi.SessionHeader: "chat-1"})
	serve(mux, "POST", "/agent/polls?kind=run.approved", map[string]string{agentapi.SessionHeader: "chat-1"})
	ctx, to := context.Background(), moduleapi.ChatRef{Vessel: "session-a", SessionKey: "chat-1"}
	polls.Chats().Note(ctx, to, "noted", moduleapi.ChatAction{Kind: "poll.closed"})
	polls.Chats().Note(ctx, to, "not mine", moduleapi.ChatAction{Kind: "notes.edit"})
	if err := polls.Chats().Inject(ctx, to, "polls", "TALLY 3 votes", moduleapi.ShowNote("injected", moduleapi.ChatAction{Kind: "poll.tally"})); err != nil {
		t.Fatal(err)
	}
	if err := polls.Chats().Inject(ctx, to, "polls", "please tally", moduleapi.Unshown("test")); !errors.Is(err, agentapi.ErrUnrecognisedPrompt) {
		t.Fatalf("an unrecognised prompt was injected: %v", err)
	}
	if err := polls.Chats().Inject(ctx, to, "polls", "TALLY 4", moduleapi.ShowNote("wrong kind", moduleapi.ChatAction{Kind: "mcp.applied"})); err == nil {
		t.Fatal("an inject noted under a kind the module never claimed")
	}

	var texts []string
	for _, r := range chats.got {
		texts = append(texts, r.text+"/"+r.kind)
	}
	want := "in handler/poll.vote described/poll.vote noted/poll.closed injected/poll.tally"
	if strings.Join(texts, " ") != want {
		t.Fatalf("notes = %v, want %s", texts, want)
	}
	if len(prompts.got) != 1 || prompts.got[0] != (queued{"session-a", "TALLY 3 votes", "polls"}) {
		t.Fatalf("queued %+v", prompts.got)
	}
	if !cp.IsRelayEcho("TALLY 3 votes") {
		t.Fatal("the module's relay is not part of the echo check")
	}
}

// A module failing after its chats were committed gives them back, as its other seams
// do: its notes are dropped, its relay no longer marks echoes, and core keeps its own.
func TestAFailedModuleWithdrawsItsChatKindsAndRelays(t *testing.T) {
	chats, prompts := &fakeChats{}, &fakePrompts{}
	ves := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-a", Annotations: map[string]string{
		vessel.ChatSessionAnnotationPrefix + "chat-1": chatsession.DashboardChatSpace + "|chat-1"}},
	}
	cp := &agentapi.ChatPoint{Rec: chats, Prompts: prompts,
		Vessel: func(context.Context, string) (*poseidonv1alpha1.Vessel, error) { return ves, nil }}
	if err := cp.AddRelay(agentapi.OwnerCore, "runs", func(t string) bool { return strings.HasPrefix(t, "RUN ") }); err != nil {
		t.Fatal(err)
	}

	var polls moduleapi.Host
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{
		fakeModule{man: manifest("polls", dash("/api/polls")), provision: func(h moduleapi.Host) error {
			h.Chats().Kinds("poll")
			h.Chats().Relay("polls", isTally)
			polls = h
			return nil
		}},
		fakeModule{man: manifest("refused", dash("/api/refused")), provision: func(h moduleapi.Host) error {
			h.Chats().Relay("refused", func(t string) bool { return strings.HasPrefix(t, "REFUSED ") })
			return errors.New("refused")
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Chats: cp})
	if !cp.Claims("polls", "poll.vote") || !cp.IsRelayEcho("TALLY 1") {
		t.Fatal("the module's kinds and relay were not committed")
	}
	if cp.IsRelayEcho("REFUSED 1") {
		t.Fatal("a module that failed to provision declared its relay")
	}
	pass := func(next http.Handler) http.Handler { return next }
	h.Mount(http.NewServeMux(), Surfaces{Dashboard: pass, Agent: pass,
		Notes: &agentapi.ActionNotes{Chats: chats}, Core: []string{"/api/polls/"}})
	if h.byID["polls"].status() != StatusFailed {
		t.Fatalf("polls = %s, want failed at mount", h.byID["polls"].status())
	}

	ctx, to := context.Background(), moduleapi.ChatRef{Vessel: "session-a", SessionKey: "chat-1"}
	polls.Chats().Note(ctx, to, "closed", moduleapi.ChatAction{Kind: "poll.closed"})
	if err := polls.Chats().Inject(ctx, to, "polls", "TALLY 2", moduleapi.Unshown("test")); err == nil {
		t.Fatal("a failed module injected through its withdrawn relay")
	}
	if len(chats.got) != 0 || len(prompts.got) != 0 {
		t.Fatalf("a failed module posted %+v and queued %+v", chats.got, prompts.got)
	}
	if cp.Claims("polls", "poll.vote") || cp.IsRelayEcho("TALLY 1") {
		t.Fatal("a failed module still holds its kind or relay")
	}
	if !cp.Claims(agentapi.OwnerCore, "pack.publish") || !cp.IsRelayEcho("RUN 7 approved") {
		t.Fatal("core's own kinds or relay went with the module's")
	}
}

type recordRows struct{ quiet map[string]time.Duration }

func (r *recordRows) ArchiveQuiet(_ context.Context, quiet map[string]time.Duration) (int64, error) {
	r.quiet = quiet
	return int64(len(quiet)), nil
}
func (*recordRows) Surface(context.Context, string) error { return nil }
func (*recordRows) MarkUnreadSince(context.Context, string, string, time.Time) error {
	return nil
}
func (*recordRows) MarkDone(context.Context, string, bool) error { return nil }
func (*recordRows) AppendBySourceKey(context.Context, string, string, chatstore.AppendInput) (bool, error) {
	return true, nil
}

// ArchiveQuiet spares what a running module's keeper keeps; a failing keeper archives nothing,
// and a disabled module's keeper is not asked.
func TestArchiveQuietAsksTheKeepers(t *testing.T) {
	keeper := func(id string, keep moduleapi.ChatKeeper) moduleapi.Module {
		return fakeModule{man: manifest(id, moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
			h.Chats().Keep(keep)
			return nil
		}}
	}
	keepPinned := func(_ context.Context, ids []string) ([]string, error) {
		return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id != "pinned" }), nil
	}
	failing := func(context.Context, []string) ([]string, error) { return nil, errors.New("down") }
	quietChats := map[string]time.Duration{"pinned": time.Hour, "quiet": time.Hour}
	cases := map[string]struct {
		mods     []moduleapi.Module
		disabled []string
		want     []string
		fails    bool
	}{
		"no keeper":         {want: []string{"pinned", "quiet"}},
		"a keeper":          {mods: []moduleapi.Module{keeper("alpha", keepPinned)}, want: []string{"quiet"}},
		"a failing keeper":  {mods: []moduleapi.Module{keeper("alpha", keepPinned), keeper("broken", failing)}, fails: true},
		"a disabled keeper": {mods: []moduleapi.Module{keeper("broken", failing)}, disabled: []string{"broken"}, want: []string{"pinned", "quiet"}},
	}
	for name, tc := range cases {
		rows := &recordRows{}
		var asker moduleapi.Host
		mods := append([]moduleapi.Module{fakeModule{man: manifest("beta", moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
			asker = h
			return nil
		}}}, tc.mods...)
		h, err := newListed(Config{Log: quiet, Modules: mods, Getenv: env(map[string]string{unlisted: strings.Join(tc.disabled, ",")})})
		if err != nil {
			t.Fatal(err)
		}
		h.Provision(context.Background(), Services{Chats: &agentapi.ChatPoint{Rows: rows}})
		_, err = asker.Chats().ArchiveQuiet(context.Background(), quietChats)
		if got := slices.Sorted(maps.Keys(rows.quiet)); (err != nil) != tc.fails || !slices.Equal(got, tc.want) {
			t.Errorf("%s: archived %v (err %v), want %v (fails %v)", name, got, err, tc.want, tc.fails)
		}
	}
}

type stubForkSessions struct{}

func (stubForkSessions) NewForkChat(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (stubForkSessions) SetChatModel(context.Context, string, string, string) error { return nil }
func (stubForkSessions) SetChatEffort(context.Context, string, string, poseidonv1alpha1.VesselEffort) error {
	return nil
}

type stubForkRows struct{}

func (stubForkRows) ChatBySourceKey(context.Context, string, string) (chatstore.ChatRecord, bool, error) {
	return chatstore.ChatRecord{}, false, nil
}
func (stubForkRows) EnsureChatOnVessel(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (stubForkRows) SetChatParent(context.Context, string, string) error { return nil }
func (stubForkRows) SetChatUnlisted(context.Context, string, bool) error { return nil }

func TestModuleChatsForkStripsCallerContextValues(t *testing.T) {
	type traceKey struct{}
	sentinel := errors.New("vessel-lookup-reached")
	var called bool
	var seenVal any
	var asker moduleapi.Host
	mod := fakeModule{man: manifest("forker", moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
		asker = h
		return nil
	}}
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{mod}, Getenv: env(nil)})
	if err != nil {
		t.Fatal(err)
	}
	cp := &agentapi.ChatPoint{
		Forks: &agentapi.ChatForks{
			Sessions: stubForkSessions{},
			Rows:     stubForkRows{},
		},
		Vessel: func(ctx context.Context, _ string) (*poseidonv1alpha1.Vessel, error) {
			called = true
			seenVal = ctx.Value(traceKey{})
			return nil, sentinel
		},
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Chats: cp})
	ctx := context.WithValue(context.Background(), traceKey{}, "httptrace-callback")
	_, err = asker.Chats().Fork(ctx, moduleapi.ChatRef{Vessel: "ves-1"}, moduleapi.ForkOptions{})
	if !called || !errors.Is(err, sentinel) {
		t.Fatalf("Fork did not reach Vessel lookup: called=%v err=%v", called, err)
	}
	if seenVal != nil {
		t.Fatalf("caller context value leaked into Chats().Fork Vessel lookup: %v", seenVal)
	}
}
