package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// fakeRecorder is an in-memory chatRecorder that captures the dashboard reply
// path without a database. recent seeds what RecentMessages returns, so the
// user-turn dedup can be exercised.
type fakeRecorder struct {
	appended []struct {
		role, author, origin, text, transcriptUUID string
		usage                                      *chatstore.MsgUsage
	}
	chatKeys []struct{ source, externalKey string }
	// rows are the chats ChatIDBySourceKey finds, by source + "/" + key.
	rows   map[string]string
	recent []chatstore.Msg
	// anchored records the SetMessageTranscriptUUID backfills, keyed by seq — how
	// a dashboard-recorded prompt learns which transcript record it was.
	anchored map[int64]string
}

// testChannel carries chats of the unlabeled source: it delivers only when delivers, and lets the dashboard
// send into the chats detached names; failDetached fails that lookup.
type testChannel struct {
	delivers     bool
	detached     []string
	failDetached bool
	refuses      bool
}

func (c testChannel) Reply(context.Context, moduleapi.ChannelChat, string) error {
	if !c.delivers {
		return moduleapi.ErrNoChannel
	}
	if c.refuses {
		return errors.New("the channel refused it")
	}
	return nil
}

func (c testChannel) Notify(ctx context.Context, chat moduleapi.ChannelChat, text string) error {
	return c.Reply(ctx, chat, text)
}

func (testChannel) Link(moduleapi.ChannelChat) string { return "" }

func (c testChannel) AcceptsDashboard(_ context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	if c.failDetached {
		return nil, errors.New("detached lookup failed")
	}
	out := make([]bool, len(chats))
	for i, chat := range chats {
		out[i] = chat.ID != "" && slices.Contains(c.detached, chat.ID)
	}
	return out, nil
}

// externalChannels is a registry whose unlabeled-source channel delivers when delivers.
func externalChannels(t *testing.T, delivers bool, detached ...string) *extpoints.Channels {
	t.Helper()
	c := extpoints.NewChannels()
	if err := c.Claim("example-chat", chatsession.UnlabeledSource, testChannel{delivers: delivers, detached: detached}); err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeRecorder) ChatIDBySourceKey(_ context.Context, source, externalKey string) (string, error) {
	return f.rows[source+"/"+externalKey], nil
}
func (f *fakeRecorder) EnsureChatBySourceKey(_ context.Context, _, source, externalKey, _ string) (string, error) {
	f.chatKeys = append(f.chatKeys, struct{ source, externalKey string }{source, externalKey})
	return "00000000-0000-0000-0000-000000000002", nil
}
func (f *fakeRecorder) Append(_ context.Context, _ string, in chatstore.AppendInput) (int64, error) {
	return f.record(in.Role, in.AuthorID, in.Origin, in.Text, in.Usage, in.TranscriptUUID)
}
func (f *fakeRecorder) SetMessageTranscriptUUID(_ context.Context, _ string, seq int64, transcriptUUID string) error {
	if f.anchored == nil {
		f.anchored = map[int64]string{}
	}
	f.anchored[seq] = transcriptUUID
	return nil
}
func (f *fakeRecorder) record(role, author, origin, text string, usage *chatstore.MsgUsage, transcriptUUID string) (int64, error) {
	f.appended = append(f.appended, struct {
		role, author, origin, text, transcriptUUID string
		usage                                      *chatstore.MsgUsage
	}{role, author, origin, text, transcriptUUID, usage})
	return int64(len(f.appended)), nil
}
func (f *fakeRecorder) RecentMessages(_ context.Context, _ string, _ int32) ([]chatstore.Msg, error) {
	return f.recent, nil
}

func streamReq(t *testing.T, vesselName, token, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/agent/chat/stream", bytes.NewReader([]byte(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(VesselHeader, vesselName)
	return r
}

// A streamed message is a liveness signal, so it refreshes the idle timer even with no chat thread
// (the heartbeat lands before the destination check), or a long autonomous turn gets reaped.
func TestChatStream_RefreshesIdleTimer(t *testing.T) {
	for _, v := range []*poseidonv1alpha1.Vessel{ves("t-abc", "t-abc-auth"), vesNoChat("t-abc", "t-abc-auth")} {
		h := newHarness(t, v, sec("t-abc-auth", "good-token"))
		handler := &ChatStreamHandler{Channels: externalChannels(t, true), Router: h.router}
		body, _ := json.Marshal(StreamRequest{Text: "still working on it"})
		w := httptest.NewRecorder()
		h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "t-abc", "good-token", string(body)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
		}
		if readActivity(t, h.client, "t-abc").Status.LastActivityTime == nil {
			t.Fatalf("stream on %v did not refresh lastActivityTime", v.Annotations)
		}
	}
}

// Empty text is a 400; a relay with nowhere to go (an unregistered key, a user turn or command
// output off the dashboard) is a 204 no-op so the pod tailer advances past it.
func TestChatRelays_RefusedOrSkipped(t *testing.T) {
	h := newHarness(t, ves("t-abc", "t-abc-auth"), sec("t-abc-auth", "good-token"),
		vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com"), sec("session-abc123-auth", "dash-token"),
		vesNoChat("t-orphan", "t-orphan-auth"), sec("t-orphan-auth", "orphan-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, true), ChatStore: rec}
	for _, tc := range []struct {
		name          string
		serve         http.HandlerFunc
		vessel, token string
		req           StreamRequest
		want          int
	}{
		{"empty reply", handler.HandleStream, "t-abc", "good-token", StreamRequest{}, http.StatusBadRequest},
		{"empty command output", handler.HandleCommandOutput, "session-abc123", "dash-token", StreamRequest{}, http.StatusBadRequest},
		{"unknown session key", handler.HandleStream, "t-orphan", "orphan-token", StreamRequest{Text: "orphan", SessionKey: "chat-deadbeef"}, http.StatusNoContent},
		{"unregistered dashboard key on stream", handler.HandleStream, "session-abc123", "dash-token", StreamRequest{Text: "spoofed", SessionKey: "other-vessel"}, http.StatusNoContent},
		{"unregistered dashboard key on user message", handler.HandleStream, "session-abc123", "dash-token", StreamRequest{Text: "spoofed", Role: "user", SessionKey: "other-vessel"}, http.StatusNoContent},
		{"unregistered dashboard key on command output", handler.HandleCommandOutput, "session-abc123", "dash-token", StreamRequest{Text: "spoofed", SessionKey: "other-vessel"}, http.StatusNoContent},
		{"user turn off the dashboard", handler.HandleStream, "t-abc", "good-token", StreamRequest{Text: "typed into a chat-spawned session", Role: "user"}, http.StatusNoContent},
		{"command output off the dashboard", handler.HandleCommandOutput, "t-abc", "good-token", StreamRequest{Text: "Focus view enabled"}, http.StatusNoContent},
	} {
		body, _ := json.Marshal(tc.req)
		w := httptest.NewRecorder()
		h.auth.Middleware(tc.serve).ServeHTTP(w, streamReq(t, tc.vessel, tc.token, string(body)))
		if w.Code != tc.want || len(rec.appended) != 0 {
			t.Fatalf("%s: status = %d, appended %+v; want %d and nothing recorded", tc.name, w.Code, rec.appended, tc.want)
		}
	}
}

// A vessel hosting several chats has no chat annotations of its own; a tagged message
// routes to the thread its session key was registered for.
func TestChatStream_TaggedRoutesViaChatSessionAnnotation(t *testing.T) {
	key := "chat-room-t"
	host := vesNoChat("session-1", "session-1-auth")
	host.Annotations = map[string]string{
		vessel.ChatSessionAnnotationPrefix + key: "spaces/ROOM|threads/T",
	}
	host.Spec.OwnerID, host.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
	h := newHarness(t, host, sec("session-1-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, true), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{Text: "keyed reply", SessionKey: key})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-1", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (routed); body=%s", w.Code, w.Body.String())
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].source != chatsession.UnlabeledSource || rec.chatKeys[0].externalKey != "spaces/ROOM|threads/T" {
		t.Fatalf("chat key = %+v, want (unlabeled source, spaces/ROOM|threads/T)", rec.chatKeys)
	}
}

// A dashboard-originated keyed chat (registered with DashboardChatSpace) must
// NOT post to the external chat — there's no space, so it would 404. Instead
// the reply is appended to the chats/messages record the dashboard reads.
func TestChatStream_DashboardOrigin_RecordsAndSkipsChatAPI(t *testing.T) {
	key := "chat-deadbeef00"
	host := vesNoChat("session-1", "session-1-auth")
	host.Spec.OwnerID, host.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
	host.Annotations = map[string]string{
		vessel.ChatSessionAnnotationPrefix + key: chatsession.DashboardChatSpace + "|" + key,
	}
	h := newHarness(t, host, sec("session-1-auth", "good-token"))
	rec := &fakeRecorder{}
	// Subscribe to the hub under the chat's session key first, so the publish the
	// handler makes on the dashboard path is observable.
	hub := chathub.New()
	events, cancel := hub.Subscribe(key)
	defer cancel()
	// A nil Replier proves the external chat path is never taken — calling it would
	// panic the test rather than silently 404 in prod.
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec, Hub: hub}

	body, _ := json.Marshal(StreamRequest{
		Text:       "dashboard reply",
		SessionKey: key,
		Usage:      &chatstore.MsgUsage{Input: 1200, Output: 340, CacheRead: 98000, CacheCreation: 500},
	})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-1", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 1 {
		t.Fatalf("appended %d messages, want 1", len(rec.appended))
	}
	if rec.appended[0].role != chatstore.RoleAssistant || rec.appended[0].text != "dashboard reply" {
		t.Fatalf("appended = %+v, want assistant/\"dashboard reply\"", rec.appended[0])
	}
	// The transcript usage must ride through to the durable append so the
	// dashboard can chart context growth.
	if u := rec.appended[0].usage; u == nil || u.Input != 1200 || u.Output != 340 || u.CacheRead != 98000 || u.CacheCreation != 500 {
		t.Fatalf("appended usage = %+v, want input=1200 output=340 cacheRead=98000 cacheCreation=500", u)
	}
	// The reply must also have been pushed to the live SSE subscriber for this
	// chat's session key (acceleration layer), in addition to the durable append.
	select {
	case ev := <-events:
		if ev.Text != "dashboard reply" {
			t.Fatalf("hub event = %q, want %q", ev.Text, "dashboard reply")
		}
	default:
		t.Fatal("hub received no event for the dashboard reply")
	}
}

// An external reply posts back to its thread and records into the local chat under
// (its source, "<space>|<thread>"), owned by the vessel's OwnerEmail.
func TestChatStream_ExternalOrigin_PostsAndRecords(t *testing.T) {
	v := ves("t-abc", "t-abc-auth") // chat-space=spaces/ROOM, chat-thread=threads/T
	v.Spec.OwnerID, v.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
	h := newHarness(t, v, sec("t-abc-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, true), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{
		Text:  "chat reply",
		Usage: &chatstore.MsgUsage{Input: 10, Output: 20},
	})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "t-abc", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 1 || rec.appended[0].role != chatstore.RoleAssistant || rec.appended[0].text != "chat reply" {
		t.Fatalf("appended = %+v, want one assistant/\"chat reply\"", rec.appended)
	}
	if u := rec.appended[0].usage; u == nil || u.Input != 10 || u.Output != 20 {
		t.Fatalf("appended usage = %+v, want input=10 output=20", u)
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].source != chatsession.UnlabeledSource || rec.chatKeys[0].externalKey != "spaces/ROOM|threads/T" {
		t.Fatalf("chat key = %+v, want (unlabeled source, spaces/ROOM|threads/T)", rec.chatKeys)
	}
}

// A detached external chat keeps the reply in the dashboard (recorded, pushed to the vessel's SSE,
// never posted); an unreadable detached state posts to the thread as before, then records it.
func TestChatStream_ExternalOrigin_DetachedState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		channel  testChannel
		wantPush bool
	}{
		// A channel that delivers nothing fails the stream if the reply is posted.
		{"detached", testChannel{detached: []string{"chat-row"}}, true},
		{"lookup fails", testChannel{delivers: true, failDetached: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := ves("t-abc", "t-abc-auth")
			v.Spec.OwnerID, v.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
			h := newHarness(t, v, sec("t-abc-auth", "good-token"))
			c := extpoints.NewChannels()
			if err := c.Claim("example-chat", chatsession.UnlabeledSource, tc.channel); err != nil {
				t.Fatal(err)
			}
			rec := &fakeRecorder{rows: map[string]string{chatsession.UnlabeledSource + "/spaces/ROOM|threads/T": "chat-row"}}
			hub := chathub.New()
			events, cancel := hub.Subscribe("t-abc")
			defer cancel()
			handler := &ChatStreamHandler{Channels: c, ChatStore: rec, Hub: hub}

			body, _ := json.Marshal(StreamRequest{Text: "quiet reply"})
			w := httptest.NewRecorder()
			h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "t-abc", "good-token", string(body)))
			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
			}
			if len(rec.appended) != 1 || rec.appended[0].text != "quiet reply" || len(rec.chatKeys) != 0 {
				t.Fatalf("appended = %+v, keys %+v; want one \"quiet reply\" in the thread row's chat", rec.appended, rec.chatKeys)
			}
			select {
			case ev := <-events:
				if !tc.wantPush || ev.Text != "quiet reply" {
					t.Fatalf("hub event = %q, want push %v", ev.Text, tc.wantPush)
				}
			default:
				if tc.wantPush {
					t.Fatal("hub received no event for the detached reply")
				}
			}
		})
	}
}

// With no owner email on the vessel the reply still posts to the external chat, but the
// local record is skipped rather than opening an unowned chat row.
func TestChatStream_ExternalOrigin_NoOwner_SkipsRecord(t *testing.T) {
	h := newHarness(t, ves("t-abc", "t-abc-auth"), sec("t-abc-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, true), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{Text: "chat reply"})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "t-abc", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 0 {
		t.Fatalf("appended %d messages, want 0 (no owner to own the chat)", len(rec.appended))
	}
}

// A dashboard-created dedicated cli chat carries DashboardChatSpace but no
// per-chat vessel session key, and its pod tailer streams with an empty
// SessionKey. The handler must key the reply on the vessel name end-to-end:
// publish to the hub under v.Name and record the chat under (dashboard, v.Name),
// matching the read-side subscription and the chat row opened on create. It must
// NOT touch the external chat (nil Replier proves it).
func TestChatStream_DashboardDedicated_KeysByVesselName(t *testing.T) {
	v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
	h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
	rec := &fakeRecorder{}
	hub := chathub.New()
	events, cancel := hub.Subscribe("session-abc123") // subscribe under the vessel name
	defer cancel()
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec, Hub: hub}

	body, _ := json.Marshal(StreamRequest{Text: "dedicated reply"}) // no SessionKey
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 1 || rec.appended[0].role != chatstore.RoleAssistant || rec.appended[0].text != "dedicated reply" {
		t.Fatalf("appended = %+v, want one assistant/\"dedicated reply\"", rec.appended)
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].source != chatstore.SourceDashboard || rec.chatKeys[0].externalKey != "session-abc123" {
		t.Fatalf("chat key = %+v, want (dashboard, session-abc123)", rec.chatKeys)
	}
	select {
	case ev := <-events:
		if ev.Text != "dedicated reply" {
			t.Fatalf("hub event = %q, want %q", ev.Text, "dedicated reply")
		}
	default:
		t.Fatal("hub received no event under the vessel name")
	}
}

// A human turn the tailer read from the transcript of a dashboard chat is
// recorded as a user message so a prompt typed straight into the pod's tmux
// (never seen by the dashboard enqueue path) shows up in the transcript. It must
// be recorded UNATTRIBUTED and tagged "terminal": the tailer has the text but
// not who typed it, so stamping the vessel owner (riley) as author would mislabel
// a collaborator's turn.
func TestChatUser_DashboardOrigin_RecordsUser(t *testing.T) {
	v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
	h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{Text: "typed in tmux", Role: "user"}) // no SessionKey
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 1 || rec.appended[0].role != chatstore.RoleUser || rec.appended[0].text != "typed in tmux" {
		t.Fatalf("appended = %+v, want one user/\"typed in tmux\"", rec.appended)
	}
	if rec.appended[0].author != "" || rec.appended[0].origin != chatstore.OriginTerminal {
		t.Fatalf("appended author=%q origin=%q, want unattributed + %q", rec.appended[0].author, rec.appended[0].origin, chatstore.OriginTerminal)
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].source != chatstore.SourceDashboard || rec.chatKeys[0].externalKey != "session-abc123" {
		t.Fatalf("chat key = %+v, want (dashboard, session-abc123)", rec.chatKeys)
	}
}

// The transcript echo of a prompt the dashboard recorded at enqueue time, or of a relay the gateway
// injected, is not appended again; a turn the dashboard never saw is, with any paste wrapper stripped.
func TestChatUser_DedupesEchoes(t *testing.T) {
	const imageNote = "[The user attached 1 image. Read them with the Read tool:\n- /tmp/img1.png]"
	pasted := "give me some sketches\nand highlight where this is used"
	now := time.Now()
	for _, tc := range []struct {
		name         string
		recent       []chatstore.Msg
		text         string
		wantAppended []string
	}{
		{"recent echo", []chatstore.Msg{{Role: chatstore.RoleUser, Text: "deploy the thing", CreatedAt: now}},
			"deploy the thing", nil},
		{"a match older than the echo window records", []chatstore.Msg{{Role: chatstore.RoleUser, Text: "yes", CreatedAt: now.Add(-time.Hour)}},
			"yes", []string{"yes"}},
		{"text plus image note", []chatstore.Msg{{Role: chatstore.RoleUser, Text: "look at this", CreatedAt: now, Images: []chatstore.MsgImage{{ID: "img1"}}}},
			"look at this\n\n" + imageNote, nil},
		{"image-only note", []chatstore.Msg{{Role: chatstore.RoleUser, Text: "", CreatedAt: now, Images: []chatstore.MsgImage{{ID: "img1"}}}},
			imageNote, nil},
		{"pasted prompt", []chatstore.Msg{{Role: chatstore.RoleUser, Text: pasted, CreatedAt: now}},
			"<pasted_content id=\"1765\">\n" + pasted + "\n</pasted_content id=\"1765\">", nil},
		{"pasted relay", nil,
			"<pasted_content id=\"12\">\n" + prlink.MergedOpening + "\n\nPR: o/r PR#1\n</pasted_content id=\"12\">", nil},
		{"pasted terminal turn records unwrapped", nil,
			"look:\n<pasted_content id=\"3\">\nfirst\nsecond\n</pasted_content id=\"3\">", []string{"look:\nfirst\nsecond"}},
		{"the operator's resume prompt records as its note", nil, chatsession.ResumePrompt, []string{resumeNote}},
		{"the out-of-memory resume prompt records as its note", nil, chatsession.ResumePromptMemory, []string{resumeMemoryNote}},
		{"the full-node resume prompt records as its note", nil, chatsession.ResumePromptNodeMemory, []string{resumeNodeMemoryNote}},
		{"the limit resume prompt records as its note", nil, vessel.LimitResumePrompt, []string{limitResumeNote}},
		{"review relay", nil, prlink.ReviewPostedOpening + "\n\nPR: o/r PR#1\nReviewer: @bob", nil},
		{"ready relay", nil, prlink.ReadyForReviewOpening + "\n\nPR: o/r PR#1", nil},
		{"comment relay", nil, prlink.CommentPostedOpening + "\n\nPR: o/r PR#1\nCommenter: @ana", nil},
		{"merged relay", nil, prlink.MergedOpening + "\n\nPR: o/r PR#1", nil},
		// The prefix match is scoped to buildImageDelivery's exact "\n\n[" join.
		{"a shared prefix without the note records", []chatstore.Msg{{Role: chatstore.RoleUser, Text: "fix", CreatedAt: now}},
			"fix the parser too", []string{"fix the parser too"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
			h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
			rec := &fakeRecorder{recent: tc.recent}
			handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec}

			body, _ := json.Marshal(StreamRequest{Text: tc.text, Role: "user"})
			w := httptest.NewRecorder()
			h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
			}
			var got []string
			for _, m := range rec.appended {
				got = append(got, m.text)
			}
			if !slices.Equal(got, tc.wantAppended) {
				t.Fatalf("appended %q, want %q", got, tc.wantAppended)
			}
		})
	}
}

// A slash command's output is recorded as an authorless system note, so the
// dashboard can render it as command output rather than as somebody's turn.
func TestChatCommand_DashboardOrigin_RecordsSystemNote(t *testing.T) {
	v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
	h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{Text: "Context Usage\n40.1k/1m tokens (4%)"})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleCommandOutput)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.appended) != 1 {
		t.Fatalf("appended %d messages, want 1", len(rec.appended))
	}
	got := rec.appended[0]
	if got.role != chatstore.RoleSystem {
		t.Fatalf("role = %q, want %q", got.role, chatstore.RoleSystem)
	}
	if got.author != "" {
		t.Fatalf("author = %q, want empty (command output has no author)", got.author)
	}
	if got.text != "Context Usage\n40.1k/1m tokens (4%)" {
		t.Fatalf("text = %q, want the command output verbatim", got.text)
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].source != chatstore.SourceDashboard || rec.chatKeys[0].externalKey != "session-abc123" {
		t.Fatalf("chat key = %+v, want (dashboard, session-abc123)", rec.chatKeys)
	}
}

// A keyed chat session on a shared vessel must accrue to its own chat row, not
// the vessel's — the same resolution the user and assistant relays use.
func TestChatCommand_TaggedKeysByChatSession(t *testing.T) {
	v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-7"] = chatsession.DashboardChatSpace + "|chat-7"
	h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
	rec := &fakeRecorder{}
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec}

	body, _ := json.Marshal(StreamRequest{Text: "Not enough messages to compact.", SessionKey: "chat-7"})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleCommandOutput)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	if len(rec.chatKeys) != 1 || rec.chatKeys[0].externalKey != "chat-7" {
		t.Fatalf("chat key = %+v, want external key chat-7", rec.chatKeys)
	}
}

func TestChatCommand_CompactionNotice(t *testing.T) {
	cases := []struct {
		name string
		c    Compaction
		busy bool
		want string
	}{
		{"idle", Compaction{Trigger: "auto", PreTokens: 207793}, false, "Context compacted while idle (208k tokens summarized), before the prompt cache expired. The context limit was not reached."},
		{"limit", Compaction{Trigger: "auto", PreTokens: 950000}, true, "Context compacted: the conversation reached its context limit (950k tokens summarized)."},
		{"manual", Compaction{Trigger: "manual", PreTokens: 40000}, false, "Context compacted on request (40k tokens summarized)."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := vesDashboardDedicated("session-abc123", "session-abc123-auth", "riley@example.com")
			if c.busy {
				v.SetActivity(ownChat, poseidonv1alpha1.VesselActivityBusy, metav1.Now())
			}
			h := newHarness(t, v, sec("session-abc123-auth", "good-token"))
			rec := &fakeRecorder{}
			handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: rec}

			body, _ := json.Marshal(StreamRequest{Text: "Conversation compacted", Compaction: &c.c})
			w := httptest.NewRecorder()
			h.auth.Middleware(http.HandlerFunc(handler.HandleCommandOutput)).ServeHTTP(w, streamReq(t, "session-abc123", "good-token", string(body)))

			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
			}
			if len(rec.appended) != 1 || rec.appended[0].text != c.want {
				t.Fatalf("appended = %+v, want one note %q", rec.appended, c.want)
			}
		})
	}
}

// SSE acceleration must not depend on the chat store: with no DB wired, a
// dashboard reply still publishes to a live subscriber (the durable append is
// simply skipped). Proves the publish is independent of recordDashboardReply.
func TestChatStream_DashboardOrigin_PublishesWithoutStore(t *testing.T) {
	key := "chat-deadbeef01"
	host := vesNoChat("session-1", "session-1-auth")
	host.Spec.OwnerID, host.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
	host.Annotations = map[string]string{
		vessel.ChatSessionAnnotationPrefix + key: chatsession.DashboardChatSpace + "|" + key,
	}
	h := newHarness(t, host, sec("session-1-auth", "good-token"))
	hub := chathub.New()
	events, cancel := hub.Subscribe(key)
	defer cancel()
	handler := &ChatStreamHandler{Channels: externalChannels(t, false), ChatStore: nil, Hub: hub}

	body, _ := json.Marshal(StreamRequest{Text: "no-db reply", SessionKey: key})
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleStream)).ServeHTTP(w, streamReq(t, "session-1", "good-token", string(body)))

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}
	select {
	case ev := <-events:
		if ev.Text != "no-db reply" {
			t.Fatalf("hub event = %q, want %q", ev.Text, "no-db reply")
		}
	default:
		t.Fatal("hub received no event with a nil store")
	}
}
