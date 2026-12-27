package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func TestMCPChangeNote(t *testing.T) {
	ok, bad := "{}", "boom"
	cases := []struct {
		set        mcpchanges.Set
		kind, want string
		absent     string
	}{
		{mcpchanges.Set{ID: 1, ServerTitle: "Google Drive", State: mcpchanges.StateExecuted, DecidedBy: "a@example.com",
			Calls: []mcpchanges.Call{{Tool: "create_file", Arguments: `{"secret":"doc body"}`, Result: &ok}}},
			ActionMCPApplied, "**Google Drive** change set #1 applied, approved by a@example.com\n\n`create_file`", "doc body"},
		{mcpchanges.Set{ID: 2, ServerTitle: "Google Docs", State: mcpchanges.StateRejected, DecidedBy: "a@example.com",
			RejectReason: "not\nnow"}, ActionMCPRejected, "rejected by a@example.com. Nothing was changed.\n\n> not now", ""},
		{mcpchanges.Set{ID: 3, ServerID: "gmail", State: mcpchanges.StateExpired}, ActionMCPExpired,
			"**gmail** change set #3 expired", ""},
		{mcpchanges.Set{ID: 5, ServerTitle: "Gmail", State: mcpchanges.StateWithdrawn, RejectReason: "wrong\nthread"},
			ActionMCPWithdrawn, "**Gmail** change set #5 withdrawn by the session before a decision. Nothing was changed.\n\n> wrong thread", ""},
		{mcpchanges.Set{ID: 4, ServerTitle: "Sheets", State: mcpchanges.StateFailed, DecidedBy: "a@example.com",
			Calls: []mcpchanges.Call{{Tool: "update_cells", Result: &ok}, {Tool: "update_cells", Result: &bad, IsError: true}, {Tool: "insert_rows"}}},
			ActionMCPFailed, "1 of 3 call(s) applied\n\n`update_cells` · `update_cells` (failed) · `insert_rows` (not sent)", "boom"},
	}
	for _, c := range cases {
		text, kind := mcpChangeNote(&c.set)
		if kind != c.kind || !strings.Contains(text, c.want) {
			t.Errorf("set %d: got %q %q, want kind %q containing %q", c.set.ID, kind, text, c.kind, c.want)
		}
		if c.absent != "" && strings.Contains(text, c.absent) {
			t.Errorf("set %d: note leaks %q: %q", c.set.ID, c.absent, text)
		}
	}
}

type fakeHeldSets map[int64]*mcpchanges.Set

func (f fakeHeldSets) Get(_ context.Context, id int64) (*mcpchanges.Set, error) {
	if s, ok := f[id]; ok {
		return s, nil
	}
	return nil, mcpchanges.ErrNotFound
}

func (f fakeHeldSets) SetSummary(context.Context, int64, string, string, string) (*mcpchanges.Set, error) {
	return nil, mcpchanges.ErrNotFound
}

// The chat that held a set reads every call's full result; another chat or vessel gets 404, and a
// proposer's chat sees what was sent but not the owner's answer.
func TestAgentReadsItsChangeSet(t *testing.T) {
	url := `{"content":[{"type":"text","text":"https://s3.example/up?X-Amz-Signature=` + strings.Repeat("a", 5000) + `"}]}`
	sets := fakeHeldSets{
		1: {ID: 1, VesselName: "ves-a", SessionKey: "chat1", State: mcpchanges.StateExecuted, ServerID: "luma", ServerTitle: "Luma",
			Calls: []mcpchanges.Call{{Tool: "create_image_upload_url", Result: &url}, {Tool: "never"}}},
		2: {ID: 2, VesselName: "ves-a", SessionKey: "chat1", ProposedBy: "casey@example.com", State: mcpchanges.StateExecuted, ServerID: "gcal",
			Calls: []mcpchanges.Call{{Tool: "create_event", Result: &url}}},
	}
	h := &MCPAgentChanges{Store: sets}
	for _, tc := range []struct {
		name, path, vessel, session string
		status                      int
		want, absent                string
	}{
		{"owner's chat", "/agent/mcp/changes/1", "ves-a", "chat1", http.StatusOK,
			`"result":"https://s3.example/up?X-Amz-Signature=` + strings.Repeat("a", 5000) + `"`, ""},
		{"unsent call", "/agent/mcp/changes/1", "ves-a", "chat1", http.StatusOK, `{"tool":"never","sent":false}`, ""},
		{"another chat", "/agent/mcp/changes/1", "ves-a", "chat2", http.StatusNotFound, "no change set 1", "Amz"},
		{"another vessel", "/agent/mcp/changes/1", "ves-b", "chat1", http.StatusNotFound, "no change set 1", "Amz"},
		{"proposal", "/agent/mcp/changes/2", "ves-a", "chat1", http.StatusOK, `{"tool":"create_event","sent":true}`, "Amz"},
		{"missing", "/agent/mcp/changes/9", "ves-a", "chat1", http.StatusNotFound, "no change set 9", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set(sessionHeader, tc.session)
		req = req.WithContext(moduleapi.WithViewer(req.Context(), moduleapi.Viewer{Vessel: tc.vessel, SharedPolicy: sharedpolicy.Private()}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) ||
			(tc.absent != "" && strings.Contains(w.Body.String(), tc.absent)) {
			t.Errorf("%s: %d %s, want %d containing %q", tc.name, w.Code, w.Body, tc.status, tc.want)
		}
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		vessel string
		pol    *sharedpolicy.Policy
		turn   moduleapi.ChatTurn
		status int
	}{
		{"owner turn unshared", http.MethodGet, "/agent/mcp/changes/1", "", "ves-a", sharedpolicy.Private(),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, http.StatusOK},
		{"shared without server blocks GET", http.MethodGet, "/agent/mcp/changes/1", "", "ves-a", sharedpolicy.ForTestShared(),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, http.StatusForbidden},
		{"shared without server still 404s other vessel set", http.MethodGet, "/agent/mcp/changes/1", "", "ves-b", sharedpolicy.ForTestShared(),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, http.StatusNotFound},
		{"shared without server blocks summary", http.MethodPost, "/agent/mcp/changes/1/summary", `{"summary":"x"}`, "ves-a", sharedpolicy.ForTestShared(),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, http.StatusForbidden},
		{"shared with server allows collaborator GET", http.MethodGet, "/agent/mcp/changes/1", "", "ves-a", sharedpolicy.ForTestShared("mcp:luma"),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", Seq: 1}, http.StatusOK},
		{"shared blocks delegated proposal even when server allowed", http.MethodGet, "/agent/mcp/changes/2", "", "ves-a", sharedpolicy.ForTestShared("mcp:gcal"),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, http.StatusForbidden},
		{"collaborator turn blocks GET when private", http.MethodGet, "/agent/mcp/changes/1", "", "ves-a", sharedpolicy.Private(),
			moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", Seq: 1}, http.StatusForbidden},
		{"terminal turn blocks GET when private", http.MethodGet, "/agent/mcp/changes/1", "", "ves-a", sharedpolicy.Private(),
			moduleapi.ChatTurn{Role: roleUser, Origin: originTerminal, Seq: 1}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chats := &fakeMailChats{author: "jordan@example.com"}
			chats.add(tc.turn)
			ah := &MCPAgentChanges{Store: sets, Authors: chats}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set(sessionHeader, "chat1")
			v := moduleapi.Viewer{Vessel: tc.vessel, VesselOwnerID: "jordan@example.com", SharedPolicy: tc.pol}
			req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
			w := httptest.NewRecorder()
			ah.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Errorf("%s: got %d %s, want %d", tc.name, w.Code, w.Body, tc.status)
			}
		})
	}
}
