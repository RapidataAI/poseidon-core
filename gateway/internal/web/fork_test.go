package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

func TestForkedTitle(t *testing.T) {
	for in, want := range map[string]string{"": "Fork:", "fix auth": "Fork: fix auth", "Fork: fix auth": "Fork: fix auth"} {
		if got := forkedTitle(in); got != want {
			t.Fatalf("forkedTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestForkAndRewindIntegration drives both endpoints against a live Postgres.
// Skipped unless POSEIDON_TEST_DATABASE_URL is set (see retitle_test.go).
func TestForkAndRewindIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	const (
		owner  = "fork-owner@example.com"
		vessel = "session-fork-host"
	)
	chats := chatstore.New(database)

	author, err := chats.EnsureUser(ctx, owner, "Fork Owner")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	src, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, vessel, "fix auth")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	root, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, "session-fork-root", "plan auth")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	if err := chats.SetChatParent(ctx, src, root); err != nil {
		t.Fatalf("SetChatParent: %v", err)
	}
	v := cliVessel(vessel, poseidonv1alpha1.VesselPhaseRunning)
	v.Spec.OwnerID, v.Spec.OwnerEmail, v.Spec.Chat = testUserID(owner), owner, src
	h := newChatHandler(t, true, v)
	withChatStore(h, chats)
	var seqs []int64
	for i, m := range []struct{ role, text, uuid string }{
		{chatstore.RoleUser, "first ask", "u-1"},
		{chatstore.RoleAssistant, "first answer", "a-1"},
		{chatstore.RoleUser, "second ask", "u-2"},
		{chatstore.RoleAssistant, "second answer", ""},
	} {
		seq, err := chats.Append(ctx, src, chatstore.AppendInput{Role: m.role, AuthorID: author, Text: m.text, TranscriptUUID: m.uuid})
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		seqs = append(seqs, seq)
	}

	call := func(path, email, body string) *httptest.ResponseRecorder {
		req := authed(httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), "sub", email)
		rr := httptest.NewRecorder()
		h.HandleChats(rr, req)
		return rr
	}
	fromSeq := func(seq int64) string { return `{"fromSeq":` + strconv.FormatInt(seq, 10) + `}` }

	if rr := call("/api/chats/"+src+"/fork", owner, fromSeq(seqs[3])); rr.Code != http.StatusConflict {
		t.Fatalf("fork at unanchored message = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	rr := call("/api/chats/"+src+"/fork", owner, fromSeq(seqs[1]))
	if rr.Code != http.StatusCreated {
		t.Fatalf("fork = %d, want 201: %s", rr.Code, rr.Body.String())
	}
	var fork forkChatResponse
	if err := json.NewDecoder(rr.Body).Decode(&fork); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gotFork := readVessel(t, h, vessel).Status.Chats[fork.ID]
	if fork.Messages != 2 || fork.ParentID != root || fork.SessionKey == "" || gotFork.Session != fork.SessionKey || gotFork.Fork != poseidonv1alpha1.Cut("", "a-1") {
		t.Fatalf("fork = %+v entry %+v, want 2 messages beside %s under %s, cut from the base pane at a-1", fork, gotFork, src, root)
	}
	if rec, _, err := chats.ChatByRouteID(ctx, fork.ID); err != nil || rec.ParentChatID != root {
		t.Fatalf("fork row parent = %q (%v), want sibling under %s", rec.ParentChatID, err, root)
	}

	event, err := chats.Append(ctx, src, chatstore.AppendInput{Role: chatstore.RoleUser, Text: "@jan approved poseidon#1", Origin: chatstore.OriginVCS, Sender: "jan"})
	if err != nil {
		t.Fatalf("Append relay: %v", err)
	}
	if rr := call("/api/chats/"+src+"/rewind", owner, `{"seq":`+strconv.FormatInt(event, 10)+`}`); rr.Code != http.StatusConflict {
		t.Fatalf("rewind at GitHub event = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if rr := call("/api/chats/"+src+"/rewind", owner, `{"seq":`+strconv.FormatInt(seqs[1], 10)+`}`); rr.Code != http.StatusConflict {
		t.Fatalf("rewind at agent reply = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if rr := call("/api/chats/"+src+"/rewind", owner, `{"seq":`+strconv.FormatInt(seqs[2], 10)+`}`); rr.Code != http.StatusOK {
		t.Fatalf("rewind = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	gotRewind := readVessel(t, h, vessel).Status.Chats[src]
	if _, anchor, ok := gotRewind.RewindTo(); !ok || anchor != "a-1" {
		t.Fatalf("own chat = %+v, want a rewind to a-1", gotRewind)
	}
	left, err := chats.RecentMessages(ctx, src, 10)
	if err != nil {
		t.Fatalf("RecentMessages: %v", err)
	}
	if len(left) != 2 {
		t.Fatalf("after rewind %d messages visible, want 2", len(left))
	}
}

// Anyone gateChat admits to write may fork, not only the vessel's owner.
func TestForkByNonOwnerIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	const vessel = "session-fork-shared"
	chats := chatstore.New(database)
	author, err := chats.EnsureUser(ctx, "fork-author@example.com", "Fork Author")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	src, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, vessel, "")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	v := cliVessel(vessel, poseidonv1alpha1.VesselPhaseRunning)
	v.Spec.OwnerID, v.Spec.OwnerEmail, v.Spec.Chat = testUserID("someone-else@example.com"), "someone-else@example.com", src
	h := newChatHandler(t, true, v)
	withChatStore(h, chats)
	req := authed(httptest.NewRequest(http.MethodPost, "/api/chats/"+src+"/fork", strings.NewReader(`{}`)), "sub", "fork-author@example.com")
	rr := httptest.NewRecorder()
	h.HandleChats(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("fork by non-owner = %d, want 201: %s", rr.Code, rr.Body.String())
	}

	// A viewer share row is view-only in the list only when the grant is: the host vessel's owner writes.
	for email, want := range map[string]bool{"someone-else@example.com": false, "fork-viewer@example.com": true} {
		if _, err := chats.EnsureUser(ctx, email, ""); err != nil {
			t.Fatalf("EnsureUser %s: %v", email, err)
		}
		if ok, err := chats.ShareChatWith(ctx, src, testUserID("fork-author@example.com"), testUserID(email), chatstore.ShareViewer); err != nil || !ok {
			t.Fatalf("ShareChatWith %s: ok=%v err=%v", email, ok, err)
		}
		found := false
		for _, c := range listedRows[chatResponse](t, h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "sub", email)) {
			if c.ID == src {
				found = true
				if c.ViewOnly != want {
					t.Fatalf("%s: viewOnly = %v, want %v", email, c.ViewOnly, want)
				}
			}
		}
		if !found {
			t.Fatalf("%s: shared chat missing from list: %s", email, rr.Body.String())
		}
	}
}
