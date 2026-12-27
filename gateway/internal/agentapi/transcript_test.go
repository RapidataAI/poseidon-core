package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// fakeTranscriptStore serves one canned chat and records what it was asked for, so a test can assert
// the handler resolved the TARGET's chat rather than the caller's.
type fakeTranscriptStore struct {
	chatID string
	author string
	vessel string
	// routeID is the dashboard /chat/{id} the chat also resolves under.
	routeID  string
	msgs     []chatstore.Msg
	grantees map[string][]string
	senders  map[string][]string
	err      error
	askedFor []string
	read     []string
}

func (f *fakeTranscriptStore) VesselGranteeIDs(_ context.Context, name string) ([]string, error) {
	return f.grantees[name], f.err
}

func (f *fakeTranscriptStore) VesselHasRelayedTurns(_ context.Context, name, ownerID string) (bool, error) {
	return slices.ContainsFunc(f.senders[name], func(s string) bool { return s != ownerID }), f.err
}

func (f *fakeTranscriptStore) record() (chatstore.ChatRecord, bool, error) {
	if f.err != nil {
		return chatstore.ChatRecord{}, false, f.err
	}
	if f.chatID == "" {
		return chatstore.ChatRecord{}, false, nil
	}
	return chatstore.ChatRecord{ID: f.chatID, AuthorEmail: f.author, Vessel: f.vessel}, true, nil
}

func (f *fakeTranscriptStore) ChatBySourceKey(_ context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error) {
	f.askedFor = append(f.askedFor, source+"/"+externalKey)
	return f.record()
}

func (f *fakeTranscriptStore) ChatByRouteID(_ context.Context, routeID string) (chatstore.ChatRecord, bool, error) {
	f.askedFor = append(f.askedFor, "route/"+routeID)
	if f.err == nil && routeID != f.routeID {
		return chatstore.ChatRecord{}, false, nil
	}
	return f.record()
}

func (f *fakeTranscriptStore) Messages(_ context.Context, chatID string) ([]chatstore.Msg, error) {
	f.read = append(f.read, chatID)
	if f.err != nil {
		return nil, f.err
	}
	if chatID != f.chatID {
		return nil, nil
	}
	return f.msgs, nil
}

// fakeShares stands in for the dashboard's chat gate: email may open the chats listed under it.
type fakeShares struct {
	chats map[string][]string
	err   error
	asked []string
}

func (f *fakeShares) grant(_ context.Context, email string, rec chatstore.ChatRecord) (bool, error) {
	f.asked = append(f.asked, email+"|"+rec.ID)
	if f.err != nil {
		return false, f.err
	}
	return slices.Contains(f.chats[email], rec.ID), nil
}

func msgs(n int) []chatstore.Msg {
	out := make([]chatstore.Msg, n)
	for i := range out {
		out[i] = chatstore.Msg{
			Role:      "assistant",
			Text:      fmt.Sprintf("turn %d", i),
			Seq:       int64(i),
			CreatedAt: time.Unix(int64(1700000000+i), 0).UTC(),
		}
	}
	return out
}

func serveTranscript(t *testing.T, h *testHarness, chats transcriptReader, callerName, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	return serveTranscriptWith(t, h, &TranscriptHandler{K8s: h.client, Namespace: "poseidon", Chats: chats}, callerName, method, path)
}

func serveTranscriptWith(t *testing.T, h *testHarness, handler *TranscriptHandler, callerName, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandleTranscript))

	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, callerName)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func decodeTranscript(t *testing.T, w *httptest.ResponseRecorder) TranscriptResponse {
	t.Helper()
	var got TranscriptResponse
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return got
}

func TestTranscript_SameOwnerReadsTargetsChat(t *testing.T) {
	caller := vesDashboardDedicated("session-caller", "caller-auth", "morgan@example.com")
	target := vesDashboardDedicated("session-target", "target-auth", "morgan@example.com")
	h := newHarness(t, caller, target, sec("caller-auth", "good-token"), sec("target-auth", "other"))
	store := &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)}

	w := serveTranscript(t, h, store, "session-caller", http.MethodGet, "/agent/session/session-target/transcript")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}

	got := decodeTranscript(t, w)
	if got.Vessel != "session-target" {
		t.Fatalf("vessel = %q, want session-target", got.Vessel)
	}
	if got.Total != 3 || got.Returned != 3 || len(got.Messages) != 3 {
		t.Fatalf("total/returned = %d/%d with %d messages, want 3/3/3", got.Total, got.Returned, len(got.Messages))
	}
	if got.Messages[0].Text != "turn 0" || got.Messages[2].Text != "turn 2" {
		t.Fatalf("messages out of order: %+v", got.Messages)
	}
	// The chat must be resolved from the TARGET, not the authenticated caller —
	// reading your own transcript back would make the endpoint useless.
	if len(store.askedFor) != 1 || !strings.HasSuffix(store.askedFor[0], "/session-target") {
		t.Fatalf("resolved chat %v, want the target's", store.askedFor)
	}
}

func TestTranscript_MirrorsTurnEndVerdict(t *testing.T) {
	caller := vesDashboardDedicated("session-caller", "caller-auth", "morgan@example.com")
	target := vesDashboardDedicated("session-target", "target-auth", "morgan@example.com")
	ended := metav1.NewTime(time.Unix(1700000000, 0).UTC())
	target.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
	target.Spec.Chat = "chat-1"
	target.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"chat-1": {Activity: poseidonv1alpha1.VesselActivityIdle,
		LastTurnReason: poseidonv1alpha1.VesselTurnError, LastTurnDetail: "API Error: 500", LastTurnEndedAt: &ended}}
	h := newHarness(t, caller, target, sec("caller-auth", "good-token"), sec("target-auth", "other"))

	w := serveTranscript(t, h, &fakeTranscriptStore{chatID: "chat-1"}, "session-caller",
		http.MethodGet, "/agent/session/session-target/transcript")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	got := decodeTranscript(t, w)
	if got.LastTurnReason != "error" || got.LastTurnDetail != "API Error: 500" {
		t.Fatalf("verdict = %q/%q, want error/API Error: 500", got.LastTurnReason, got.LastTurnDetail)
	}
	if got.LastTurnEndedAt == nil || !got.LastTurnEndedAt.Equal(ended.Time) {
		t.Fatalf("lastTurnEndedAt = %v, want %v", got.LastTurnEndedAt, ended.Time)
	}
	if got.Activity != "idle" || got.Phase != string(poseidonv1alpha1.VesselPhaseSleeping) {
		t.Fatalf("phase/activity = %q/%q", got.Phase, got.Activity)
	}
}

func TestTranscript_LimitReturnsNewestTail(t *testing.T) {
	caller := vesDashboardDedicated("session-caller", "caller-auth", "morgan@example.com")
	target := vesDashboardDedicated("session-target", "target-auth", "morgan@example.com")
	h := newHarness(t, caller, target, sec("caller-auth", "good-token"), sec("target-auth", "other"))
	store := &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(10)}

	w := serveTranscript(t, h, store, "session-caller", http.MethodGet, "/agent/session/session-target/transcript?limit=2")
	got := decodeTranscript(t, w)
	if got.Returned != 2 || got.Total != 10 {
		t.Fatalf("returned/total = %d/%d, want 2/10", got.Returned, got.Total)
	}
	// The tail is what a post-mortem wants: the last thing said before the stop.
	if got.Messages[0].Text != "turn 8" || got.Messages[1].Text != "turn 9" {
		t.Fatalf("limit returned the head, not the tail: %+v", got.Messages)
	}
}

func TestTranscript_Statuses(t *testing.T) {
	const morgan, path = "morgan@example.com", "/agent/session/session-target/transcript"
	owned := func(owner string) *poseidonv1alpha1.Vessel {
		return vesDashboardDedicated("session-target", "target-auth", owner)
	}
	noChat := vesNoChat("cli-target", "target-auth")
	noChat.Spec.OwnerID, noChat.Spec.OwnerEmail = morgan, morgan
	for _, tc := range []struct {
		name           string
		callerOwner    string
		target         *poseidonv1alpha1.Vessel
		store          *fakeTranscriptStore
		pol            *sharedpolicy.Policy
		method, path   string
		wantStatus     int
		wantEmpty      bool
		messagesUnread bool
	}{
		{name: "limit 0", callerOwner: morgan, target: owned(morgan), path: path + "?limit=0", wantStatus: http.StatusBadRequest},
		{name: "limit -1", callerOwner: morgan, target: owned(morgan), path: path + "?limit=-1", wantStatus: http.StatusBadRequest},
		{name: "limit abc", callerOwner: morgan, target: owned(morgan), path: path + "?limit=abc", wantStatus: http.StatusBadRequest},
		// 404, not 403: a refusal that names the difference lets a pod probe which sessions exist.
		{name: "cross owner", callerOwner: morgan, target: owned("someone-else@example.com"), path: path,
			store: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)}, wantStatus: http.StatusNotFound, messagesUnread: true},
		{name: "the same email under another owner id is another owner", callerOwner: "Morgan@Example.com", target: owned(morgan),
			path: path, store: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)}, wantStatus: http.StatusNotFound, messagesUnread: true},
		{name: "unowned caller and target fail closed", callerOwner: "", target: owned(""), path: path, wantStatus: http.StatusNotFound},
		{name: "unknown target", callerOwner: morgan, target: owned(morgan), path: "/agent/session/session-nope/transcript", wantStatus: http.StatusNotFound},
		{name: "no transcript segment", callerOwner: morgan, path: "/agent/session/session-caller", wantStatus: http.StatusNotFound},
		{name: "empty name", callerOwner: morgan, path: "/agent/session//transcript", wantStatus: http.StatusNotFound},
		{name: "other segment", callerOwner: morgan, path: "/agent/session/session-caller/messages", wantStatus: http.StatusNotFound},
		{name: "bare prefix", callerOwner: morgan, path: "/agent/session/", wantStatus: http.StatusNotFound},
		{name: "read-only route", callerOwner: morgan, method: http.MethodPost, path: "/agent/session/session-caller/transcript", wantStatus: http.StatusMethodNotAllowed},
		{name: "a vessel with no chat reads empty", callerOwner: morgan, target: noChat, store: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)},
			path: "/agent/session/cli-target/transcript", wantStatus: http.StatusOK, wantEmpty: true},
		{name: "store error", callerOwner: morgan, target: owned(morgan), store: &fakeTranscriptStore{err: errors.New("boom")},
			path: path, wantStatus: http.StatusInternalServerError},
		{name: "shared caller without other-sessions cannot read another vessel", callerOwner: morgan, target: owned(morgan),
			store: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)}, pol: sharedpolicy.ForTestShared(),
			path: path, wantStatus: http.StatusNotFound, messagesUnread: true},
		{name: "shared caller with other-sessions can read another vessel", callerOwner: morgan, target: owned(morgan),
			store: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(3)}, pol: sharedpolicy.ForTestShared(sharedpolicy.CapOtherSessions),
			path: path, wantStatus: http.StatusOK},
		{name: "shared caller cannot read another chat by route id", callerOwner: morgan, target: owned(morgan),
			store: &fakeTranscriptStore{chatID: "chat-1", routeID: "cht_other", vessel: "session-target", msgs: msgs(3)},
			pol:   sharedpolicy.ForTestShared(), path: "/agent/session/cht_other/transcript", wantStatus: http.StatusNotFound, messagesUnread: true},
		{name: "shared caller can read its own transcript", callerOwner: morgan,
			store: &fakeTranscriptStore{chatID: "chat-self", vessel: "session-caller", msgs: msgs(2)},
			pol:   sharedpolicy.ForTestShared(), path: "/agent/session/session-caller/transcript", wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []client.Object{vesDashboardDedicated("session-caller", "caller-auth", tc.callerOwner), sec("caller-auth", "good-token")}
			if tc.target != nil {
				objs = append(objs, tc.target.DeepCopy(), sec("target-auth", "other"))
			}
			h := newHarness(t, objs...)
			if tc.pol != nil {
				pol := tc.pol
				h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return pol, nil }
			}
			store := tc.store
			if store == nil {
				store = &fakeTranscriptStore{}
			}
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}

			w := serveTranscript(t, h, store, "session-caller", method, tc.path)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantEmpty {
				if got := decodeTranscript(t, w); got.Total != 0 || len(got.Messages) != 0 {
					t.Fatalf("want an empty transcript, got %+v", got)
				}
			}
			if tc.messagesUnread && len(store.read) != 0 {
				t.Fatalf("messages were read: %v", store.read)
			}
		})
	}
}

func TestTranscript_ClampsOversizeMessage(t *testing.T) {
	caller := vesDashboardDedicated("session-caller", "caller-auth", "morgan@example.com")
	target := vesDashboardDedicated("session-target", "target-auth", "morgan@example.com")
	h := newHarness(t, caller, target, sec("caller-auth", "good-token"), sec("target-auth", "other"))
	long := []chatstore.Msg{{Role: "assistant", Text: strings.Repeat("é", maxTranscriptMessageText+10)}}
	store := &fakeTranscriptStore{chatID: "chat-1", msgs: long}

	w := serveTranscript(t, h, store, "session-caller", http.MethodGet, "/agent/session/session-target/transcript")
	got := decodeTranscript(t, w)
	if len(got.Messages) != 1 || !got.Messages[0].Truncated {
		t.Fatalf("oversize message not flagged truncated: %+v", got.Messages)
	}
	// Runes, not bytes — a byte cut mid-character would emit invalid UTF-8.
	if n := len([]rune(got.Messages[0].Text)); n != maxTranscriptMessageText {
		t.Fatalf("clamped to %d runes, want %d", n, maxTranscriptMessageText)
	}
}

func TestTranscript_SharedChatOpensToTheShareesAgent(t *testing.T) {
	const ani, mads = "ani@example.com", "mads@example.com"
	target := vesDashboardDedicated("session-target", "target-auth", mads)
	target.Spec.Chat = "chat-1"
	target.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"chat-1": {LastTurnReason: poseidonv1alpha1.VesselTurnCompleted}}
	for _, tc := range []struct {
		name       string
		path       string
		store      *fakeTranscriptStore
		shares     *fakeShares
		nilGrant   bool
		wantStatus int
		wantVessel string
		wantOwner  string
		wantReason string
		wantAsked  string
	}{
		{name: "shared, by vessel name", path: "/agent/session/session-target/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", author: mads, vessel: "session-target", msgs: msgs(3)},
			shares:     &fakeShares{chats: map[string][]string{ani: {"chat-1"}}},
			wantStatus: http.StatusOK, wantVessel: "session-target", wantOwner: mads, wantReason: "completed", wantAsked: ani + "|chat-1"},
		{name: "shared, by the dashboard link's chat id", path: "/agent/session/cht_1/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", routeID: "cht_1", author: mads, vessel: "session-target", msgs: msgs(3)},
			shares:     &fakeShares{chats: map[string][]string{ani: {"chat-1"}}},
			wantStatus: http.StatusOK, wantVessel: "session-target", wantOwner: mads, wantReason: "completed", wantAsked: ani + "|chat-1"},
		{name: "shared, its vessel already gone", path: "/agent/session/cht_1/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", routeID: "cht_1", author: mads, vessel: "session-gone", msgs: msgs(3)},
			shares:     &fakeShares{chats: map[string][]string{ani: {"chat-1"}}},
			wantStatus: http.StatusOK, wantVessel: "session-gone", wantOwner: mads, wantAsked: ani + "|chat-1"},
		{name: "a share on another chat of the vessel", path: "/agent/session/session-target/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", author: mads, vessel: "session-target", msgs: msgs(3)},
			shares:     &fakeShares{chats: map[string][]string{ani: {"chat-2"}}},
			wantStatus: http.StatusNotFound, wantAsked: ani + "|chat-1"},
		{name: "unknown chat id", path: "/agent/session/cht_nope/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", routeID: "cht_1", msgs: msgs(3)},
			shares:     &fakeShares{chats: map[string][]string{ani: {"chat-1"}}},
			wantStatus: http.StatusNotFound},
		{name: "no grant wired", path: "/agent/session/session-target/transcript",
			store:    &fakeTranscriptStore{chatID: "chat-1", author: mads, vessel: "session-target", msgs: msgs(3)},
			nilGrant: true, wantStatus: http.StatusNotFound},
		{name: "grant error", path: "/agent/session/session-target/transcript",
			store:      &fakeTranscriptStore{chatID: "chat-1", author: mads, vessel: "session-target", msgs: msgs(3)},
			shares:     &fakeShares{err: errors.New("boom")},
			wantStatus: http.StatusInternalServerError, wantAsked: ani + "|chat-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, vesDashboardDedicated("session-caller", "caller-auth", ani), sec("caller-auth", "good-token"),
				target.DeepCopy(), sec("target-auth", "other"))
			handler := &TranscriptHandler{K8s: h.client, Namespace: "poseidon", Chats: tc.store}
			if !tc.nilGrant {
				handler.Grant = tc.shares.grant
			}

			w := serveTranscriptWith(t, h, handler, "session-caller", http.MethodGet, tc.path)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.shares != nil {
				if asked := strings.Join(tc.shares.asked, ","); asked != tc.wantAsked {
					t.Fatalf("grant asked about %q, want %q", asked, tc.wantAsked)
				}
			}
			if tc.wantStatus != http.StatusOK {
				if len(tc.store.read) != 0 {
					t.Fatalf("messages were read on a refusal: %v", tc.store.read)
				}
				return
			}
			got := decodeTranscript(t, w)
			if got.Vessel != tc.wantVessel || got.OwnerEmail != tc.wantOwner || got.LastTurnReason != tc.wantReason {
				t.Fatalf("vessel/owner/reason = %q/%q/%q, want %q/%q/%q",
					got.Vessel, got.OwnerEmail, got.LastTurnReason, tc.wantVessel, tc.wantOwner, tc.wantReason)
			}
			if got.Total != 3 || len(got.Messages) != 3 {
				t.Fatalf("total = %d with %d messages, want 3/3", got.Total, len(got.Messages))
			}
		})
	}
}

func TestTranscript_OwnerReadsWithoutAskingTheGate(t *testing.T) {
	const morgan = "morgan@example.com"
	h := newHarness(t, vesDashboardDedicated("session-caller", "caller-auth", morgan), sec("caller-auth", "good-token"),
		vesDashboardDedicated("session-target", "target-auth", morgan), sec("target-auth", "other"))
	shares := &fakeShares{}
	handler := &TranscriptHandler{K8s: h.client, Namespace: "poseidon", Grant: shares.grant,
		Chats: &fakeTranscriptStore{chatID: "chat-1", msgs: msgs(2)}}

	w := serveTranscriptWith(t, h, handler, "session-caller", http.MethodGet, "/agent/session/session-target/transcript")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if len(shares.asked) != 0 {
		t.Fatalf("the gate was asked for the vessel's own owner: %v", shares.asked)
	}
}
