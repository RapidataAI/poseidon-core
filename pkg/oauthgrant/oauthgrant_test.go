package oauthgrant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func TestPublicRouteForwardsQueryVerbatim(t *testing.T) {
	host, path, fwd, err := PublicRoute("https://poseidon.example.com/auth/mcp/callback", "https://poseidon.example.internal/auth/mcp/callback")
	if err != nil {
		t.Fatal(err)
	}
	routes := moduletest.NewHost(t, moduleapi.Manifest{ID: "mcp", Title: "MCP", Owners: []string{"@octocat"}})
	routes.Hosts().Path(host, path, fwd)
	h := routes.Handler(nil)
	raw := "state=ab%2Bc&code=4%2F0Ab_x-y&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fdrive.readonly&iss=https%3A%2F%2Faccounts.google.com"
	for _, c := range []struct {
		method, host, target string
		code                 int
		loc                  string
	}{
		{"GET", "poseidon.example.com", "/auth/mcp/callback?" + raw, http.StatusFound,
			"https://poseidon.example.internal/auth/mcp/callback?" + raw},
		{"GET", "Poseidon.Example.com:443", "/auth/mcp/callback?error=access_denied", http.StatusFound,
			"https://poseidon.example.internal/auth/mcp/callback?error=access_denied"},
		{"GET", "poseidon.example.com", "/auth/mcp/callback", http.StatusFound, "https://poseidon.example.internal/auth/mcp/callback"},
		{"POST", "poseidon.example.com", "/auth/mcp/callback?" + raw, http.StatusMethodNotAllowed, ""},
		{"GET", "poseidon.example.com", "/auth/mcp/callbackx", http.StatusNotFound, ""},
		{"GET", "poseidon.example.internal", "/auth/mcp/callback?" + raw, http.StatusNotFound, ""},
	} {
		req := httptest.NewRequest(c.method, "http://"+c.host+c.target, nil)
		req.Host = c.host
		req.AddCookie(&http.Cookie{Name: "poseidon_mcp_flow", Value: "x"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.code || rec.Header().Get("Location") != c.loc || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s %s%s = %d %q; want %d %q", c.method, c.host, c.target, rec.Code, rec.Header().Get("Location"), c.code, c.loc)
		}
	}
	for _, bad := range []string{"https://poseidon.example.internal/auth/mcp/callback", "http://poseidon.example.com/cb",
		"https://poseidon.example.com", "https://poseidon.example.com/cb?x=1", "https://poseidon.example.com/oauth/mcp-callback",
		"https://poseidon.example.com/auth/mcp/callbackx", "https://poseidon.example.com/webhook/github"} {
		if _, _, _, err := PublicRoute(bad, "https://poseidon.example.internal/auth/mcp/callback"); err == nil {
			t.Errorf("PublicRoute(%s) accepted", bad)
		}
	}
}

func newTestStore(t *testing.T, refresh Refresher) (*Store, *moduletest.Vault) {
	t.Helper()
	vault := &moduletest.Vault{}
	return NewStore("notes-mail", vault, refresh), vault
}

func TestStoreRenewsNearExpiryAndPersistsRotation(t *testing.T) {
	var presented []string
	store, _ := newTestStore(t, func(_ context.Context, clientID, rt string) (Token, error) {
		presented = append(presented, clientID+"/"+rt)
		return Token{AccessToken: "at2", RefreshToken: "rt2", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	ctx := context.Background()
	if err := store.Save(ctx, "jordan@example.com", Token{ClientID: "c1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		tok, err := store.AccessToken(ctx, "jordan@example.com")
		if err != nil || tok != "at2" {
			t.Fatalf("read %d = %q, %v; want the renewed token", i, tok, err)
		}
	}
	if len(presented) != 1 || presented[0] != "c1/rt1" {
		t.Errorf("refresher calls = %v; want one, with the stored client and refresh token", presented)
	}
	st, _ := store.Status(ctx, "jordan@example.com")
	if !st.Connected || st.ConnectedAt == nil {
		t.Errorf("Status = %+v", st)
	}
}

// A grant that stops renewing reads as lapsed, with when and the server's words, until it renews again.
func TestStoreReportsNotConnected(t *testing.T) {
	refuse := true
	store, _ := newTestStore(t, func(context.Context, string, string) (Token, error) {
		if refuse {
			return Token{}, fmt.Errorf("%w: 400 Bad Request: invalid_grant", ErrRejected)
		}
		return Token{AccessToken: "at2", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	first := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	store.Now = func() time.Time { return first }
	ctx := context.Background()
	if _, err := store.AccessToken(ctx, "nobody@example.com"); !errors.Is(err, ErrNotConnected) || LapseOf(err) != nil {
		t.Errorf("no grant: err = %v; want not connected with no lapse", err)
	}
	_ = store.Save(ctx, "jordan@example.com", Token{ClientID: "c1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: first})
	for i, now := range []time.Time{first, first.Add(time.Hour)} {
		store.Now = func() time.Time { return now }
		_, err := store.AccessToken(ctx, "jordan@example.com")
		l := LapseOf(err)
		if !errors.Is(err, ErrNotConnected) || l == nil || l.Reason != LapseRefused || !l.At.Equal(first) || l.Detail != "400 Bad Request: invalid_grant" {
			t.Errorf("refused renewal %d: err = %v, lapse %+v; want refused at the first refusal", i, err, l)
		}
	}
	if st, _ := store.Status(ctx, "jordan@example.com"); !st.Connected || st.Lapse == nil || !st.Lapse.At.Equal(first) {
		t.Errorf("Status after a refusal = %+v; want connected with the lapse", st)
	}
	refuse = false
	if tok, err := store.AccessToken(ctx, "jordan@example.com"); err != nil || tok != "at2" {
		t.Fatalf("renewal after the refusal = %q, %v", tok, err)
	}
	if st, _ := store.Status(ctx, "jordan@example.com"); st.Lapse != nil {
		t.Errorf("Status after renewing = %+v; want the lapse cleared", st)
	}
	if err := store.Delete(ctx, "jordan@example.com"); err != nil {
		t.Fatal(err)
	}
	if st, _ := store.Status(ctx, "jordan@example.com"); st.Connected || st.Lapse != nil {
		t.Errorf("still connected after Delete")
	}
}

// A grant is the vault entry of kind <server id> for the person, in the data layout the
// store wrote before the vault: existing grants keep their Secret (secretvault pins its name).
func TestGrantsKeepTheirVaultEntry(t *testing.T) {
	store, vault := newTestStore(t, nil)
	ctx := context.Background()
	if err := store.Save(ctx, "jordan@example.com", Token{ClientID: "c1", AccessToken: "at1"}); err != nil {
		t.Fatal(err)
	}
	e, ok, err := vault.Get(ctx, "notes-mail", "jordan@example.com")
	if err != nil || !ok || e.UserID != "jordan@example.com" || string(e.Data[keyClientID]) != "c1" || string(e.Data[keyAccessToken]) != "at1" {
		t.Fatalf("grant entry = %+v %v %v", e, ok, err)
	}
}

// A grant written before the vault still reads, renews and disconnects.
func TestStoreKeepsPreVaultGrants(t *testing.T) {
	vault := &moduletest.Vault{}
	ctx := context.Background()
	if err := vault.Put(ctx, moduleapi.VaultEntry{Kind: "notes-mail", UserID: "jordan@example.com", Data: map[string][]byte{
		"client-id": []byte("c1"), "access-token": []byte("old"), "refresh-token": []byte("rt1"),
		"expires-at": []byte(time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))}}); err != nil {
		t.Fatal(err)
	}
	store := NewStore("notes-mail", vault, func(context.Context, string, string) (Token, error) {
		return Token{AccessToken: "new", RefreshToken: "rt2", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	if tok, err := store.AccessToken(ctx, "jordan@example.com"); err != nil || tok != "new" {
		t.Fatalf("AccessToken = %q, %v", tok, err)
	}
	if tok, _ := store.AccessToken(ctx, "jordan@example.com"); tok != "new" {
		t.Fatalf("the renewed pair was not persisted: %q", tok)
	}
	if err := store.Delete(ctx, "jordan@example.com"); err != nil {
		t.Fatal(err)
	}
	if st, _ := store.Status(ctx, "jordan@example.com"); st.Connected {
		t.Fatal("still connected after Delete")
	}
}

// A server id whose entry name the vault did not write (core's poseidon-env-user-…) never
// reads as a grant, and is never overwritten or deleted.
func TestStoreNeverTouchesCoreSecretsUnderAGrantName(t *testing.T) {
	vault := &moduletest.Vault{}
	vault.Foreign("env-user", "jordan@example.com")
	store := NewStore("env-user", vault, nil)
	ctx := context.Background()
	if st, err := store.Status(ctx, "jordan@example.com"); err != nil || st.Connected {
		t.Fatalf("Status = %+v, %v; want a foreign Secret to read as not connected", st, err)
	}
	if _, err := store.AccessToken(ctx, "jordan@example.com"); err == nil {
		t.Fatal("handed out a token from a Secret the vault did not write")
	}
	if err := store.Save(ctx, "jordan@example.com", Token{ClientID: "c", AccessToken: "a"}); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("Save = %v, want ErrVaultForeign", err)
	}
	if err := store.Delete(ctx, "jordan@example.com"); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("Delete = %v, want ErrVaultForeign", err)
	}
}

func TestExchangeReadsSlacksUserGrant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"app_id":"A1","team":{"id":"T0"},` +
			`"authed_user":{"id":"U1","scope":"im:history","access_token":"xoxp-1","token_type":"user"}}`))
	}))
	defer srv.Close()
	c := NewClient(Config{TokenURL: srv.URL, ClientID: "1.2", ClientSecret: "s", TeamID: "T0"}, "https://x/cb")
	c.HTTP = srv.Client()
	tok, err := c.Exchange(context.Background(), "1.2", "code", "v")
	if err != nil || tok.AccessToken != "xoxp-1" || tok.TeamID != "T0" || !tok.ExpiresAt.IsZero() {
		t.Fatalf("token = %+v, %v", tok, err)
	}
}

// A grant is used only for the binding it was made, or first used, for.
func TestStoreBindsGrants(t *testing.T) {
	ctx := context.Background()
	tok := Token{ClientID: "c1", AccessToken: "at1", ExpiresAt: time.Now().Add(time.Hour)}
	for _, tc := range []struct {
		name, savedFor string
		reads          []string
		want           []bool
	}{
		{"bound at connect", "https://a/mcp", []string{"https://a/mcp", "https://evil/mcp", ""}, []bool{true, false, true}},
		{"older grant binds on first use", "", []string{"https://a/mcp", "https://evil/mcp", "https://a/mcp"}, []bool{true, false, true}},
	} {
		vault := &moduletest.Vault{}
		saver := NewStore("gmail", vault, nil)
		saver.Bind = tc.savedFor
		if err := saver.Save(ctx, "jordan@example.com", tok); err != nil {
			t.Fatal(err)
		}
		for i, bind := range tc.reads {
			reader := NewStore("gmail", vault, nil)
			reader.Bind = bind
			got, err := reader.AccessToken(ctx, "jordan@example.com")
			st, _ := reader.Status(ctx, "jordan@example.com")
			if ok := err == nil && got == "at1"; ok != tc.want[i] || st.Connected != tc.want[i] ||
				(!ok && (LapseOf(err) == nil || LapseOf(err).Reason != LapseMoved || st.Lapse == nil || st.Lapse.Reason != LapseMoved)) {
				t.Errorf("%s: read %d for %q = %q, %v, connected %v; want usable %v", tc.name, i, bind, got, err, st.Connected, tc.want[i])
			}
		}
	}
}

func TestAuthorizeURLKeepsEndpointQuery(t *testing.T) {
	c := &Client{P: Config{AuthorizeURL: "https://luma.com/oauth/consent?credential_type=personal&state=endpoint"}, RedirectURL: "https://poseidon.example.com/auth/mcp/callback"}
	u, err := url.Parse(c.AuthorizeURLFor("cid", "st", "v"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/oauth/consent" || q.Get("credential_type") != "personal" || q.Get("client_id") != "cid" || q.Get("state") != "st" || len(q["state"]) != 1 {
		t.Fatalf("authorize URL = %s", u)
	}
}

func TestFlowCookieSecurity(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	otherKey := []byte("fedcba9876543210fedcba9876543210")
	base := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		name    string
		finish  func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string)
		wantErr bool
	}{
		{
			name: "valid round-trip",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(ck)
				return req, f, "usr-1"
			},
		},
		{
			name: "tampered cookie",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				raw, err := base64.RawURLEncoding.DecodeString(ck.Value)
				if err != nil || len(raw) == 0 {
					t.Fatalf("decode cookie: %v", err)
				}
				raw[len(raw)-1] ^= 0xff
				bad := *ck
				bad.Value = base64.RawURLEncoding.EncodeToString(raw)
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(&bad)
				return req, f, "usr-1"
			},
			wantErr: true,
		},
		{
			name: "wrong key",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(ck)
				f.Key = otherKey
				return req, f, "usr-1"
			},
			wantErr: true,
		},
		{
			name: "expired cookie",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(ck)
				f.now = func() time.Time { return base.Add((flowTTLSeconds + 1) * time.Second) }
				return req, f, "usr-1"
			},
			wantErr: true,
		},
		{
			name: "duplicate cookie tossing",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(ck)
				req.AddCookie(&http.Cookie{Name: f.Cookie, Value: "tossed"})
				return req, f, "usr-1"
			},
			wantErr: true,
		},
		{
			name: "wrong sub",
			finish: func(f Flow, p Pending, ck *http.Cookie) (*http.Request, Flow, string) {
				req := httptest.NewRequest(http.MethodGet, "/auth/mcp/callback?state="+p.State, nil)
				req.AddCookie(ck)
				return req, f, "usr-2"
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Flow{Cookie: "poseidon_mcp_flow", Path: "/auth/mcp", Key: key, now: func() time.Time { return base }}
			w := httptest.NewRecorder()
			p, err := f.Begin(w, "gdrive", "cid-1", "usr-1", "")
			if err != nil {
				t.Fatal(err)
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies = %v, want 1", cookies)
			}
			req, ff, sub := tc.finish(f, p, cookies[0])
			got, err := ff.Finish(httptest.NewRecorder(), req, sub)
			if tc.wantErr {
				if !errors.Is(err, ErrFlow) {
					t.Fatalf("Finish() = %+v, %v; want ErrFlow", got, err)
				}
				return
			}
			if err != nil || got.Key != "gdrive" || got.ClientID != "cid-1" || got.Verifier != p.Verifier {
				t.Fatalf("Finish() = %+v, %v; want matching flow", got, err)
			}
		})
	}
}

type memClients map[string]string

func (m memClients) Get(_ context.Context, issuer, redirect, scopes string) (string, error) {
	return m[issuer+"|"+redirect+"|"+scopes], nil
}
func (m memClients) Put(_ context.Context, issuer, redirect, scopes, id string) error {
	m[issuer+"|"+redirect+"|"+scopes] = id
	return nil
}
func (m memClients) Delete(_ context.Context, issuer, redirect, scopes string) error {
	delete(m, issuer+"|"+redirect+"|"+scopes)
	return nil
}

// Authorization servers that bind scopes at registration refuse a client any other scope, so each
// scope set gets its own client, and one the server registered short of the request is never used.
func TestRegisterKeepsOneClientPerScopeSet(t *testing.T) {
	registered := 0
	drop := ""
	as := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Scope string `json:"scope"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		registered++
		out := map[string]string{"client_id": fmt.Sprintf("c%d", registered)}
		if drop != "omit" {
			out["scope"] = strings.TrimSpace(strings.ReplaceAll(" "+in.Scope+" ", " "+drop+" ", " "))
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer as.Close()
	cache := memClients{}
	register := func(scopes string) (string, error) {
		c := NewClient(Config{RegisterURL: as.URL + "/register", Scopes: scopes}, "https://gw/cb")
		c.Cache = cache
		return c.Register(context.Background())
	}
	for _, tc := range []struct {
		scopes, drop, want string
		wantErr            bool
	}{
		{scopes: "openid mcp", want: "c1"},
		{scopes: "openid mcp api", want: "c2"},
		{scopes: "mcp  openid mcp", want: "c1"},
		{scopes: "api mcp openid", want: "c2"},
		{scopes: "openid reports:viewer", drop: "reports:viewer", wantErr: true},
		{scopes: "openid roles", drop: "openid roles", wantErr: true},
		{scopes: "openid email", drop: "omit", want: "c5"},
	} {
		drop = tc.drop
		id, err := register(tc.scopes)
		if (err != nil) != tc.wantErr || id != tc.want {
			t.Errorf("Register(%q) = %q, %v; want %q (error %v)", tc.scopes, id, err, tc.want, tc.wantErr)
		}
	}
	if registered != 5 || len(cache) != 3 {
		t.Errorf("%d registrations, %d cached; want 5 and 3", registered, len(cache))
	}
}
