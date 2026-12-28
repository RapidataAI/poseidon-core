package agentapi

import (
	"cmp"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type enqueued struct{ vessel, prompt, source, sessionKey string }

type fakePrompter struct {
	got []enqueued
	err error
}

func (f *fakePrompter) EnqueuePanePrompt(_ context.Context, name, sessionKey, prompt, source string) error {
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, enqueued{name, prompt, source, sessionKey})
	return nil
}

func testChatPoint(rec *fakeActions, prompts *fakePrompter) *ChatPoint {
	v := vesForked("session-x", "secret", "chat-1")
	return &ChatPoint{Rec: rec, Prompts: prompts,
		Vessel: func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
			if name != v.Name {
				return nil, errors.New("not found")
			}
			return v, nil
		}}
}

func isPoll(t string) bool { return strings.HasPrefix(t, "POLL CLOSED: ") }

// Inject refuses a prompt its relay would not recognise as an echo, or a Shown that does not say
// what the chat shows; otherwise it records that first and queues the prompt only once it is recorded.
func TestInjectRecordsWhatTheChatShowsThenQueues(t *testing.T) {
	note := moduleapi.ChatAction{Kind: "poll.closed", URL: "/polls/1"}
	ada := moduleapi.Person{ID: "u-ada", Email: "ada@x", Name: "Ada"}
	closed := "POLL CLOSED: 3 votes"
	for _, tc := range []struct {
		name, owner, relay, prompt, session string
		shown                               moduleapi.Shown
		rowsErr, enqueueErr                 error
		noRow, canceled                     bool
		wantErr                             bool
		wantQueued                          bool
		wantNoted, wantPosted               []string
	}{
		{name: "note", shown: moduleapi.ShowNote("Closed the poll.", note), wantQueued: true,
			wantNoted: []string{"dashboard|chat-1|Closed the poll."}},
		{name: "turns in order", wantQueued: true, shown: moduleapi.Said(
			moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"},
			moduleapi.Turn{Origin: moduleapi.OriginReview, From: moduleapi.Person{Name: "octocat"}, Text: "+1"}),
			wantPosted: []string{"chat-1|review|Ada|why?", "chat-1|review|octocat|+1"}},
		{name: "unshown", shown: moduleapi.Unshown("a card shows it"), wantQueued: true},
		{name: "a turn with a link note", wantQueued: true,
			shown:      moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"}).WithNote("Open", note),
			wantPosted: []string{"chat-1|review|Ada|why?"}, wantNoted: []string{"dashboard|chat-1|Open"}},
		{name: "unshown with a note", wantErr: true, shown: moduleapi.Unshown("r").WithNote("x", note)},
		{name: "unrecognised prompt", prompt: "Please tally the poll", shown: moduleapi.ShowNote("x", note), wantErr: true},
		{name: "another owner's relay", owner: "core", shown: moduleapi.Unshown("r"), wantErr: true},
		{name: "undeclared relay", relay: "nope", shown: moduleapi.Unshown("r"), wantErr: true},
		{name: "zero shown", wantErr: true},
		{name: "a chat with no row queues nothing", noRow: true, wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"})},
		{name: "a caller already gone queues nothing", canceled: true, wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"})},
		{name: "a session the vessel does not host queues nothing", session: "unregistered", wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"})},
		{name: "blank turn", wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: " "})},
		{name: "anonymous turn", wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, Text: "hi"})},
		{name: "unknown origin", wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: "vcs", From: ada, Text: "hi"})},
		{name: "recording fails, nothing queued", rowsErr: errors.New("db down"), wantErr: true,
			shown: moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"})},
		{name: "enqueue fails after recording", enqueueErr: errors.New("vessel gone"), wantErr: true,
			shown:      moduleapi.Said(moduleapi.Turn{Origin: moduleapi.OriginReview, From: ada, Text: "why?"}),
			wantPosted: []string{"chat-1|review|Ada|why?"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, prompts, rows := &fakeActions{}, &fakePrompter{err: tc.enqueueErr}, &fakeRows{err: tc.rowsErr, missing: tc.noRow}
			cp := testChatPoint(rec, prompts)
			cp.Rows = rows
			if err := cp.AddRelay("polls", "polls", isPoll); err != nil {
				t.Fatal(err)
			}
			owner, relay, prompt := cmp.Or(tc.owner, "polls"), cmp.Or(tc.relay, "polls"), cmp.Or(tc.prompt, closed)
			to := moduleapi.ChatRef{Vessel: "session-x", SessionKey: cmp.Or(tc.session, "chat-1")}
			ctx, cancel := context.WithCancel(context.Background())
			if tc.canceled {
				cancel()
			}
			defer cancel()
			err := cp.Inject(ctx, owner, to, relay, prompt, tc.shown)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if queued := len(prompts.got) == 1; queued != tc.wantQueued {
				t.Fatalf("queued %+v, want queued %v", prompts.got, tc.wantQueued)
			}
			var noted []string
			for _, n := range rec.got {
				noted = append(noted, n.key+"|"+n.text)
			}
			if !slices.Equal(noted, tc.wantNoted) || !slices.Equal(rows.posted, tc.wantPosted) {
				t.Fatalf("noted %v posted %v, want %v and %v", noted, rows.posted, tc.wantNoted, tc.wantPosted)
			}
		})
	}
}

// The tailer drops a declared relay's echo as it drops core's framed prompts; a
// matcher that panics matches nothing.
func TestRelayEchoIncludesDeclaredRelays(t *testing.T) {
	prompts := &fakePrompter{}
	cp := &ChatPoint{Prompts: prompts}
	h := &ChatStreamHandler{Relays: cp}
	if h.isRelayPromptEcho("", "", "POLL CLOSED: 3 votes") {
		t.Fatal("matched before any relay was declared")
	}
	if err := cp.AddRelay("polls", "polls", isPoll); err != nil {
		t.Fatal(err)
	}
	if err := cp.AddRelay("bad", "bad", func(string) bool { panic("bug") }); err != nil {
		t.Fatal(err)
	}
	if !h.isRelayPromptEcho("", "", "  POLL CLOSED: 3 votes\n") || !h.isRelayPromptEcho("", "", prMergedOpening+"x") {
		t.Fatal("a declared relay's echo or a core one was kept")
	}
	if h.isRelayPromptEcho("", "", "did the poll close?") {
		t.Fatal("a typed turn was dropped")
	}
	if !h.isRelayPromptEcho("v-1", "", "POLL CLOSED: 3 votes") {
		t.Fatal("a declared relay's echo was not recognised across replicas")
	}
	if err := cp.Inject(context.Background(), "polls", moduleapi.ChatRef{Vessel: "v-1"}, "polls", "POLL CLOSED: 3 votes",
		moduleapi.Unshown("test")); err != nil {
		t.Fatal(err)
	}
	cp.Withdraw("polls")
	if !h.isRelayPromptEcho("v-1", "v-1", "  POLL CLOSED: 3 votes\n") {
		t.Fatal("a recorded relay injection was not recognised after Withdraw")
	}
	if h.isRelayPromptEcho("v-2", "v-2", "POLL CLOSED: 3 votes") {
		t.Fatal("a receipt leaked across vessels")
	}
	if err := cp.AddRelay("polls", "polls", isPoll); err != nil {
		t.Fatal(err)
	}
	if err := cp.AddRelay("other", "polls", isPoll); err == nil {
		t.Fatal("a relay name was declared twice")
	}
	if (&ChatStreamHandler{}).isRelayPromptEcho("", "", "POLL CLOSED: 3 votes") {
		t.Fatal("a handler without relays matched one")
	}
}

// A kind prefix belongs to one owner: core's are taken from the start.
func TestKindPrefixesHaveOneOwner(t *testing.T) {
	cp := &ChatPoint{}
	for _, bad := range [][]string{{"pack"}, {"pr"}, {""}, {"poll.closed"}, {" poll"}} {
		if err := cp.ClaimKinds("polls", bad...); err == nil {
			t.Errorf("claimed %q", bad)
		}
	}
	if err := cp.ClaimKinds("polls", "poll", "vote"); err != nil {
		t.Fatal(err)
	}
	if err := cp.ClaimKinds("polls", "poll"); err != nil {
		t.Fatalf("an owner re-claiming its own prefix: %v", err)
	}
	if err := cp.CheckKinds("surveys", "vote"); err == nil {
		t.Fatal("two owners hold vote")
	}
	if !cp.Claims("polls", "poll.closed") || !cp.Claims("polls", "vote") || cp.Claims("surveys", "poll.closed") ||
		cp.Claims("polls", "pack.publish") || !cp.Claims(OwnerCore, "pack.publish") {
		t.Fatal("Claims disagrees with the claims made")
	}
}

// Core's prefixes cover every action kind chatstore defines, so no module can claim one.
func TestCoreChatKindsCoverChatstore(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../chatstore/store.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if !strings.HasPrefix(name.Name, "Action") || i >= len(spec.Values) {
				continue
			}
			if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				v, _ := strconv.Unquote(lit.Value)
				kinds = append(kinds, v)
			}
		}
		return true
	})
	if len(kinds) < 10 {
		t.Fatalf("found only %v in chatstore", kinds)
	}
	for _, k := range kinds {
		if !slices.Contains(moduleapi.CoreChatKinds(), kindPrefix(k)) {
			t.Errorf("chatstore action %q: add %q to moduleapi.CoreChatKinds()", k, kindPrefix(k))
		}
	}
}

// Withdraw frees one owner's prefixes and relays and leaves everyone else's; a nil point
// withdraws nothing.
func TestWithdrawDropsOnlyThatOwnersClaims(t *testing.T) {
	cp := testChatPoint(&fakeActions{}, &fakePrompter{})
	if err := cp.ClaimKinds("polls", "poll", "ballot"); err != nil {
		t.Fatal(err)
	}
	if err := cp.ClaimKinds("boards", "board-note"); err != nil {
		t.Fatal(err)
	}
	for owner, name := range map[string]string{"polls": "polls", "boards": "boards", OwnerCore: "runs"} {
		if err := cp.AddRelay(owner, name, func(t string) bool { return strings.HasPrefix(t, name+": ") }); err != nil {
			t.Fatal(err)
		}
	}
	cp.Withdraw("polls")
	if cp.Claims("polls", "poll.vote") || cp.Claims("polls", "ballot.cast") || cp.IsRelayEcho("polls: 3") {
		t.Fatal("the withdrawn owner kept a claim or relay")
	}
	if !cp.Claims("boards", "board-note.x") || !cp.IsRelayEcho("boards: x") ||
		!cp.Claims(OwnerCore, "pack.publish") || !cp.IsRelayEcho("runs: x") {
		t.Fatal("withdrawing one owner touched another's")
	}
	if err := cp.ClaimKinds("ballots", "ballot"); err != nil {
		t.Fatalf("a withdrawn prefix is still held: %v", err)
	}
	var none *ChatPoint
	none.Withdraw("polls")
}

type fakeRows struct {
	err      error
	missing  bool
	quiet    map[string]time.Duration
	surfaced []string
	unread   []string
	posted   []string
	done     []string
}

func (f *fakeRows) AppendBySourceKey(_ context.Context, _, key string, in chatstore.AppendInput) (bool, error) {
	if f.err != nil || f.missing {
		return false, f.err
	}
	f.posted = append(f.posted, key+"|"+in.Origin+"|"+in.Sender+"|"+in.Text)
	return true, nil
}

func (f *fakeRows) ArchiveQuiet(_ context.Context, quiet map[string]time.Duration) (int64, error) {
	f.quiet = quiet
	return int64(len(quiet)), nil
}

func (f *fakeRows) Surface(_ context.Context, id string) error {
	f.surfaced = append(f.surfaced, id)
	return nil
}

func (f *fakeRows) MarkUnreadSince(_ context.Context, id, userEmail string, _ time.Time) error {
	f.unread = append(f.unread, id+" "+userEmail)
	return nil
}

func (f *fakeRows) MarkDone(_ context.Context, id string, done bool) error {
	f.done = append(f.done, id+" "+strconv.FormatBool(done))
	return nil
}

// Archiving, surfacing, marking unread and marking done go to the chat rows for core and modules alike;
// without rows, or on a nil point, they answer errUnwired.
func TestChatRowsGoThroughThePoint(t *testing.T) {
	ctx := context.Background()
	rows := &fakeRows{}
	cp := testChatPoint(&fakeActions{}, &fakePrompter{})
	cp.Rows = rows
	if n, err := cp.ArchiveQuiet(ctx, map[string]time.Duration{"c1": time.Hour}); n != 1 || err != nil ||
		rows.quiet["c1"] != time.Hour {
		t.Fatalf("ArchiveQuiet = %d, %v; rows saw %v", n, err, rows.quiet)
	}
	if err := cp.Surface(ctx, "c2"); err != nil || !slices.Equal(rows.surfaced, []string{"c2"}) {
		t.Fatalf("Surface = %v; rows saw %v", err, rows.surfaced)
	}
	if err := cp.MarkUnreadSince(ctx, "c3", "a@x", time.Now()); err != nil || !slices.Equal(rows.unread, []string{"c3 a@x"}) {
		t.Fatalf("MarkUnreadSince = %v; rows saw %v", err, rows.unread)
	}
	if err := cp.MarkDone(ctx, "c4", true); err != nil || !slices.Equal(rows.done, []string{"c4 true"}) {
		t.Fatalf("MarkDone = %v; rows saw %v", err, rows.done)
	}
	if err := cp.AddRelay("chat-channel", "chat", func(s string) bool { return strings.HasPrefix(s, "[Reply from ") }); err != nil {
		t.Fatalf("AddRelay rejected channel relay %q: %v", "chat", err)
	}
	for _, bad := range []struct {
		name  string
		match func(string) bool
	}{
		{"web", isPoll},
		{"resume", isPoll},
		{"broad", func(string) bool { return true }},
		{"empty", func(s string) bool { return s == "" }},
	} {
		if err := cp.AddRelay("mod", bad.name, bad.match); err == nil {
			t.Errorf("AddRelay accepted bad relay %q", bad.name)
		}
	}
	for _, p := range []*ChatPoint{nil, testChatPoint(&fakeActions{}, &fakePrompter{})} {
		if _, err := p.ArchiveQuiet(ctx, nil); !errors.Is(err, errUnwired) {
			t.Fatalf("ArchiveQuiet without rows = %v", err)
		}
		if err := p.Surface(ctx, "c"); !errors.Is(err, errUnwired) {
			t.Fatalf("Surface without rows = %v", err)
		}
		if err := p.MarkUnreadSince(ctx, "c", "a@x", time.Now()); !errors.Is(err, errUnwired) {
			t.Fatalf("MarkUnreadSince without rows = %v", err)
		}
		if err := p.MarkDone(ctx, "c", true); !errors.Is(err, errUnwired) {
			t.Fatalf("MarkDone without rows = %v", err)
		}
	}
}

// fakeForkRows holds the source chats a fork may start from and what forking wrote.
type fakeForkRows struct {
	chats  map[string]chatstore.ChatRecord // by external key
	writes []string
}

func (f *fakeForkRows) ChatBySourceKey(_ context.Context, _, key string) (chatstore.ChatRecord, bool, error) {
	c, ok := f.chats[key]
	return c, ok, nil
}

func (f *fakeForkRows) EnsureChatOnVessel(_ context.Context, author, _, key, vessel, title string) (string, error) {
	f.writes = append(f.writes, "chat "+author+" "+key+" "+vessel+" "+title)
	return "cht_new", nil
}

func (f *fakeForkRows) SetChatParent(_ context.Context, child, parent string) error {
	f.writes = append(f.writes, "parent "+child+" "+parent)
	return nil
}

func (f *fakeForkRows) SetChatUnlisted(_ context.Context, id string, unlisted bool) error {
	f.writes = append(f.writes, "unlisted "+id+" "+strconv.FormatBool(unlisted))
	return nil
}

type fakeForkSessions struct{ from []string }

func (f *fakeForkSessions) NewForkChat(_ context.Context, vessel, source, anchor string) (string, error) {
	f.from = append(f.from, vessel+"/"+source+"@"+anchor)
	return "cht_new", nil
}

func (f *fakeForkSessions) SetChatModel(_ context.Context, _, session, model string) error {
	f.from = append(f.from, "model "+session+" "+model)
	return nil
}

func (f *fakeForkSessions) SetChatEffort(_ context.Context, _, session string, e poseidonv1alpha1.VesselEffort) error {
	f.from = append(f.from, "effort "+session+" "+string(e))
	return nil
}

// A fork continues a chat on its vessel, by its author, nested under it, on the same model and
// effort; a chat with no session its harness can fork is refused.
func TestForkOpensANestedChatOnTheSourcesVessel(t *testing.T) {
	agentstest.Declare(t, agents.New(), nil)
	ctx := context.Background()
	rows := &fakeForkRows{chats: map[string]chatstore.ChatRecord{
		"chat-1": {ID: "cht_main", AuthorID: "u-ana@x", AuthorEmail: "ana@x", Title: "Bump the cap"},
	}}
	sessions := &fakeForkSessions{}
	cp := testChatPoint(&fakeActions{}, &fakePrompter{})
	v, _ := cp.Vessel(ctx, "session-x")
	v.SetModel("chat-1", "pane-small")
	cp.Forks = &ChatForks{Sessions: sessions, Rows: rows}
	got, err := cp.Fork(ctx, moduleapi.ChatRef{Vessel: "session-x", SessionKey: "chat-1"}, moduleapi.ForkOptions{Unlisted: true})
	want := moduleapi.Forked{ChatRef: moduleapi.ChatRef{Vessel: "session-x", SessionKey: "cht_new"}, ChatID: "cht_new", SourceChatID: "cht_main"}
	if err != nil || got != want || !slices.Equal(sessions.from, []string{"session-x/chat-1@", "model cht_new pane-small"}) ||
		!slices.Equal(rows.writes, []string{"chat u-ana@x cht_new session-x Bump the cap", "unlisted cht_new true", "parent cht_new cht_main"}) {
		t.Fatalf("Fork = %+v, %v; sessions %v, rows %v", got, err, sessions.from, rows.writes)
	}
	rows.chats["chat-1"] = chatstore.ChatRecord{ID: "cht_main", AuthorEmail: "ana@x", Archived: true}
	for _, from := range []moduleapi.ChatRef{{Vessel: "session-x", SessionKey: "chat-1"}, {Vessel: "session-x"}} {
		if _, err := cp.Fork(ctx, from, moduleapi.ForkOptions{}); !errors.Is(err, moduleapi.ErrNotForkable) {
			t.Fatalf("Fork of %+v = %v, want ErrNotForkable", from, err)
		}
	}
	if _, err := testChatPoint(&fakeActions{}, &fakePrompter{}).Fork(ctx, moduleapi.ChatRef{Vessel: "session-x"}, moduleapi.ForkOptions{}); !errors.Is(err, errUnwired) {
		t.Fatalf("Fork without forks = %v", err)
	}
}

type uploadRows map[string]chatstore.Attachment

func (u uploadRows) GetAttachment(_ context.Context, id string) (chatstore.Attachment, bool, error) {
	a, ok := u[id]
	return a, ok, nil
}

func (u uploadRows) OpenAttachment(context.Context, chatstore.Attachment) (io.ReadCloser, bool, error) {
	return io.NopCloser(strings.NewReader("X")), true, nil
}

// A module reads only the uploads of the person it acts for.
func TestUploadIsOnlyTheUploaders(t *testing.T) {
	c := &ChatPoint{Uploads: uploadRows{"a1": {ID: "a1", AuthorID: "u1", Mime: "image/png", Filename: "x.png"}}}
	for _, tc := range []struct {
		name, user, id string
		want           string
	}{
		{"the uploader", "u1", "a1", "X"},
		{"someone else", "u2", "a1", ""},
		{"no user", "", "a1", ""},
		{"no such upload", "u1", "a2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.Upload(context.Background(), tc.user, tc.id)
			if string(got.Data) != tc.want || (tc.want == "") != errors.Is(err, moduleapi.ErrNoUpload) {
				t.Fatalf("Upload = %q, %v", got.Data, err)
			}
		})
	}
}
