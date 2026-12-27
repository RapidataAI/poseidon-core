package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

// The digest drops system notes and blanks, keeps the opening request past the window while the
// budget drops the oldest turns, clips long messages and scrubs credentials (it rides the Vessel's status).
func TestRetitleDigest(t *testing.T) {
	long := make([]chatstore.Msg, 0, 31)
	for i := range 30 {
		long = append(long, chatstore.Msg{Role: chatstore.RoleAssistant, Text: strings.Repeat("x", 300) + string(rune('a'+i%26))})
	}
	long = append(long, chatstore.Msg{Role: chatstore.RoleUser, Text: "now ship the billing migration"})
	for _, tc := range []struct {
		name, opening string
		msgs          []chatstore.Msg
		check         func(got string) bool
	}{
		{"short chat has no separate opening", "fix the checkout budget cap", []chatstore.Msg{
			{Role: chatstore.RoleUser, Text: "fix the checkout budget cap"},
			{Role: chatstore.RoleSystem, Text: "Opened PR #12"},
			{Role: chatstore.RoleAssistant, Text: "  "},
			{Role: chatstore.RoleAssistant, Text: "Raised the cap to 40 and added a test."},
		}, func(got string) bool {
			return got == "User: fix the checkout budget cap\nAgent: Raised the cap to 40 and added a test."
		}},
		{"keeps the opening and the newest turns", "fix the checkout budget cap", long, func(got string) bool {
			return strings.HasPrefix(got, "Opening request:\nfix the checkout budget cap\n\nLatest messages:\n") &&
				strings.HasSuffix(got, "User: now ship the billing migration") &&
				len([]rune(got)) <= retitleDigestBudget && strings.Count(got, "Agent: ") < 30
		}},
		{"clips long messages", "", []chatstore.Msg{{Role: chatstore.RoleUser, Text: strings.Repeat("é", retitleMessageMax+50)}},
			func(got string) bool { return got == "User: "+strings.Repeat("é", retitleMessageMax)+"…" }},
		{"empty chat", "", []chatstore.Msg{{Role: chatstore.RoleSystem, Text: "note"}}, func(got string) bool { return got == "" }},
		{"scrubs credentials", "", []chatstore.Msg{{Role: chatstore.RoleAssistant,
			Text: "connected to mongodb+srv://poseidon:hunter2Swordfish@prod-0.mongodb.net/admin"}},
			func(got string) bool { return !strings.Contains(got, "hunter2Swordfish") }},
	} {
		if got := retitleDigest(tc.opening, tc.msgs); !tc.check(got) {
			t.Errorf("%s: digest = %q", tc.name, clipRunes(got, 400))
		}
	}
}

// TestRetitleChatQueuesDigestIntegration drives the endpoint against a live
// Postgres: the author's request queues a digest on the chat's own session, and
// nobody else's does. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
//
//	docker run -d -e POSTGRES_PASSWORD=test -e POSTGRES_DB=poseidon \
//	  -p 55432:5432 postgres:17
//	POSEIDON_TEST_DATABASE_URL='postgres://postgres:test@localhost:55432/poseidon?sslmode=disable' \
//	  go test ./gateway/internal/web/ -run RetitleChatQueues -v
func TestRetitleChatQueuesDigestIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)

	const (
		owner  = "retitle-owner@example.com"
		vessel = "session-retitle-host"
		extra  = "cht_retitleextra01"
	)
	chats := chatstore.New(database)

	author, err := chats.EnsureUser(ctx, owner, "Retitle Owner")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	ownChat, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, vessel, "")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey: %v", err)
	}
	extraChat, err := chats.EnsureChatOnVessel(ctx, author, chatstore.SourceDashboard, extra, vessel, "")
	if err != nil {
		t.Fatalf("EnsureChatBySourceKey extra: %v", err)
	}
	v := cliVessel(vessel, poseidonv1alpha1.VesselPhaseSleeping)
	v.Spec.Chat = ownChat
	v.OpenChat(extraChat, extra)
	h := newChatHandler(t, true, v)
	withChatStore(h, chats)
	for _, c := range []string{ownChat, extraChat} {
		if _, err := chats.Append(ctx, c, chatstore.AppendInput{Role: chatstore.RoleUser, AuthorID: author, Text: "fix the checkout budget cap"}); err != nil {
			t.Fatalf("Append user: %v", err)
		}
		if _, err := chats.Append(ctx, c, chatstore.AppendInput{Role: chatstore.RoleAssistant, Text: "Now migrating billing to the new ledger."}); err != nil {
			t.Fatalf("Append assistant: %v", err)
		}
	}

	retitle := func(chatID, email string) int {
		req := authed(httptest.NewRequest(http.MethodPost, "/api/chats/"+chatID+"/retitle", nil), "sub", email)
		rr := httptest.NewRecorder()
		h.HandleChats(rr, req)
		return rr.Code
	}

	if code := retitle(ownChat, "someone-else@example.com"); code != http.StatusForbidden {
		t.Fatalf("retitle by someone without access = %d, want 403", code)
	}
	if code := retitle(ownChat, owner); code != http.StatusAccepted {
		t.Fatalf("author retitle = %d, want 202", code)
	}
	if code := retitle(extraChat, owner); code != http.StatusAccepted {
		t.Fatalf("extra-session retitle = %d, want 202", code)
	}
	retitles := readVessel(t, h, vessel).Status.PendingRetitles
	if len(retitles) != 2 {
		t.Fatalf("queued %d retitles, want 2: %+v", len(retitles), retitles)
	}
	want := "User: fix the checkout budget cap\nAgent: Now migrating billing to the new ledger."
	if retitles[0].SessionKey != "" || retitles[0].Digest != want {
		t.Fatalf("own chat queued %+v, want the base pane", retitles[0])
	}
	if retitles[1].SessionKey != extra || retitles[1].Digest != want {
		t.Fatalf("extra chat queued %+v, want its own session key", retitles[1])
	}
}
