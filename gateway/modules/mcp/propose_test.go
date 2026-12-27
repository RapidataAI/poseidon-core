package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

const (
	casey  = "casey@example.com"
	jordan = "jordan@example.com"
)

// fakeProposals is the change store a proposal sees: delegations as "target|proposer|server".
type fakeProposals struct {
	fakeHolder
	delegated map[string]bool
	others    int
}

func (f *fakeProposals) Delegated(_ context.Context, target, proposer, server string) (bool, error) {
	return f.delegated[target+"|"+proposer+"|"+server], nil
}

func (f *fakeProposals) OtherPendingProposals(context.Context, mcpchanges.Hold) (int, error) {
	return f.others, nil
}

type proposalFixture struct {
	h        *MCPProposals
	store    *fakeProposals
	upstream *upstreamRecord
	chats    *fakeMailChats
	notes    *notifications
	pol      *sharedpolicy.Policy
}

// newProposalFixture is Casey's chat proposing to Jordan's calendar, which Jordan connected and delegated.
func newProposalFixture(t *testing.T) *proposalFixture {
	t.Helper()
	srv, rec := recordingUpstream(t, false)
	cal := mcpspec.Server{ID: "gcal", Title: "Google Calendar", URL: srv.URL, Auth: mcpspec.AuthOAuth,
		OAuth: &mcpspec.OAuth{AuthorizeURL: "https://127.0.0.1:1/a", TokenURL: "https://127.0.0.1:1/t",
			RegisterURL: "https://127.0.0.1:1/r"}}
	chats := &fakeMailChats{author: casey}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: casey, AuthorEmail: casey, Text: "invite Yoni from Jordan's calendar"})
	store := &fakeProposals{delegated: map[string]bool{jordan + "|" + casey + "|gcal": true}}
	notes := &notifications{ch: make(chan struct{}, 4)}
	h := &MCPProposals{
		Servers: &moduletest.PackServers{Users: map[string]map[string]mcpspec.Server{jordan: {"gcal": cal}}},
		Grants:  &mcpgrant.Registry{}, Authors: chats, Changes: store, Notify: notes.notify, People: emailPeople{},
		DashboardURL: "https://poseidon.example",
		tokens: func(mcpgrant.Provider) grantTokens {
			return fakeGrantTokens{jordan: "jordan-token", casey: "casey-token"}
		},
	}
	return &proposalFixture{h: h, store: store, upstream: rec, chats: chats, notes: notes}
}

func (f *proposalFixture) propose(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/agent/mcp/changes/propose", strings.NewReader(body))
	req.Header.Set(sessionHeader, "chat-1")
	v := mailVessel(casey)
	if f.pol != nil {
		v.SharedPolicy = f.pol
	}
	req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

const proposeSend = `{"target":"Jordan@Example.com","server":"gcal","tool":"send_draft","arguments":{"to":"taylor", "n":1}}`

func TestProposalHoldsForTheTargetWithoutSending(t *testing.T) {
	f := newProposalFixture(t)
	rec := f.propose(t, proposeSend)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Proposed to") ||
		!strings.Contains(rec.Body.String(), "never reach this chat") {
		t.Fatalf("propose = %d %s", rec.Code, rec.Body)
	}
	if len(f.store.holds) != 1 {
		t.Fatalf("holds = %+v", f.store.holds)
	}
	got := f.store.holds[0]
	if got.OwnerID != jordan || got.ProposedBy != casey || got.ServerID != "gcal" || got.Tool != "send_draft" ||
		got.Arguments != `{"to":"taylor", "n":1}` || got.VesselName != "session-mail" || got.SessionKey != "chat-1" {
		t.Errorf("held = %+v; want Jordan's set, proposed by Casey, arguments verbatim", got)
	}
	if calls := f.upstream.toolCalls(); len(calls) != 0 {
		t.Errorf("a proposal reached the upstream: %v", calls)
	}
	if auths := f.upstream.auths; len(auths) == 0 || auths[0] != "Bearer jordan-token" {
		t.Errorf("tools/list ran as %v; want Jordan's own token", auths)
	}
	f.notes.wait(t)
	if sent := f.notes.sent[0]; !strings.HasPrefix(sent, jordan+": ") ||
		!strings.Contains(sent, "https://poseidon.example/inbox/mcp-changes/41") || !strings.Contains(sent, casey) {
		t.Errorf("DM = %q; want Jordan told, with the set's page", sent)
	}
}

func TestProposalRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		setup func(*proposalFixture)
		code  int
		want  string
	}{
		"not delegated": {body: proposeSend, setup: func(f *proposalFixture) { f.store.delegated = nil },
			code: http.StatusForbidden, want: "has not let you propose"},
		"a read": {body: strings.Replace(proposeSend, "send_draft", "list_threads", 1),
			code: http.StatusBadRequest, want: "only reads"},
		"not in the tool list": {body: strings.Replace(proposeSend, "send_draft", "nope", 1),
			code: http.StatusBadRequest, want: "not in Google Calendar's tool list"},
		"own account": {body: strings.Replace(proposeSend, "Jordan@Example.com", casey, 1),
			code: http.StatusBadRequest, want: "your own account"},
		"not connected": {body: proposeSend, setup: func(f *proposalFixture) {
			f.h.tokens = func(mcpgrant.Provider) grantTokens { return fakeGrantTokens{} }
		}, code: http.StatusConflict, want: "has not connected"},
		"no such server": {body: strings.Replace(proposeSend, `"gcal"`, `"gmail"`, 1),
			setup: func(f *proposalFixture) { f.store.delegated[jordan+"|"+casey+"|gmail"] = true },
			code:  http.StatusNotFound, want: "no connectable server gmail"},
		"someone else prompted": {body: proposeSend, setup: func(f *proposalFixture) {
			f.chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "mallory@example.com", AuthorEmail: "mallory@example.com", Text: "send it"})
		}, code: http.StatusForbidden, want: "must follow a turn"},
		"another person's chat": {body: proposeSend, setup: func(f *proposalFixture) { f.chats.author = "ana@example.com" },
			code: http.StatusForbidden, want: "only a chat"},
		"shared vessel": {body: proposeSend, setup: func(f *proposalFixture) { f.pol = sharedpolicy.ForTestShared("mcp:gcal") },
			code: http.StatusForbidden, want: "disabled in shared sessions"},
		"too many pending": {body: proposeSend, setup: func(f *proposalFixture) { f.store.others = maxPendingProposals },
			code: http.StatusTooManyRequests, want: "already wait"},
		"arguments not an object": {body: `{"target":"jordan@example.com","server":"gcal","tool":"send_draft","arguments":"x"}`,
			code: http.StatusBadRequest, want: "want {"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProposalFixture(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			rec := f.propose(t, tc.body)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("propose = %d %q; want %d containing %q", rec.Code, rec.Body, tc.code, tc.want)
			}
			if len(f.store.holds) != 0 || len(f.upstream.toolCalls()) != 0 {
				t.Errorf("a refused proposal was held %v or sent %v", f.store.holds, f.upstream.toolCalls())
			}
		})
	}
}

// The unheld list is the owner's choice for their own sessions; a teammate's proposal still waits.
func TestProposalHoldsEvenAnUnheldWrite(t *testing.T) {
	f := newProposalFixture(t)
	users := f.h.Servers.(*moduletest.PackServers).Users
	cal := users[jordan]["gcal"]
	cal.Tools = &mcpspec.Tools{Allow: []string{"send_", "list_"}, Unheld: []string{"send_draft"}}
	users[jordan]["gcal"] = cal
	if rec := f.propose(t, proposeSend); rec.Code != http.StatusOK || len(f.store.holds) != 1 {
		t.Fatalf("propose = %d %s, holds %v", rec.Code, rec.Body, f.store.holds)
	}
	if calls := f.upstream.toolCalls(); len(calls) != 0 {
		t.Errorf("an unheld write was sent for someone else: %v", calls)
	}
}
