package mcpgrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
)

func TestReadTools(t *testing.T) {
	cases := map[string]struct {
		read  func(string) bool
		allow []string
		deny  []string
	}{
		"example-mail": {
			read:  exampleMail().AllowTool,
			allow: []string{"list_threads", "get_thread", "get_message", "query_email_and_calendar", "get_availability"},
			deny:  []string{"send_draft", "create_or_update_draft", "trash_thread", "update_thread", "mark_spam", "unsubscribe", "undo_send", ""},
		},
		"slack": {
			read: Slack().AllowTool,
			allow: []string{"slack_search_public", "slack_search_public_and_private", "slack_read_channel",
				"slack_read_thread", "slack_read_canvas", "slack_read_user_profile", "slack_search_users"},
			deny: []string{"slack_send_message", "slack_send_message_draft", "slack_schedule_message",
				"slack_create_canvas", "slack_update_canvas", "slack_add_reaction", ""},
		},
	}
	for name, tc := range cases {
		for _, tool := range tc.allow {
			if !tc.read(tool) {
				t.Errorf("%s: %q blocked; want allowed", name, tool)
			}
		}
		for _, tool := range tc.deny {
			if tc.read(tool) {
				t.Errorf("%s: %q allowed; want blocked", name, tool)
			}
		}
	}
	for scope := range strings.SplitSeq(Slack().Scopes, ",") {
		if strings.Contains(scope, "write") {
			t.Errorf("Slack requests write scope %q", scope)
		}
	}
}

func TestInspectSeparatesBlockedCalls(t *testing.T) {
	in, err := Inspect([]byte(`[
		{"jsonrpc":"2.0","id":1,"method":"tools/list"},
		{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_thread","arguments":{"id":"x"}}},
		{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send_draft"}}
	]`), exampleMail().AllowTool)
	if err != nil {
		t.Fatal(err)
	}
	if !in.Batch || !in.ListIDs["1"] || len(in.Calls) != 1 || len(in.Blocked) != 1 || in.Blocked[0].Name != "send_draft" {
		t.Errorf("Inspect = %+v", in)
	}
	// The body is forwarded as sent: keys encoding/json folds together must not pass.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"send_draft"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_draft","Name":"get_thread"}}`,
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_thread"},"paramſ":{"name":"send_draft"}}]`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_draft","name":"get_thread"}}`,
	} {
		if _, err := Inspect([]byte(body), exampleMail().AllowTool); err == nil {
			t.Errorf("Inspect(%s) passed; want duplicate-key error", body)
		}
	}
}

func TestFilterToolsListMarksEveryToolNotReadOnly(t *testing.T) {
	msg := []byte(`{"jsonrpc":"2.0","id":7,"result":{"tools":[
		{"name":"list_threads","description":"List.","annotations":{"readOnlyHint":true}},
		{"name":"get_weird","annotations":{"readOnlyHint":false}},
		{"name":"get_bare","description":"Bare."},
		{"name":"send_draft","annotations":{"readOnlyHint":true}}]}}`)
	var out struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(FilterToolsList(msg, map[string]bool{"7": true}, exampleMail().AllowTool, nil, nil), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tool := range out.Result.Tools {
		got[tool.Name] = tool.Description
	}
	if len(got) != 3 || got["list_threads"] != "List." || got["get_weird"] != WriteNote || got["get_bare"] != "Bare.\n\n"+WriteNote {
		t.Errorf("filtered = %v; want send_draft dropped by tools.allow and every non-read-only tool marked", got)
	}
	if other := FilterToolsList(msg, map[string]bool{"8": true}, exampleMail().AllowTool, nil, nil); !bytes.Equal(other, msg) {
		t.Errorf("a response to another request was rewritten")
	}
	for _, id := range []string{`7.0`, `"7"`} {
		in, err := Inspect([]byte(`{"jsonrpc":"2.0","id":`+id+`,"method":"tools/list"}`), exampleMail().AllowTool)
		if err != nil || bytes.Equal(FilterToolsList(msg, in.ListIDs, exampleMail().AllowTool, nil, nil), msg) {
			t.Errorf("request id %s: a re-serialized response id 7 escaped the filter (%v)", id, err)
		}
	}
}

func TestToolCacheFailsClosed(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	c := &ToolCache{now: func() time.Time { return now }}
	fetches := 0
	list := func(context.Context) ([]Tool, error) {
		fetches++
		return []Tool{{Name: "get_doc", ReadOnly: true}, {Name: "update_doc", Title: "Update document"}}, nil
	}
	ctx := context.Background()
	for name, want := range map[string]Kind{"get_doc": KindRead, "update_doc": KindWrite, "made_up": KindUnknown} {
		if _, k, err := c.Classify(ctx, "k", name, list); err != nil || k != want {
			t.Errorf("Classify(%s) = %v, %v; want %v", name, k, err, want)
		}
	}
	if fetches != 1 {
		t.Errorf("fetches = %d; a fresh list must answer known and unknown names without refetching", fetches)
	}
	now = now.Add(toolRefetchEvery + time.Second)
	if _, k, _ := c.Classify(ctx, "k", "made_up", list); k != KindUnknown || fetches != 2 {
		t.Errorf("a miss after %s = %v with %d fetches; want one refetch, still unknown", toolRefetchEvery, k, fetches)
	}
	if _, k, err := c.Classify(ctx, "other", "get_doc", func(context.Context) ([]Tool, error) {
		return nil, errors.New("upstream down")
	}); err == nil || k != KindUnknown {
		t.Errorf("fetch error = %v, %v; want the error and KindUnknown", k, err)
	}
	if tool := ToolFromList(map[string]any{"name": "x", "annotations": map[string]any{"readOnlyHint": "true"}}); tool.ReadOnly {
		t.Error(`readOnlyHint "true" (a string) is not the boolean true`)
	}
}

func TestFilterSSEKeepsEventFraming(t *testing.T) {
	in := "event: message\nid: a1\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"send_draft\"},{\"name\":\"get_thread\"}]}}\n\n"
	var out bytes.Buffer
	flushes := 0
	if err := FilterSSE(strings.NewReader(in), &out, map[string]bool{"1": true}, exampleMail().AllowTool, nil, nil, func() { flushes++ }); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "event: message\nid: a1\ndata: ") || !strings.HasSuffix(got, "\n\n") {
		t.Errorf("framing lost: %q", got)
	}
	if strings.Contains(got, "send_draft") || !strings.Contains(got, "get_thread") || flushes != 1 {
		t.Errorf("filtered = %q, flushes = %d", got, flushes)
	}
}

func TestClientExchangeAndRefreshUsePKCEAndClientID(t *testing.T) {
	var forms []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/register":
			_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "client_1"})
		case "/token":
			_ = r.ParseForm()
			forms = append(forms, r.PostForm)
			if r.PostForm.Get("refresh_token") == "dead" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "refresh_token": "rt2", "expires_in": 3600})
		}
	}))
	defer srv.Close()
	p := exampleMail()
	p.RegisterURL, p.TokenURL = srv.URL+"/register", srv.URL+"/token"
	c := NewClient(p, "https://poseidon.test/auth/example-mail/callback")
	ctx := context.Background()

	id, err := c.Register(ctx)
	if err != nil || id != "client_1" {
		t.Fatalf("Register = %q, %v", id, err)
	}
	u, _ := url.Parse(c.AuthorizeURLFor(id, "st", "verifier"))
	if u.Query().Get("code_challenge") != oauthgrant.Challenge("verifier") || u.Query().Get("code_challenge_method") != "S256" ||
		u.Query().Get("resource") != p.MCPURL {
		t.Errorf("authorize URL = %s", u)
	}
	tok, err := c.Exchange(ctx, id, "code", "verifier")
	if err != nil || tok.AccessToken != "at" || tok.RefreshToken != "rt2" || tok.ClientID != id || tok.ExpiresAt.IsZero() {
		t.Fatalf("Exchange = %+v, %v", tok, err)
	}
	if forms[0].Get("code_verifier") != "verifier" || forms[0].Get("client_id") != id {
		t.Errorf("exchange form = %v", forms[0])
	}
	if _, err := c.Refresh(ctx, id, "dead"); !errors.Is(err, ErrRejected) {
		t.Errorf("Refresh(dead) err = %v; want ErrRejected", err)
	}
}

func TestSlackExchangeUsesSecretAndPinsWorkspace(t *testing.T) {
	var forms []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		forms = append(forms, r.PostForm)
		switch r.PostForm.Get("code") {
		case "other-team":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "access_token": "xoxe.xoxp-1", "team": map[string]string{"id": "T_OTHER"}})
		case "bad":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_code"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "access_token": "xoxe.xoxp-1",
				"refresh_token": "xoxe-1", "expires_in": 43200, "team": map[string]string{"id": "T_ACME"}})
		}
	}))
	defer srv.Close()
	p := Slack()
	p.TokenURL, p.ClientID, p.ClientSecret, p.TeamID = srv.URL, "123.456", "shh", "T_ACME"
	c := NewClient(p, "https://poseidon.test/auth/slack/callback")
	ctx := context.Background()

	if id, err := c.Register(ctx); err != nil || id != "123.456" {
		t.Fatalf("Register = %q, %v; want the pre-registered client id", id, err)
	}
	if u, _ := url.Parse(c.AuthorizeURLFor("123.456", "st", "v")); u.Query().Get("team") != "T_ACME" || u.Query().Get("resource") != "" {
		t.Errorf("authorize URL = %s", u)
	}
	tok, err := c.Exchange(ctx, "123.456", "good", "v")
	if err != nil || tok.TeamID != "T_ACME" || tok.RefreshToken != "xoxe-1" {
		t.Fatalf("Exchange = %+v, %v", tok, err)
	}
	if forms[0].Get("client_secret") != "shh" {
		t.Errorf("token form = %v; want the client secret", forms[0])
	}
	if _, err := c.Exchange(ctx, "123.456", "other-team", "v"); !errors.Is(err, ErrWrongWorkspace) {
		t.Errorf("foreign workspace err = %v; want ErrWrongWorkspace", err)
	}
	if _, err := c.Exchange(ctx, "123.456", "bad", "v"); !errors.Is(err, ErrRejected) {
		t.Errorf("ok:false err = %v; want ErrRejected", err)
	}
}

func TestProviderConfigured(t *testing.T) {
	if !exampleMail().Configured() {
		t.Error("Example Mail registers dynamically and should always be configured")
	}
	p := Slack()
	p.ClientID, p.ClientSecret = "", ""
	if p.Configured() {
		t.Error("Slack without an app should be unconfigured")
	}
	p.ClientID, p.ClientSecret = "123.456", "shh"
	if !p.Configured() {
		t.Error("Slack with an app should be configured")
	}
}

func TestDiscovererRequiresHTTPSEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name    string
		authz   string
		token   string
		reg     string
		wantErr bool
	}{
		{"valid https with registration", "https://auth.example/authorize", "https://auth.example/token", "https://auth.example/register", false},
		{"valid https without registration", "https://auth.example/authorize", "https://auth.example/token", "", false},
		{"http authorize endpoint", "http://auth.example/authorize", "https://auth.example/token", "", true},
		{"javascript authorize endpoint", "javascript:alert(1)", "https://auth.example/token", "", true},
		{"http token endpoint", "https://auth.example/authorize", "http://auth.example/token", "", true},
		{"http registration endpoint", "https://auth.example/authorize", "https://auth.example/token", "http://auth.example/register", true},
		{"https without host", "https:///authorize", "https://auth.example/token", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var as *httptest.Server
			as = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/.well-known/oauth-authorization-server" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"issuer":                 as.URL,
						"authorization_endpoint": tc.authz,
						"token_endpoint":         tc.token,
						"registration_endpoint":  tc.reg,
					})
					return
				}
				http.NotFound(w, r)
			}))
			defer as.Close()
			d := &Discoverer{HTTP: as.Client()}
			got, err := d.Discover(context.Background(), as.URL+"/mcp")
			if tc.wantErr {
				if !errors.Is(err, ErrNoMetadata) {
					t.Fatalf("Discover() = %+v, %v; want ErrNoMetadata", got, err)
				}
				return
			}
			if err != nil || got.AuthorizeURL != tc.authz || got.TokenURL != tc.token || got.RegisterURL != tc.reg {
				t.Fatalf("Discover() = %+v, %v; want matching https endpoints", got, err)
			}
		})
	}
}
