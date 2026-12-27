package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

const publicURL = "https://poseidon.example.internal"

func registered(h *moduletest.Host) []string {
	var out []string
	for _, r := range h.Routes() {
		line := string(r.Surface) + " " + r.Pattern
		if reason, ok := r.Note.QuietReason(); ok {
			line += " (quiet: " + reason + ")"
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

// Change sets, their Inbox bucket, overlay, relay and note kind are there whenever the module
// is; connect, the callback, the proxy and summaries only with a public URL, as in core.
func TestRegistrationsFollowThePublicURL(t *testing.T) {
	host := moduletest.New(t, New())
	if got := registered(host); !slices.Equal(got, []string{"dashboard /api/mcp-changes/"}) {
		t.Errorf("without a public URL: %v", got)
	}
	src := host.InboxSources()
	if len(src) != 1 || src[0].Bucket() != (moduleapi.InboxBucket{Key: "mcpChanges", Kind: "mcp_change", Order: 30}) {
		t.Errorf("inbox = %v", src)
	}
	ov := host.SessionOverlays()
	if len(ov) != 1 || !slices.Equal(ov[0].Keys, []string{"pendingMcpChanges"}) || !ov[0].Pending {
		t.Errorf("overlays = %+v", ov)
	}
	if !host.RelayEcho("Change set 12 on Google Drive was approved by a@example.com and applied: all 1 call(s) succeeded.") {
		t.Error("a change-set wake prompt would render as a user turn")
	}
	if host.RelayEcho("Change set the title to foo") {
		t.Error("a human turn that merely starts with 'Change set' was dropped")
	}
	if w := host.Workers(); !slices.Equal(w, []string{"change-set-sweeper"}) {
		t.Errorf("workers = %v", w)
	}

	host = moduletest.New(t, New(), moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL+"/"))
	want := []string{
		"agent /agent/mcp/ (quiet: MCP proxy; a held write renders as a change-set card)",
		"agent /agent/mcp/changes/ (quiet: a change set's summary, or its withdrawal by the holding session)",
		"agent /agent/mcp/changes/propose (quiet: a proposal renders as a change-set card)",
		"dashboard /api/connections",
		"dashboard /api/connections/",
		"dashboard /api/mcp-changes/",
		"dashboard /api/mcp-delegations",
		"page /api/connections/{id}/connect",
		"page /api/connections/{id}/connect/{$}",
		"page /auth/mcp/callback",
	}
	if got := registered(host); !slices.Equal(got, want) {
		t.Errorf("with a public URL:\n got %v\nwant %v", got, want)
	}
}

// A bad OAuth configuration fails the module, and only it.
func TestABadOAuthConfigurationFailsTheModule(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"org clients":     {"POSEIDON_MCP_OAUTH_CLIENTS": "{"},
		"secret missing":  {"POSEIDON_MCP_OAUTH_CLIENTS": `[{"tokenOrigin":"https://slack.com","clientID":"1.2"}]`},
		"public redirect": {"POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL": "http://poseidon.example.com/cb"},
		"own host":        {"POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL": publicURL + "/auth/mcp/callback"},
		"undeclared path": {"POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL": "https://public.example/oauth/mcp-callback"},
	} {
		opts := []moduletest.Option{moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL)}
		for k, v := range env {
			opts = append(opts, moduletest.WithEnv(k, v))
		}
		host := moduletest.NewHost(t, New().Manifest(), opts...)
		if err := New().Provision(context.Background(), host); err == nil {
			t.Errorf("%s: provisioned", name)
		}
	}
}

// The public redirect URL's host forwards the provider's redirect, query untouched, to the callback,
// and serves the client metadata document whose URL is the client_id it names.
func TestThePublicRedirectHost(t *testing.T) {
	host := moduletest.New(t, New(), moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL),
		moduletest.WithEnv("POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL", "https://poseidon.example.com/auth/mcp/callback"))
	w := host.Do(nil, "GET", "https://poseidon.example.com/auth/mcp/callback?state=s&code=c", "")
	if w.Code != http.StatusFound || w.Header().Get("Location") != publicURL+"/auth/mcp/callback?state=s&code=c" {
		t.Fatalf("public redirect = %d %q", w.Code, w.Header().Get("Location"))
	}
	w = host.Do(nil, "GET", "https://poseidon.example.com/auth/mcp/client.json", "")
	var doc struct {
		ClientID     string   `json:"client_id"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &doc) != nil {
		t.Fatalf("client metadata = %d %s", w.Code, w.Body)
	}
	if doc.ClientID != "https://poseidon.example.com/auth/mcp/client.json" || doc.AuthMethod != "none" ||
		!slices.Equal(doc.RedirectURIs, []string{"https://poseidon.example.com/auth/mcp/callback"}) {
		t.Errorf("client metadata = %+v", doc)
	}
}

// The Settings list and the connect leg serve the signed-in person; a server their packs do
// not ship as oauth cannot be connected, and an unknown one proxies as an empty server.
func TestConnectionsAndProxyThroughTheModule(t *testing.T) {
	example, _ := mcpspec.Parse("Example", []byte("url: https://mcp.example.com/mcp\n"))
	example.Pack = "org/acme"
	servers := &moduletest.PackServers{Users: map[string]map[string]mcpspec.Server{"ana@example.com": {"Example": example}}}
	host := moduletest.New(t, New(), moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL), moduletest.WithPackMCP(servers))
	ana := &moduleapi.Viewer{UserID: "ana@example.com", Email: "ana@example.com", Surface: moduleapi.SurfaceDashboard}
	w := host.Do(ana, "GET", "/api/connections", "")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) !=
		`[{"id":"Example","title":"Example","pack":"org/acme","auth":"none","available":true,"connected":false}]` {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	page := &moduleapi.Viewer{UserID: "ana@example.com", Email: "ana@example.com", Surface: moduleapi.SurfacePage}
	for _, path := range []string{"/api/connections/Example/connect", "/api/connections/Example/connect/"} {
		if w := host.Do(page, "GET", path, ""); w.Code != http.StatusBadRequest {
			t.Errorf("connect a key-less server at %s = %d %s", path, w.Code, w.Body)
		}
	}
	// Below the connect leg is the list's, as core's /api/connections/ routing had it.
	if w := host.Do(ana, "GET", "/api/connections/Example/connect/x", ""); !strings.Contains(w.Body.String(), "want GET /api/connections") {
		t.Errorf("below the connect leg = %d %s", w.Code, w.Body)
	}
	if w := host.Do(nil, "GET", "/auth/mcp/callback?state=x", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("callback without a person = %d", w.Code)
	}
	vessel := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "session-a", VesselOwnerID: "ana@example.com"}
	w = host.Do(vessel, "POST", "/agent/mcp/nope", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(w.Body.String(), `"tools":[]`) {
		t.Errorf("unknown server = %d %s", w.Code, w.Body)
	}
	if w := host.Do(nil, "POST", "/agent/mcp/nope", `{}`); w.Code != http.StatusUnauthorized {
		t.Errorf("proxy without a vessel = %d", w.Code)
	}
}

func TestPromptedByLabels(t *testing.T) {
	user := func(m moduleapi.ChatTurn) map[moduletest.ChatOf][]moduleapi.ChatTurn {
		m.Role = roleUser
		return map[moduletest.ChatOf][]moduleapi.ChatTurn{{Vessel: "session-a"}: {m}}
	}
	for _, tc := range []struct {
		name       string
		authors    moduleapi.ChatAuthors
		label      string
		identified bool
	}{
		{"no store", nil, "an unrecorded session", false},
		{"no chat row", &moduletest.Authors{}, "a session with no chat record", false},
		{"unreadable", failingAuthors{}, "an unreadable chat", false},
		{"no human turn", &moduletest.Authors{History: map[moduletest.ChatOf][]moduleapi.ChatTurn{{Vessel: "session-a"}: {{Role: "assistant"}}}},
			"a session with no recorded prompt", false},
		{"terminal", &moduletest.Authors{History: user(moduleapi.ChatTurn{Origin: originTerminal})},
			"someone typing in the session terminal (sender not recorded)", false},
		{"author", &moduletest.Authors{History: user(moduleapi.ChatTurn{AuthorID: "Ana@example.com", AuthorEmail: "Ana@example.com"})}, "Ana@example.com", true},
		{"relay sender", &moduletest.Authors{History: user(moduleapi.ChatTurn{SenderEmail: "b@example.com", Origin: "example_chat"})},
			"b@example.com (example_chat)", true},
	} {
		h := &MCPGrantHandler{Authors: tc.authors}
		_, label, _, _, identified := h.promptedBy(context.Background(), "session-a", "")
		if label != tc.label || identified != tc.identified {
			t.Errorf("%s: label %q identified %v, want %q %v", tc.name, label, identified, tc.label, tc.identified)
		}
	}
}

type failingAuthors struct{ moduleapi.ChatAuthors }

func (failingAuthors) Author(context.Context, string, string) (string, bool, error) {
	return "", false, nil
}
func (failingAuthors) Recent(context.Context, string, string, int) ([]moduleapi.ChatTurn, error) {
	return nil, errors.New("page")
}

// A held set shows in the Inbox and on the session card, only its owner sees the calls and decides, and
// each decision is noted in the chat and wakes it. Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestChangeSetLoop(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t, New())
	if _, err := pool.Exec(ctx, `DELETE FROM mcp.mcp_change_sets`); err != nil {
		t.Fatal(err)
	}
	drive := mcpspec.Server{ID: "drive", Title: "Google Drive", URL: "https://127.0.0.1:1/mcp", Auth: mcpspec.AuthOAuth,
		OAuth: &mcpspec.OAuth{AuthorizeURL: "https://127.0.0.1:1/a", TokenURL: "https://127.0.0.1:1/t", RegisterURL: "https://127.0.0.1:1/r"}}
	host := moduletest.New(t, New(), moduletest.WithDB(pool), moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL),
		moduletest.WithPackMCP(&moduletest.PackServers{Vessels: map[string]map[string]mcpspec.Server{"session-a": {"drive": drive}}}))
	if !slices.Equal(host.Workers(), []string{"change-set-sweeper"}) {
		t.Fatalf("workers = %v", host.Workers())
	}
	hold := func(tool string) *mcpchanges.Set {
		set, _, _, err := mcpchanges.New(pool).Hold(ctx, mcpchanges.Hold{VesselName: "session-a", SessionKey: "chat-" + tool,
			OwnerID: "ana@example.com", ServerID: "drive", ServerTitle: "Google Drive", MCPURL: drive.URL, Tool: tool,
			Arguments: `{"name":"q3.doc"}`})
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	applied, rejected := hold("create_file"), hold("delete_file")

	items := host.InboxItems(ctx, "mcpChanges", moduleapi.InboxRequest{Owner: "ana@example.com",
		Vessels: []moduleapi.InboxVessel{{Name: "session-a", Title: "Quarterly docs"}}})
	if len(items) != 2 || items[0].ChangeID == 0 || items[0].Title != "Quarterly docs" || items[0].Reason != "Google Drive: 1 held change(s)" {
		t.Fatalf("inbox = %+v", items)
	}
	rows, err := host.SessionOverlays()[0].Read(ctx, moduleapi.Viewer{}, []moduleapi.OverlayRow{{Vessel: "session-a"}, {Vessel: "session-b"}})
	if err != nil || len(rows) != 2 || len(rows[1]) != 0 {
		t.Fatalf("overlay = %v, %v", rows, err)
	}
	if raw, _ := json.Marshal(rows[0]); !strings.Contains(string(raw), `"pendingMcpChanges":[{"id":`) || strings.Contains(string(raw), `"calls"`) {
		t.Fatalf("overlay row = %s", raw)
	}

	ana := &moduleapi.Viewer{UserID: "ana@example.com", Email: "ana@example.com", Surface: moduleapi.SurfaceDashboard}
	bob := &moduleapi.Viewer{UserID: "bob@example.com", Email: "bob@example.com", Surface: moduleapi.SurfaceDashboard}
	path := "/api/mcp-changes/" + strconv.FormatInt(applied.ID, 10)
	var seen struct {
		SHA256 string `json:"sha256"`
		Calls  []any  `json:"calls"`
	}
	if w := host.Do(bob, "GET", path, ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "q3.doc") ||
		strings.Contains(w.Body.String(), "sha256") {
		t.Fatalf("someone else's view = %d %s", w.Code, w.Body)
	}
	w := host.Do(ana, "GET", path, "")
	if err := json.Unmarshal(w.Body.Bytes(), &seen); err != nil || len(seen.Calls) != 1 || seen.SHA256 != applied.SHA256 {
		t.Fatalf("owner's view = %d %s", w.Code, w.Body)
	}
	for who, want := range map[*moduleapi.Viewer]string{bob: `"error":"forbidden"`, ana: `"error":"hash_mismatch"`} {
		if w := host.Do(who, "POST", path+"/approve", `{"sha256":"0"}`); !strings.Contains(w.Body.String(), want) {
			t.Errorf("approve as %s = %d %s, want %s", who.Email, w.Code, w.Body, want)
		}
	}
	if w := host.Do(ana, "POST", path+"/approve", `{"sha256":"`+seen.SHA256+`"}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"state":"failed"`) {
		t.Fatalf("approve = %d %s; want the set failed, its upstream unreachable", w.Code, w.Body)
	}
	if w := host.Do(ana, "POST", "/api/mcp-changes/"+strconv.FormatInt(rejected.ID, 10)+"/reject", `{"reason":"not now"}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"state":"rejected"`) {
		t.Fatalf("reject = %d %s", w.Code, w.Body)
	}

	notes, wakes := host.ChatNotes(), host.Injected()
	if len(notes) != 2 || notes[0].Action.Kind != ActionMCPFailed || notes[1].Action.Kind != ActionMCPRejected ||
		notes[0].To != (moduleapi.ChatRef{Vessel: "session-a", SessionKey: "chat-create_file"}) || notes[0].Action.Ref != strconv.FormatInt(applied.ID, 10) {
		t.Errorf("notes = %+v", notes)
	}
	if len(wakes) != 2 || wakes[0].Relay != "mcp-change" || !strings.HasPrefix(wakes[1].Prompt, "Change set "+strconv.FormatInt(rejected.ID, 10)+" on Google Drive was rejected") {
		t.Errorf("wakes = %+v", wakes)
	}
	if items := host.InboxItems(ctx, "mcpChanges", moduleapi.InboxRequest{Owner: "ana@example.com"}); len(items) != 0 {
		t.Errorf("decided sets still in the Inbox: %+v", items)
	}
}

// Jordan lets Casey propose to his calendar: Casey's proposal waits in his Inbox on its own page, flags none
// of Casey's chats as needing Casey, and revoking the delegation rejects it. Skipped without a database.
func TestProposalLoop(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t, New())
	for _, q := range []string{`DELETE FROM mcp.mcp_change_sets`, `DELETE FROM mcp.mcp_delegations`} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	cal := mcpspec.Server{ID: "gcal", Title: "Google Calendar", URL: "https://127.0.0.1:1/mcp", Auth: mcpspec.AuthOAuth,
		OAuth: &mcpspec.OAuth{AuthorizeURL: "https://127.0.0.1:1/a", TokenURL: "https://127.0.0.1:1/t", RegisterURL: "https://127.0.0.1:1/r"}}
	host := moduletest.New(t, New(), moduletest.WithDB(pool), moduletest.WithEnv("GATEWAY_PUBLIC_URL", publicURL),
		moduletest.WithPackMCP(&moduletest.PackServers{Users: map[string]map[string]mcpspec.Server{jordan: {"gcal": cal}}}),
		moduletest.WithUsers(emailPeople{}))
	routes := registered(host)
	if !slices.Contains(routes, "agent /agent/mcp/changes/propose (quiet: a proposal renders as a change-set card)") ||
		!slices.Contains(routes, "dashboard /api/mcp-delegations") {
		t.Fatalf("routes = %v", routes)
	}

	me := &moduleapi.Viewer{UserID: jordan, Email: jordan, Surface: moduleapi.SurfaceDashboard}
	for body, want := range map[string]int{
		`{"proposer":"casey@example.com","serverId":"gcal"}`:  http.StatusOK,
		`{"proposer":"jordan@example.com","serverId":"gcal"}`: http.StatusBadRequest,
		`{"proposer":"casey@example.com","serverId":"gmail"}`: http.StatusBadRequest,
	} {
		if w := host.Do(me, "POST", "/api/mcp-delegations", body); w.Code != want {
			t.Errorf("POST %s = %d %s; want %d", body, w.Code, w.Body, want)
		}
	}
	if w := host.Do(me, "GET", "/api/mcp-delegations", ""); !strings.Contains(w.Body.String(), `"proposer":"casey@example.com","serverId":"gcal"`) {
		t.Fatalf("GET = %d %s", w.Code, w.Body)
	}
	if w := host.Do(&moduleapi.Viewer{UserID: casey, Email: casey, Surface: moduleapi.SurfaceDashboard}, "GET", "/api/mcp-delegations", ""); w.Body.String() != "[]\n" {
		t.Errorf("Casey sees Jordan's delegations: %s", w.Body)
	}

	set, _, _, err := mcpchanges.New(pool).Hold(ctx, mcpchanges.Hold{VesselName: "session-casey", SessionKey: "chat-1",
		OwnerID: jordan, ProposedBy: casey, ServerID: "gcal", ServerTitle: "Google Calendar", MCPURL: cal.URL,
		Tool: "create_event", Arguments: `{"summary":"Yoni"}`})
	if err != nil {
		t.Fatal(err)
	}
	items := host.InboxItems(ctx, "mcpChanges", moduleapi.InboxRequest{Owner: jordan})
	if len(items) != 1 || items[0].ChangeID != set.ID || items[0].Vessel != "" || items[0].Title != "Proposed by "+casey {
		t.Fatalf("Jordan's inbox = %+v; want the proposal, opening its own page", items)
	}
	ov := host.SessionOverlays()[0]
	needs, err := ov.ReadSummary(ctx, moduleapi.Viewer{}, []moduleapi.OverlayRow{{Vessel: "session-casey"}})
	if err != nil || len(needs) != 1 || needs[0].NeedsYou {
		t.Errorf("needs you = %+v, %v; Casey's chat waits on Jordan, not on him", needs, err)
	}
	rows, err := ov.Read(ctx, moduleapi.Viewer{}, []moduleapi.OverlayRow{{Vessel: "session-casey"}})
	raw, _ := json.Marshal(rows[0][overlayKey])
	if err != nil || ov.Asks(overlayKey, raw) != "" || !strings.Contains(string(raw), `"proposedBy":"casey@example.com"`) {
		t.Errorf("Casey's card = %s, %v, ask %q; want the proposal shown without asking him", raw, err, ov.Asks(overlayKey, raw))
	}
	if ov.Asks(overlayKey, json.RawMessage(`[{"id":1},{"id":2,"proposedBy":"x@y"}]`)) == "" {
		t.Error("a chat's own held set no longer asks its person")
	}

	if w := host.Do(me, "DELETE", "/api/mcp-delegations?proposer=casey@example.com&serverId=gcal", ""); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}
	got, _ := mcpchanges.New(pool).Get(ctx, set.ID)
	if got.State != mcpchanges.StateRejected || !strings.Contains(got.RejectReason, "stopped letting you propose") {
		t.Errorf("after revoking, the proposal = %+v", got)
	}
	if wakes := host.Injected(); len(wakes) != 1 || wakes[0].To.Vessel != "session-casey" || !strings.Contains(wakes[0].Prompt, "rejected") {
		t.Errorf("wakes = %+v; want Casey's chat told", wakes)
	}
}
