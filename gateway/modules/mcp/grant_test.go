package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec/mcpspectest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

type fakeGrantTokens map[string]string

func (f fakeGrantTokens) AccessToken(_ context.Context, email string) (string, error) {
	if t, ok := f[email]; ok {
		return t, nil
	}
	return "", mcpgrant.ErrNotConnected
}

// fakeMailChats is the calling chat as core's ChatAuthors reads it: who opened it, its turns.
type fakeMailChats struct {
	moduleapi.ChatAuthors
	author    string
	authorErr error
	recentErr error
	shared    bool
	mu        sync.Mutex
	msgs      []moduleapi.ChatTurn
}

func (*fakeMailChats) ReachesOnly(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakeMailChats) SharedBeyondOwner(context.Context, string, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shared, nil
}

func (f *fakeMailChats) add(m moduleapi.ChatTurn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
}

func (f *fakeMailChats) Author(context.Context, string, string) (string, bool, error) {
	if f.authorErr != nil {
		return "", false, f.authorErr
	}
	return f.author, f.author != "", nil
}

func (f *fakeMailChats) Recent(context.Context, string, string, int) ([]moduleapi.ChatTurn, error) {
	if f.recentErr != nil {
		return nil, f.recentErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleapi.ChatTurn(nil), f.msgs...), nil
}

func authorsOf(chats *fakeMailChats) moduleapi.ChatAuthors { return chats }

type notifications struct {
	mu   sync.Mutex
	sent []string
	ch   chan struct{}
}

func (n *notifications) notify(_ context.Context, email, text string) error {
	n.mu.Lock()
	n.sent = append(n.sent, email+": "+text)
	n.mu.Unlock()
	n.ch <- struct{}{}
	return nil
}

func (n *notifications) wait(t *testing.T) {
	t.Helper()
	select {
	case <-n.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("expected a notification")
	}
}

func (n *notifications) none(t *testing.T) {
	t.Helper()
	select {
	case <-n.ch:
		t.Fatalf("unexpected notification: %v", n.sent)
	case <-time.After(100 * time.Millisecond):
	}
}

// testProvider is Example Mail as its pack file describes it, pointed at upstream.
func testProvider(upstream string) mcpgrant.Provider {
	s, err := mcpspec.Parse("example-mail", mcpspectest.User("example-mail"))
	if err != nil {
		panic(err)
	}
	p, _ := (&mcpgrant.Registry{}).Provider(context.Background(), s)
	p.MCPURL = upstream
	return p
}

// mailVessel is the agent surface's caller: a vessel and the owner it runs for.
func mailVessel(owner string) moduleapi.Viewer {
	return moduleapi.Viewer{
		Surface: moduleapi.SurfaceAgent, Vessel: "session-mail", VesselOwnerID: owner,
		SharedPolicy: sharedpolicy.Private(),
	}
}

// upstreamMCP records what reached Example Mail and answers tools/list with a read tool, a write
// tool annotated as one, and a tool with no annotations at all.
func upstreamMCP(t *testing.T, sse bool) (*httptest.Server, *[]string) {
	t.Helper()
	srv, rec := recordingUpstream(t, sse)
	return srv, &rec.auths
}

type upstreamRecord struct {
	mu      sync.Mutex
	auths   []string
	methods []string
	calls   []string
}

func (u *upstreamRecord) toolCalls() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.calls...)
}

func recordingUpstream(t *testing.T, sse bool) (*httptest.Server, *upstreamRecord) {
	t.Helper()
	rec := &upstreamRecord{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req mcpgrant.RPCRequest
		_ = json.Unmarshal(body, &req)
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		rec.mu.Lock()
		rec.auths = append(rec.auths, r.Header.Get("Authorization"))
		rec.methods = append(rec.methods, req.Method)
		if req.Method == "tools/call" {
			rec.calls = append(rec.calls, p.Name)
		}
		rec.mu.Unlock()
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any = map[string]any{"content": []any{map[string]any{"type": "text", "text": "3 threads"}}}
		if req.Method == "tools/list" {
			result = map[string]any{"tools": []any{
				map[string]any{"name": "list_threads", "description": "List threads.", "annotations": map[string]any{"readOnlyHint": true}},
				map[string]any{"name": "send_draft", "description": "Send a draft.", "annotations": map[string]any{"readOnlyHint": false, "title": "Send draft"}},
				map[string]any{"name": "get_unannotated", "description": "No hints."},
			}}
		}
		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		w.Header().Set("Mcp-Session-Id", "upstream-session")
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: "+string(msg)+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(msg)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// writableProvider admits every tool but trash_*, as a pack file whose tools.allow names write prefixes.
func writableProvider(upstream string) mcpgrant.Provider {
	p := testProvider(upstream)
	p.AllowTool = func(name string) bool { return !strings.HasPrefix(name, "trash_") }
	return p
}

type fakeHolder struct {
	mu    sync.Mutex
	holds []mcpchanges.Hold
}

func (f *fakeHolder) Hold(_ context.Context, in mcpchanges.Hold) (*mcpchanges.Set, int, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds = append(f.holds, in)
	return &mcpchanges.Set{ID: 41, CallCount: len(f.holds)}, len(f.holds), 0, nil
}

func callMail(h *MCPGrantHandler, v moduleapi.Viewer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/agent/mcp/example-mail", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const (
	listReq = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	readReq = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_threads","arguments":{"query":"from:bob"}}}`
	sendReq = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send_draft","arguments":{}}}`
)

func TestExampleMailMCPListsWritesAsNeedingApproval(t *testing.T) {
	for _, sse := range []bool{false, true} {
		srv, auths := upstreamMCP(t, sse)
		h := &MCPGrantHandler{
			Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
			Authors:  authorsOf(&fakeMailChats{author: "jordan@example.com"}),
			Provider: writableProvider(srv.URL),
		}
		rec := callMail(h, mailVessel("jordan@example.com"), listReq)
		var resp struct {
			Result struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
				} `json:"tools"`
			} `json:"result"`
		}
		raw := rec.Body.String()
		if i := strings.Index(raw, "data: "); sse && i >= 0 {
			raw = strings.TrimSpace(raw[i+len("data: "):])
		}
		_ = json.Unmarshal([]byte(raw), &resp)
		got := map[string]string{}
		for _, tool := range resp.Result.Tools {
			got[tool.Name] = tool.Description
		}
		if got["list_threads"] != "List threads." || !strings.HasSuffix(got["send_draft"], mcpgrant.WriteNote) ||
			!strings.HasSuffix(got["get_unannotated"], mcpgrant.WriteNote) {
			t.Errorf("sse=%v: tools/list = %s; want reads untouched and every non-read-only tool marked", sse, rec.Body.String())
		}
		if got := (*auths)[0]; got != "Bearer sh-access" {
			t.Errorf("sse=%v: upstream Authorization = %q; want the owner's Example Mail token", sse, got)
		}
		if rec.Header().Get("Mcp-Session-Id") != "upstream-session" {
			t.Errorf("sse=%v: Mcp-Session-Id not passed back", sse)
		}
	}
}

func TestMCPToolsAllowStillBoundsTheList(t *testing.T) {
	srv, _ := upstreamMCP(t, false)
	p := writableProvider(srv.URL)
	p.AllowTool = func(name string) bool { return name != "get_unannotated" }
	h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors: authorsOf(&fakeMailChats{author: "jordan@example.com"}), Provider: p}
	if body := callMail(h, mailVessel("jordan@example.com"), listReq).Body.String(); strings.Contains(body, "get_unannotated") {
		t.Errorf("tools/list = %s; a tool outside tools.allow was listed", body)
	}
}

func TestMCPHoldsWriteCallWithoutForwarding(t *testing.T) {
	for name, tool := range map[string]string{"annotated write": "send_draft", "no annotations (fail closed)": "get_unannotated"} {
		srv, rec := recordingUpstream(t, false)
		holder := &fakeHolder{}
		h := &MCPGrantHandler{
			Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
			Authors:  authorsOf(&fakeMailChats{author: "jordan@example.com"}),
			Provider: writableProvider(srv.URL),
			Changes:  holder,
		}
		body := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"` + tool + `","arguments":{"to":"bob", "n":1}}}`
		out := callMail(h, mailVessel("jordan@example.com"), body).Body.String()
		var resp struct {
			ID     int `json:"id"`
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error any `json:"error"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.Error != nil || resp.ID != 3 || len(resp.Result.Content) != 1 ||
			!strings.Contains(resp.Result.Content[0].Text, "change set 41 on Example Mail (call 1 of 1)") ||
			!strings.Contains(resp.Result.Content[0].Text, "/agent/mcp/changes/41/summary") ||
			!strings.Contains(resp.Result.Content[0].Text, "/agent/mcp/changes/41/withdraw") ||
			!strings.Contains(resp.Result.Content[0].Text, "end your turn") {
			t.Errorf("%s: response = %s; want a JSON-RPC result naming the change set", name, out)
		}
		if calls := rec.toolCalls(); len(calls) != 0 {
			t.Errorf("%s: a held write reached the upstream: %v", name, calls)
		}
		if len(holder.holds) != 1 || holder.holds[0].Tool != tool || holder.holds[0].Arguments != `{"to":"bob", "n":1}` ||
			holder.holds[0].OwnerID != "jordan@example.com" || holder.holds[0].ServerID != "example-mail" {
			t.Errorf("%s: held = %+v; want the call with its arguments verbatim", name, holder.holds)
		}
	}
}

func TestMCPForwardsOnlyAnnotatedReads(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors: authorsOf(&fakeMailChats{author: "jordan@example.com"}), Provider: writableProvider(srv.URL), Changes: &fakeHolder{}}
	if out := callMail(h, mailVessel("jordan@example.com"), readReq).Body.String(); !strings.Contains(out, "3 threads") {
		t.Errorf("read = %s", out)
	}
	if calls := rec.toolCalls(); len(calls) != 1 || calls[0] != "list_threads" {
		t.Errorf("upstream tools/call = %v; want the read only", calls)
	}
}

// A write tools.unheld names is listed without the approval note and forwarded, never held.
func TestMCPForwardsUnheldWrites(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	p := writableProvider(srv.URL)
	p.UnheldTool = func(name string) bool { return name == "send_draft" }
	holder := &fakeHolder{}
	h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors: authorsOf(&fakeMailChats{author: "jordan@example.com"}), Provider: p, Changes: holder}
	list := callMail(h, mailVessel("jordan@example.com"), listReq).Body.String()
	if strings.Count(list, mcpgrant.WriteNote) != 1 {
		t.Errorf("tools/list = %s; want the note on get_unannotated only", list)
	}
	callMail(h, mailVessel("jordan@example.com"), sendReq)
	if calls := rec.toolCalls(); len(calls) != 1 || calls[0] != "send_draft" || len(holder.holds) != 0 {
		t.Errorf("upstream calls = %v, held = %+v; want the unheld write forwarded", calls, holder.holds)
	}
	// Shared vessels disable tools.unheld so tools/list also shows the approval note on send_draft.
	shared := mailVessel("jordan@example.com")
	shared.SharedPolicy = sharedpolicy.ForTestShared("mcp:example-mail")
	sharedList := callMail(h, shared, listReq).Body.String()
	if strings.Count(sharedList, mcpgrant.WriteNote) != 2 {
		t.Errorf("shared tools/list = %s; want approval note on both send_draft and get_unannotated", sharedList)
	}
}

// A tool the upstream does not list is refused even when tools.allow admits its name, so a blind
// call to a hidden write cannot slip through as an unclassified forward.
func TestMCPRefusesBlindCalls(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	holder := &fakeHolder{}
	h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors: authorsOf(&fakeMailChats{author: "jordan@example.com"}), Provider: writableProvider(srv.URL), Changes: holder}
	for name, body := range map[string]string{
		"unlisted":       `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_secret_admin","arguments":{}}}`,
		"outside allow":  `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"trash_thread","arguments":{}}}`,
		"batched write":  `[` + readReq + `,` + sendReq + `]`,
		"held, no store": "",
	} {
		hh := h
		if name == "held, no store" {
			hh = &MCPGrantHandler{Tokens: h.Tokens, Authors: h.Authors, Provider: h.Provider}
			body = sendReq
		}
		out := callMail(hh, mailVessel("jordan@example.com"), body).Body.String()
		if !strings.Contains(out, `"error"`) || strings.Contains(out, `"result"`) {
			t.Errorf("%s: response = %s; want a JSON-RPC error and nothing else", name, out)
		}
	}
	if calls := rec.toolCalls(); len(calls) != 0 || len(holder.holds) != 0 {
		t.Errorf("refused calls reached the upstream %v or were held %v", calls, holder.holds)
	}
}

func TestMCPWriteDMSaysChange(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	chats := &fakeMailChats{author: "jordan@example.com"}
	n := &notifications{ch: make(chan struct{}, 8)}
	holder := &fakeHolder{}
	h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"}, Authors: authorsOf(chats),
		Provider: writableProvider(srv.URL), Notify: n.notify, Changes: holder}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Text: "reply to bob", Seq: 1})
	if out := callMail(h, mailVessel("jordan@example.com"), readReq).Body.String(); !strings.Contains(out, `"error"`) {
		t.Fatalf("collaborator read = %s; want JSON-RPC refusal", out)
	}
	if out := callMail(h, mailVessel("jordan@example.com"), sendReq).Body.String(); !strings.Contains(out, `"error"`) {
		t.Fatalf("collaborator write = %s; want JSON-RPC refusal", out)
	}
	n.none(t)
	if calls := rec.toolCalls(); len(calls) != 0 || len(holder.holds) != 0 || len(rec.methods) != 0 {
		t.Fatalf("collaborator call reached upstream methods=%v calls=%v holds=%v", rec.methods, calls, holder.holds)
	}
	chats.add(moduleapi.ChatTurn{Role: roleUser, Origin: "github", Sender: "ci-bot", Text: "reply to bob", Seq: 2})
	callMail(h, mailVessel("jordan@example.com"), sendReq)
	n.wait(t)
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.sent) != 1 || !strings.Contains(n.sent[0], "asked to change your account") ||
		strings.Contains(n.sent[0], "used your account") {
		t.Errorf("DMs = %q; want only a change DM for the held write", n.sent)
	}
}

// lapsedTokens is a grant that was made and no longer serves.
type lapsedTokens struct{ lapse mcpgrant.Lapse }

func (l lapsedTokens) AccessToken(context.Context, string) (string, error) {
	return "", &oauthgrant.LapsedError{Lapse: l.lapse}
}

// The empty server's instructions and call errors say why the owner's account is absent.
func TestExampleMailMCPServesEmptyServerWithoutGrant(t *testing.T) {
	srv, auths := upstreamMCP(t, false)
	failed := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	cases := map[string]struct {
		tokens grantTokens
		author string
		want   string
	}{
		"owner never connected": {tokens: fakeGrantTokens{}, author: "riley@example.com",
			want: "No Example Mail account was ever connected for this session's owner. They connect one at https://p/settings/mcp-servers."},
		// A chat someone else opened on the owner's pod must not read the owner's mail.
		"chat authored by someone else": {tokens: fakeGrantTokens{"jordan@example.com": "sh-access"}, author: "riley@example.com",
			want: "not its vessel owner's own"},
		"refresh refused": {author: "jordan@example.com", tokens: lapsedTokens{mcpgrant.Lapse{Reason: oauthgrant.LapseRefused,
			At: &failed, Detail: "invalid_grant: Token has been expired or revoked."}},
			want: "grant expired or was revoked: renewing it failed on 2026-12-21 09:30 UTC (invalid_grant"},
		"revoked": {author: "jordan@example.com", tokens: lapsedTokens{mcpgrant.Lapse{Reason: oauthgrant.LapseRevoked,
			At: &failed, Detail: "token_revoked"}}, want: "grant was revoked: renewing it failed on 2026-12-21 09:30 UTC"},
		"server moved": {author: "jordan@example.com", tokens: lapsedTokens{mcpgrant.Lapse{Reason: oauthgrant.LapseMoved,
			At: &failed, Detail: "made for https://a/mcp; the server is now https://b/mcp"}},
			want: "connected Example Mail on 2026-12-21 09:30 UTC, but the server's address in their packs changed"},
	}
	for name, tc := range cases {
		owner := "jordan@example.com"
		if name == "owner never connected" {
			owner = "riley@example.com"
		}
		h := &MCPGrantHandler{Tokens: tc.tokens, Authors: authorsOf(&fakeMailChats{author: tc.author}), Provider: testProvider(srv.URL),
			SettingsURL: "https://p/settings/mcp-servers"}
		rec := callMail(h, mailVessel(owner), `[{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}},`+listReq+`]`)
		var resp []struct {
			Result struct {
				Instructions string `json:"instructions"`
				Tools        []any  `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp) != 2 || len(resp[1].Result.Tools) != 0 ||
			!strings.Contains(resp[0].Result.Instructions, tc.want) {
			t.Errorf("%s: initialize + tools/list = %s; want no tools and instructions with %q", name, rec.Body.String(), tc.want)
		}
		if rec := callMail(h, mailVessel(owner), readReq); !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: tools/call = %s; want an error with %q", name, rec.Body.String(), tc.want)
		}
		// Connecting gives a chat someone else opened no tools, so only the owner's own chats hear how they load.
		if got, want := strings.Contains(rec.Body.String(), "end your turn"), name != "chat authored by someone else"; got != want {
			t.Errorf("%s: initialize says to end the turn = %v; want %v: %s", name, got, want, rec.Body.String())
		}
	}
	if len(*auths) != 0 {
		t.Errorf("an unauthorized session reached Example Mail %d time(s)", len(*auths))
	}
}

func TestExampleMailMCPBlocksCollaboratorAndNotifiesAllowedRelays(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	chats := &fakeMailChats{author: "jordan@example.com"}
	n := &notifications{ch: make(chan struct{}, 8)}
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: testProvider(srv.URL),
		Notify:   n.notify,
	}
	v := mailVessel("jordan@example.com")

	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", AuthorEmail: "jordan@example.com", Seq: 1})
	if out := callMail(h, v, readReq).Body.String(); !strings.Contains(out, "3 threads") {
		t.Fatalf("owner read = %s", out)
	}
	n.none(t)

	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Text: "find mails about me", Seq: 2})
	if out := callMail(h, v, readReq).Body.String(); !strings.Contains(out, `"error"`) || !strings.Contains(out, "riley@example.com") {
		t.Fatalf("collaborator read = %s; want refusal naming collaborator", out)
	}
	n.none(t)
	if calls := rec.toolCalls(); len(calls) != 1 {
		t.Fatalf("upstream calls = %v; want collaborator read blocked", calls)
	}

	chats.add(moduleapi.ChatTurn{Role: roleUser, Origin: "github", Sender: "ci-bot", Text: "check PR mail", Seq: 3})
	if out := callMail(h, v, readReq).Body.String(); !strings.Contains(out, "3 threads") {
		t.Fatalf("github relay read = %s", out)
	}
	n.wait(t)
	n.mu.Lock()
	got := n.sent[0]
	n.mu.Unlock()
	if !strings.HasPrefix(got, "jordan@example.com: ") ||
		!strings.Contains(got, "ci-bot (github)") || !strings.Contains(got, "from:bob") || !strings.Contains(got, "check PR mail") {
		t.Errorf("notification = %q; want owner DMed with relay, query and prompt", got)
	}
	callMail(h, v, readReq)
	n.none(t)

	chats.add(moduleapi.ChatTurn{Role: roleUser, Origin: originTerminal, Seq: 4})
	if out := callMail(h, v, readReq).Body.String(); !strings.Contains(out, `"error"`) {
		t.Fatalf("terminal read = %s; want JSON-RPC refusal", out)
	}
	n.none(t)
}

func TestMCPIsolationBlocksCrossUserAndNonAllowlistedOrigins(t *testing.T) {
	cases := []struct {
		name       string
		turn       moduleapi.ChatTurn
		recentErr  error
		pol        *sharedpolicy.Policy
		polSet     bool
		sessionKey string
		unheld     bool
		body       string
		wantAllow  bool
		wantHold   bool
		wantCode   int
	}{
		{name: "collaborator author email", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1}, body: readReq},
		{name: "collaborator write blocked before serveCalls", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1}, body: sendReq},
		{name: "terminal turn blocked", turn: moduleapi.ChatTurn{Role: roleUser, Origin: originTerminal, Seq: 1}, body: readReq},
		{name: "shared vessel without server blocks read", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared(), polSet: true, body: readReq, wantCode: http.StatusForbidden},
		{name: "shared vessel without server blocks tools/list", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared(), polSet: true, body: listReq, wantCode: http.StatusForbidden},
		{name: "nil policy fails closed", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", Seq: 1}, pol: nil, polSet: true, body: readReq, wantCode: http.StatusForbidden},
		{name: "shared vessel with server allows collaborator read", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq, wantAllow: true},
		{name: "shared vessel with server allows terminal read", turn: moduleapi.ChatTurn{Role: roleUser, Origin: originTerminal, Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq, wantAllow: true},
		{name: "shared vessel with server holds unheld write for owner approval", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, unheld: true, body: sendReq, wantHold: true},
		{name: "shared vessel with server still blocks external sender email", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "slack", SenderEmail: "bob@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq},
		{name: "shared vessel with server still blocks external identified non-owner", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "slack", AuthorID: "riley@example.com", SenderEmail: "riley@example.com", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq},
		{name: "shared vessel with server still blocks stakeholder anonymous", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "stakeholder", Sender: "Alice", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq},
		{name: "shared vessel with server still blocks unknown anonymous origin", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "chat", Sender: "Guest", Seq: 1}, pol: sharedpolicy.ForTestShared("mcp:example-mail"), polSet: true, body: readReq},
		{name: "external sender email", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "slack", SenderEmail: "bob@example.com", Seq: 1}, body: readReq},
		{name: "stakeholder anonymous", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "stakeholder", Sender: "Alice", Seq: 1}, body: readReq},
		{name: "unknown anonymous origin", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "chat", Sender: "Guest", Seq: 1}, body: readReq},
		{name: "unheld write by collaborator", turn: moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1}, unheld: true, body: sendReq},
		{name: "recent DB error fails closed", recentErr: errors.New("db down"), body: readReq},
		{name: "forged session key on recent", recentErr: moduleapi.ErrNoChat, sessionKey: "forged-key", body: readReq},
		{name: "allowlisted vcs relay", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "vcs", Sender: "ci-bot", Seq: 1}, body: readReq, wantAllow: true},
		{name: "allowlisted parent relay", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "parent", Sender: "flagship", Seq: 1}, body: readReq, wantAllow: true},
		{name: "allowlisted child relay", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "child", Sender: "worker", Seq: 1}, body: readReq, wantAllow: true},
		{name: "allowlisted peer relay", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "peer", Sender: "sibling", Seq: 1}, body: readReq, wantAllow: true},
		{name: "allowlisted mcp relay", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "mcp", Sender: "changes", Seq: 1}, body: readReq, wantAllow: true},
		{name: "peer relay naming an unproven person", turn: moduleapi.ChatTurn{Role: roleUser, Origin: "peer", SenderEmail: "eve@example.com", Seq: 1}, body: readReq},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := recordingUpstream(t, false)
			p := writableProvider(srv.URL)
			if tc.unheld {
				p.UnheldTool = func(name string) bool { return name == "send_draft" }
			}
			chats := &fakeMailChats{author: "jordan@example.com", recentErr: tc.recentErr}
			if tc.turn.Role != "" {
				chats.add(tc.turn)
			}
			holder := &fakeHolder{}
			h := &MCPGrantHandler{
				Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
				Authors:  authorsOf(chats),
				Provider: p,
				Changes:  holder,
			}
			req := httptest.NewRequest(http.MethodPost, "/agent/mcp/example-mail", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.sessionKey != "" {
				req.Header.Set(sessionHeader, tc.sessionKey)
			}
			v := mailVessel("jordan@example.com")
			if tc.polSet {
				v.SharedPolicy = tc.pol
			}
			req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, req)
			out := rw.Body.String()
			if tc.wantHold {
				if len(holder.holds) != 1 || len(rec.toolCalls()) != 0 {
					t.Fatalf("got holds=%d calls=%v body=%s; want 1 held write and 0 forwarded calls", len(holder.holds), rec.toolCalls(), out)
				}
				return
			}
			if tc.wantAllow {
				if strings.Contains(out, `"error"`) || len(rec.toolCalls()) != 1 {
					t.Fatalf("got body=%s calls=%v; want allowed call", out, rec.toolCalls())
				}
				return
			}
			if tc.wantCode != 0 {
				if rw.Code != tc.wantCode || len(rec.methods) != 0 {
					t.Fatalf("got status=%d body=%s methods=%v; want %d with 0 upstream requests", rw.Code, out, rec.methods, tc.wantCode)
				}
				return
			}
			if !strings.Contains(out, `"error"`) || len(rec.methods) != 0 || len(holder.holds) != 0 {
				t.Fatalf("got body=%s methods=%v holds=%v; want refusal with 0 upstream requests or holds", out, rec.methods, holder.holds)
			}
		})
	}
}

func TestMCPOwnRelayNotifiesUnlessPrivateRead(t *testing.T) {
	cases := []struct {
		name, origin, body string
		pol                *sharedpolicy.Policy
		unheld             bool
		wantDM             string
	}{
		{name: "parent read", origin: "parent", body: readReq, pol: sharedpolicy.Private()},
		{name: "child read", origin: "child", body: readReq, pol: sharedpolicy.Private()},
		{name: "peer read", origin: "peer", body: readReq, pol: sharedpolicy.Private()},
		{name: "read on a shared vessel", origin: "parent", body: readReq, pol: sharedpolicy.ForTestShared("mcp:example-mail"), wantDM: "used your account"},
		{name: "held write", origin: "parent", body: sendReq, pol: sharedpolicy.Private(), wantDM: "asked to change your account"},
		{name: "unheld write", origin: "parent", body: sendReq, pol: sharedpolicy.Private(), unheld: true, wantDM: "used your account"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := recordingUpstream(t, false)
			p := writableProvider(srv.URL)
			if tc.unheld {
				p.UnheldTool = func(name string) bool { return name == "send_draft" }
			}
			chats := &fakeMailChats{author: "jordan@example.com"}
			chats.add(moduleapi.ChatTurn{Role: roleUser, Origin: tc.origin, Sender: "session-other", Text: "look it up", Seq: 1})
			n := &notifications{ch: make(chan struct{}, 8)}
			h := &MCPGrantHandler{Tokens: fakeGrantTokens{"jordan@example.com": "sh-access"}, Authors: authorsOf(chats),
				Provider: p, Notify: n.notify, Changes: &fakeHolder{}}
			v := mailVessel("jordan@example.com")
			v.SharedPolicy = tc.pol
			if out := callMail(h, v, tc.body).Body.String(); strings.Contains(out, `"error"`) {
				t.Fatalf("call = %s; want it served", out)
			}
			if tc.wantDM == "" {
				n.none(t)
				return
			}
			n.wait(t)
			n.mu.Lock()
			defer n.mu.Unlock()
			if len(n.sent) != 1 || !strings.Contains(n.sent[0], tc.wantDM) {
				t.Errorf("DMs = %q; want one that says %q", n.sent, tc.wantDM)
			}
		})
	}
}

func TestMCPIsolationRejectsForgedSessionKeyAtAccountOwner(t *testing.T) {
	srv, auths := upstreamMCP(t, false)
	chats := &fakeMailChats{author: ""}
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: testProvider(srv.URL),
	}
	req := httptest.NewRequest(http.MethodPost, "/agent/mcp/example-mail", strings.NewReader(readReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessionHeader, "forged-session")
	req = req.WithContext(moduleapi.WithViewer(req.Context(), mailVessel("jordan@example.com")))
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if !strings.Contains(rw.Body.String(), "not its vessel owner's own") || len(*auths) != 0 {
		t.Fatalf("forged session key got body=%s auths=%d; want disconnected with 0 upstream hits", rw.Body.String(), len(*auths))
	}
}

func TestMCPIsolationBlocksNonDiscoveryMethodsAndGET(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	chats := &fakeMailChats{author: "jordan@example.com"}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 1})
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: writableProvider(srv.URL),
	}
	v := mailVessel("jordan@example.com")

	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"mail://1"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/subscribe","params":{"uri":"mail://1"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"secret"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/templates/list"}`,
		`{"jsonrpc":"2.0","id":6,"method":"prompts/list"}`,
	} {
		out := callMail(h, v, body).Body.String()
		if !strings.Contains(out, `"error"`) {
			t.Errorf("method %s = %s; want JSON-RPC error", body, out)
		}
	}

	for _, lastID := range []string{"", "evt-42"} {
		req := httptest.NewRequest(http.MethodGet, "/agent/mcp/example-mail", nil)
		req.Header.Set("Accept", "text/event-stream")
		if lastID != "" {
			req.Header.Set("Last-Event-ID", lastID)
		}
		req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET (Last-Event-ID=%q) status = %d; want 405", lastID, rw.Code)
		}
	}

	// Collaborator DELETE and unsupported HTTP methods (PUT) must never reach upstream.
	for _, tc := range []struct {
		method string
		want   int
	}{
		{http.MethodDelete, http.StatusForbidden},
		{http.MethodPut, http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(tc.method, "/agent/mcp/example-mail", nil)
		req = req.WithContext(moduleapi.WithViewer(req.Context(), v))
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != tc.want {
			t.Errorf("%s status = %d; want %d", tc.method, rw.Code, tc.want)
		}
	}

	rec.mu.Lock()
	methods := append([]string(nil), rec.methods...)
	rec.mu.Unlock()
	if len(methods) != 0 {
		t.Fatalf("blocked non-discovery/GET requests reached upstream: %v", methods)
	}

	if out := callMail(h, v, listReq).Body.String(); !strings.Contains(out, "list_threads") {
		t.Fatalf("discovery tools/list should still succeed for collaborator turn, got: %s", out)
	}
}

type notifyResponseWriter struct {
	*httptest.ResponseRecorder
	onFirstWrite chan struct{}
	once         sync.Once
}

func (n *notifyResponseWriter) Write(p []byte) (int, error) {
	nw, err := n.ResponseRecorder.Write(p)
	if nw > 0 {
		n.once.Do(func() { close(n.onFirstWrite) })
	}
	return nw, err
}

func TestMCPIsolationRevokesActiveGETSSEStream(t *testing.T) {
	sendSecond := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/first\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-sendSecond
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/secret\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	chats := &fakeMailChats{author: "jordan@example.com"}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", AuthorEmail: "jordan@example.com", Seq: 1})
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: testProvider(srv.URL),
	}
	req := httptest.NewRequest(http.MethodGet, "/agent/mcp/example-mail", nil)
	req.Header.Set("Accept", "text/event-stream")
	req = req.WithContext(moduleapi.WithViewer(req.Context(), mailVessel("jordan@example.com")))
	rw := &notifyResponseWriter{ResponseRecorder: httptest.NewRecorder(), onFirstWrite: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rw, req)
	}()
	select {
	case <-rw.onFirstWrite:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first SSE event")
	}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "riley@example.com", AuthorEmail: "riley@example.com", Seq: 2})
	close(sendSecond)
	<-done

	got := rw.Body.String()
	if !strings.Contains(got, "notifications/first") {
		t.Fatalf("expected first event before collaborator turn, got %q", got)
	}
	if strings.Contains(got, "notifications/secret") {
		t.Fatalf("second event leaked after collaborator turn: %q", got)
	}
}

func TestMCPSSEStreamCutsWhenPrivateVesselBecomesShared(t *testing.T) {
	sendSecond := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/first\"}\n\n"))
		w.(http.Flusher).Flush()
		<-sendSecond
		_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/secret\"}\n\n"))
		w.(http.Flusher).Flush()
	}))
	t.Cleanup(srv.Close)

	chats := &fakeMailChats{author: "jordan@example.com"}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", AuthorEmail: "jordan@example.com", Seq: 1})
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: testProvider(srv.URL),
	}
	req := httptest.NewRequest(http.MethodGet, "/agent/mcp/example-mail", nil)
	req.Header.Set("Accept", "text/event-stream")
	req = req.WithContext(moduleapi.WithViewer(req.Context(), mailVessel("jordan@example.com")))
	rw := &notifyResponseWriter{ResponseRecorder: httptest.NewRecorder(), onFirstWrite: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rw, req)
	}()
	select {
	case <-rw.onFirstWrite:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first SSE event")
	}
	chats.mu.Lock()
	chats.shared = true
	chats.mu.Unlock()
	close(sendSecond)
	<-done

	got := rw.Body.String()
	if !strings.Contains(got, "notifications/first") || strings.Contains(got, "notifications/secret") {
		t.Fatalf("SSE after private->shared transition = %q; want only first event", got)
	}
}

func TestMCPIsolationFailsClosedWhenUserTurnEvictedFromWindow(t *testing.T) {
	srv, rec := recordingUpstream(t, false)
	chats := &fakeMailChats{author: "jordan@example.com"}
	for i := range promptedWindow {
		chats.add(moduleapi.ChatTurn{Role: "assistant", Text: "working", Seq: int64(i + 1)})
	}
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: writableProvider(srv.URL),
	}
	out := callMail(h, mailVessel("jordan@example.com"), readReq).Body.String()
	if !strings.Contains(out, `"error"`) || len(rec.toolCalls()) != 0 {
		t.Fatalf("window-evicted history got body=%s calls=%v; want fail-closed refusal", out, rec.toolCalls())
	}
}

func TestMCPConcurrentToolsCacheInitialization(t *testing.T) {
	srv, _ := recordingUpstream(t, false)
	chats := &fakeMailChats{author: "jordan@example.com"}
	chats.add(moduleapi.ChatTurn{Role: roleUser, AuthorID: "jordan@example.com", AuthorEmail: "jordan@example.com", Seq: 1})
	h := &MCPGrantHandler{
		Tokens:   fakeGrantTokens{"jordan@example.com": "sh-access"},
		Authors:  authorsOf(chats),
		Provider: writableProvider(srv.URL),
		Changes:  &fakeHolder{},
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			out := callMail(h, mailVessel("jordan@example.com"), readReq).Body.String()
			if !strings.Contains(out, "3 threads") {
				t.Errorf("concurrent read = %s", out)
			}
		})
	}
	wg.Wait()
}
