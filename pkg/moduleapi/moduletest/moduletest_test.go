package moduletest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

type stubModule struct {
	man       moduleapi.Manifest
	provision func(moduleapi.Host) error
}

func (m stubModule) Manifest() moduleapi.Manifest { return m.man }

func (m stubModule) Provision(_ context.Context, h moduleapi.Host) error {
	if m.provision != nil {
		return m.provision(h)
	}
	return nil
}

type quietChannel struct{}

func (quietChannel) Reply(context.Context, moduleapi.ChannelChat, string) error  { return nil }
func (quietChannel) Notify(context.Context, moduleapi.ChannelChat, string) error { return nil }
func (quietChannel) Link(moduleapi.ChannelChat) string                           { return "" }
func (quietChannel) AcceptsDashboard(context.Context, []moduleapi.ChannelChat) ([]bool, error) {
	return nil, nil
}

type stubInboxSource struct{ b moduleapi.InboxBucket }

func (s stubInboxSource) Bucket() moduleapi.InboxBucket { return s.b }
func (s stubInboxSource) Items(context.Context, moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	return nil, nil
}

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: did not panic", name)
		}
	}()
	fn()
}

// Like the gateway, the host New provisioned refuses routes, workers or agent keys added later.
func TestNewSealsTheHost(t *testing.T) {
	var got moduleapi.Host
	m := stubModule{
		man: moduleapi.Manifest{
			ID: "late-kit", Title: "Late", Owners: []string{"@o"},
			Paths:  moduleapi.Paths{Dashboard: []string{"/api/late"}},
			Agents: moduleapi.AgentIDs{ModelPrefixes: []string{"late/"}},
		},
		provision: func(h moduleapi.Host) error { got = h; return nil },
	}
	New(t, m)
	for name, register := range map[string]func(){
		"route":  func() { got.Dashboard().HandleFunc("GET /api/late", func(http.ResponseWriter, *http.Request) {}) },
		"worker": func() { got.Worker("late", func(context.Context) {}) },
		"keys": func() {
			got.Agents().Keys(func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey { return nil })
		},
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "outside Provision") {
					t.Errorf("a %s registered after Provision: recovered %v", name, r)
				}
			}()
			register()
		}()
	}
}

// The fake serves sidecar routes through the module's own auth, as the gateway does: the
// Viewer a test passes does not get past it.
func TestSidecarRoutesNeedTheModulesCredential(t *testing.T) {
	m := stubModule{
		man: moduleapi.Manifest{ID: "runner-x", Title: "Runner", Owners: []string{"@o"},
			Paths: moduleapi.Paths{Sidecar: []string{"/runner"}}},
		provision: func(h moduleapi.Host) error {
			auth := func(r *http.Request) (moduleapi.SidecarCaller, error) {
				if r.Header.Get("Authorization") == "Bearer runner" {
					return moduleapi.SidecarCaller{Vessel: "session-x"}, nil
				}
				return moduleapi.SidecarCaller{}, errors.New("invalid token")
			}
			h.Sidecar(auth).HandleFunc("POST /runner/claim", func(w http.ResponseWriter, r *http.Request) {
				v, _ := moduleapi.ViewerFromContext(r.Context())
				_, _ = w.Write([]byte(string(v.Surface) + " " + v.Vessel))
			})
			return nil
		},
	}
	host := New(t, m)
	if r := host.Routes(); len(r) != 1 || r[0].Surface != moduleapi.SurfaceSidecar {
		t.Fatalf("routes = %+v", r)
	}
	if rec := host.Do(&moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "session-x"}, "POST", "/runner/claim", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("agent viewer without credential = %d", rec.Code)
	}
	if rec := host.Do(nil, "POST", "/runner/claim", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credential = %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/runner/claim", nil)
	req.Header.Set("Authorization", "Bearer runner")
	w := httptest.NewRecorder()
	host.Handler(nil).ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "sidecar session-x" {
		t.Fatalf("runner = %d %q", w.Code, w.Body)
	}
}

// The fake runner seam takes only a vessel's own runner token and rejects cross-vessel or absent runners.
func TestRunnersFakeRejectsCrossVesselAndMissingRunner(t *testing.T) {
	m := stubModule{
		man: moduleapi.Manifest{ID: "runs-x", Title: "Runs", Owners: []string{"@o"}, Seams: []moduleapi.Seam{moduleapi.SeamRunners},
			Paths: moduleapi.Paths{Sidecar: []string{"/runner"}}},
		provision: func(h moduleapi.Host) error {
			h.Sidecar(h.Runners().Authenticate).HandleFunc("POST /runner/claim", func(w http.ResponseWriter, r *http.Request) {
				v, _ := moduleapi.ViewerFromContext(r.Context())
				_, _ = w.Write([]byte(v.Vessel))
			})
			return nil
		},
	}
	fake := &Runners{Tokens: map[string]string{"session-a": "runner-a", "session-b": "runner-b"}}
	host := New(t, m, WithRunners(fake))
	for _, tc := range []struct {
		name, vessel, token string
		want                int
	}{
		{"another vessel's token", "session-a", "runner-b", http.StatusUnauthorized},
		{"vessel without a runner", "session-c", "runner-a", http.StatusUnauthorized},
		{"own runner token", "session-a", "runner-a", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/runner/claim", nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set("X-Poseidon-Vessel", tc.vessel)
		host.Handler(nil).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestVaultFakeKeepsTheGatewaysRules(t *testing.T) {
	ctx := context.Background()
	v := New(t, stubModule{man: moduleapi.Manifest{ID: "v", Title: "V", Owners: []string{"@o"}}}).Vault()
	if err := v.Put(ctx, moduleapi.VaultEntry{Kind: "slack", UserID: "u-a", Data: map[string][]byte{"k": []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	e, ok, err := v.Get(ctx, "slack", "u-a")
	if !ok || err != nil || string(e.Data["k"]) != "1" {
		t.Fatalf("Get = %+v %v %v", e, ok, err)
	}
	if err := v.Put(ctx, moduleapi.VaultEntry{Kind: "slack", UserID: "u-a"}); !errors.Is(err, moduleapi.ErrVaultConflict) {
		t.Fatalf("create over an entry = %v", err)
	}
	if err := v.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(ctx, e); !errors.Is(err, moduleapi.ErrVaultConflict) {
		t.Fatalf("stale replace = %v", err)
	}
	if _, _, err := v.Get(ctx, "Slack", "u-a"); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("a kind differing in case = %v", err)
	}
	foreign := &Vault{}
	foreign.Foreign("env-user", "a@example.com")
	if err := foreign.Delete(ctx, "env-user", "a@example.com"); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("deleting a foreign Secret = %v", err)
	}
	if err := v.Delete(ctx, "slack", "u-a"); err != nil {
		t.Fatal(err)
	}
}

// The fake keeps the gateway's refusal rules across chats, inbox, channels, agents, cluster logs,
// widen-only vessel hooks, and viewer-less public routes.
func TestGatewayParityRefusals(t *testing.T) {
	ctx := context.Background()
	man := moduleapi.Manifest{ID: "parity", Title: "Parity", Owners: []string{"@o"}, Seams: []moduleapi.Seam{moduleapi.SeamChannels},
		Paths: moduleapi.Paths{Public: []string{"/files"}}}
	var got moduleapi.Host
	host := New(t, stubModule{man: man, provision: func(h moduleapi.Host) error {
		got = h
		h.Chats().Kinds("tally")
		h.Chats().Relay("tally", func(s string) bool { return strings.HasPrefix(s, "TALLY ") })
		h.Vessels().OnCreate(func(c *moduleapi.VesselCreate) { c.Runner = c.OwnerID != "" })
		h.Vessels().OnCreate(func(c *moduleapi.VesselCreate) { c.Runner = false })
		h.Public().HandleFunc("GET /files/{key...}", func(w http.ResponseWriter, r *http.Request) {
			if _, ok := moduleapi.ViewerFromContext(r.Context()); ok {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			_, _ = w.Write([]byte(r.PathValue("key")))
		})
		return nil
	}}, WithCluster(&Cluster{Logs: map[string]string{"poseidon/env-a/c": "hi\n"}}))

	to := moduleapi.ChatRef{Vessel: "session-a"}
	if err := got.Chats().Inject(ctx, to, "tally", "unrecognised", moduleapi.Unshown("test")); err == nil {
		t.Error("a prompt the relay does not recognise was injected")
	}
	if _, err := got.Cluster().PodLogs(ctx, "kube-system", "env-a", moduleapi.PodLogOptions{Container: "c"}); !apierrors.IsForbidden(err) {
		t.Errorf("pod logs outside sessions namespace = %v, want Forbidden", err)
	}
	if c := host.CreateVessel("session-x", "a@example.com"); !c.Runner || host.CreateVessel("session-y", "").Runner {
		t.Errorf("OnCreate hooks must widen only, got %+v", c)
	}
	if rec := host.Do(nil, http.MethodGet, "/files/a/x.html", ""); rec.Code != http.StatusOK || rec.Body.String() != "a/x.html" {
		t.Errorf("public route = %d %q", rec.Code, rec.Body)
	}

	open := moduleapi.InboxBucket{Key: "openPolls", Kind: "open_poll", Order: 45}
	ch := NewHost(t, man)
	ch.Channels().Claim("slack", quietChannel{})
	for name, fn := range map[string]func(){
		"unclaimed chat kind": func() { got.Chats().Note(ctx, to, "x", moduleapi.ChatAction{Kind: "poll.x"}) },
		"core chat prefix":    func() { NewHost(t, man).Chats().Kinds("pack") },
		"dotted chat prefix":  func() { NewHost(t, man).Chats().Kinds("tally.x") },
		"core inbox order": func() {
			NewHost(t, man).Inbox().Register(stubInboxSource{moduleapi.InboxBucket{Key: "p", Kind: "p", Order: 60}})
		},
		"core inbox key": func() {
			NewHost(t, man).Inbox().Register(stubInboxSource{moduleapi.InboxBucket{Key: "blocked", Kind: "p", Order: 45}})
		},
		"blank inbox kind": func() { NewHost(t, man).Inbox().Register(stubInboxSource{moduleapi.InboxBucket{Order: 45}}) },
		"clashing inbox kind": func() {
			h := NewHost(t, man)
			h.Inbox().Register(stubInboxSource{open})
			h.Inbox().Register(stubInboxSource{moduleapi.InboxBucket{Key: "more", Kind: "open_poll", Order: 46}})
		},
		"second channel": func() { ch.Channels().Claim("teams", quietChannel{}) },
		"core channel":   func() { NewHost(t, man).Channels().Claim("dashboard", quietChannel{}) },
		"undeclared agent keys": func() {
			New(t, stubModule{
				man: moduleapi.Manifest{ID: "bare", Title: "Bare", Owners: []string{"@o"}},
				provision: func(h moduleapi.Host) error {
					h.Agents().Keys(func(moduleapi.AgentSelection, moduleapi.SpawnVia) []moduleapi.AgentKey { return nil })
					return nil
				},
			})
		},
	} {
		mustPanic(t, name, fn)
	}
}

// Exercises moduletest's core-table SQL (chats, users, Spawner tx) against real migrations.
// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestDBHelpersMatchCoreSchemaIntegration(t *testing.T) {
	ctx := context.Background()
	pool := Database(t)
	var got moduleapi.Host
	New(t, stubModule{
		man:       moduleapi.Manifest{ID: "db-helpers", Seams: []moduleapi.Seam{moduleapi.SeamConversations}, Title: "DB", Owners: []string{"@o"}},
		provision: func(h moduleapi.Host) error { got = h; return nil },
	}, WithDB(pool))

	t.Run("users", func(t *testing.T) {
		u, err := got.Users().Ensure(ctx, "moduletest-users@example.com", "Mod Test")
		if err != nil {
			t.Fatal(err)
		}
		if again, err := got.Users().Ensure(ctx, "MODULETEST-users@example.com", "Renamed"); err != nil || again != u {
			t.Fatalf("Ensure again = %+v, %v; want %+v", again, err, u)
		}
		if _, ok, err := got.Users().Lookup(ctx, "nobody-here@example.com"); ok || err != nil {
			t.Fatalf("Lookup missing = %v, %v", ok, err)
		}
		byID, err := got.Users().ByID(ctx, []string{u.ID, "00000000-0000-4000-8000-000000000000", "not-a-uuid"})
		if err != nil || len(byID) != 1 || byID[u.ID] != u {
			t.Fatalf("ByID = %+v, %v", byID, err)
		}
	})

	t.Run("conversations", func(t *testing.T) {
		u, err := got.Users().Ensure(ctx, "moduletest-conv@example.com", "Conv")
		if err != nil {
			t.Fatal(err)
		}
		owner := moduleapi.Person{ID: u.ID, Email: u.Email, Name: "Conv"}
		id, err := got.Conversations().Open(ctx, moduleapi.ChatRef{Vessel: "session-moduletest-conv"}, owner, "Doc")
		if err != nil {
			t.Fatal(err)
		}
		var title, author string
		if err := pool.QueryRow(ctx, `SELECT coalesce(c.title, ''), u.email FROM chats c JOIN users u ON u.id = c.author_id
			WHERE c.id = $1 AND c.source = 'dashboard' AND c.external_key = 'session-moduletest-conv'`, id).Scan(&title, &author); err != nil {
			t.Fatal(err)
		}
		if title != "Doc" || author != owner.Email {
			t.Fatalf("chat = %q by %q", title, author)
		}
		if again, err := got.Conversations().Open(ctx, moduleapi.ChatRef{Vessel: "session-moduletest-conv"}, owner, ""); err != nil || again != id {
			t.Fatalf("Open again = %q, %v; want %q", again, err, id)
		}
	})

	t.Run("spawner transaction", func(t *testing.T) {
		insert := func(email string, fail error) error {
			_, err := got.Spawner().Spawn(ctx, moduleapi.SpawnRequest{OwnerID: "u-" + email},
				func(ctx context.Context, tx pgx.Tx, _ moduleapi.Spawned) error {
					if _, err := tx.Exec(ctx, `INSERT INTO users (email, display_name) VALUES ($1, $1)`, email); err != nil {
						return err
					}
					return fail
				})
			return err
		}
		exists := func(email string) bool {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email = $1`, email).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n == 1
		}
		boom, run := errors.New("boom"), strconv.FormatInt(time.Now().UnixNano(), 36)
		if err := insert("rollback-"+run+"@example.com", boom); !errors.Is(err, boom) || exists("rollback-"+run+"@example.com") {
			t.Fatalf("a failing within = %v and left its row", err)
		}
		if err := insert("commit-"+run+"@example.com", nil); err != nil || !exists("commit-"+run+"@example.com") {
			t.Fatalf("a succeeding within = %v and did not commit", err)
		}
	})
}

// A gated route answers a shared vessel 403 unless its policy allows the capability, as in the gateway; the others serve. Unlike the
// gateway, this host reads an agent viewer's nil policy as private.
func TestGatedRoutesFollowTheSharedPolicy(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	m := stubModule{
		man: moduleapi.Manifest{
			ID: "tokens", Title: "Tokens", Owners: []string{"@o"},
			Paths: moduleapi.Paths{Agent: []string{"/agent/tokens"}},
			Shared: moduleapi.SharedRoutes{
				Capabilities: []moduleapi.SharedCapability{{Name: "mint", Title: "Mint"}},
				Gated:        map[string]string{"GET /agent/tokens/mint": "mint"},
			},
		},
		provision: func(h moduleapi.Host) error {
			h.Agent().Handle("GET /agent/tokens/mint", http.HandlerFunc(ok), moduleapi.Quiet("read"))
			h.Agent().Handle("GET /agent/tokens/list", http.HandlerFunc(ok), moduleapi.Quiet("read"))
			return nil
		},
	}
	host := New(t, m)
	shared := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-a",
		SharedPolicy: sharedpolicy.ForTestShared("splits")}
	private := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-a", SharedPolicy: sharedpolicy.Private()}
	for _, tc := range []struct {
		viewer *moduleapi.Viewer
		path   string
		code   int
	}{
		{shared, "/agent/tokens/mint", http.StatusForbidden},
		{private, "/agent/tokens/mint", http.StatusNoContent},
		{shared, "/agent/tokens/list", http.StatusNoContent},
		{&moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-a",
			SharedPolicy: sharedpolicy.ForTestShared("module:tokens.mint")}, "/agent/tokens/mint", http.StatusNoContent},
	} {
		if rec := host.Do(tc.viewer, http.MethodGet, tc.path, ""); rec.Code != tc.code {
			t.Errorf("%s as %v = %d, want %d", tc.path, tc.viewer.SharedPolicy.Shared(), rec.Code, tc.code)
		}
	}
}

type failures struct {
	testing.TB
	errs []any
}

func (f *failures) Error(args ...any) { f.errs = append(f.errs, args...) }

// A seam the manifest does not list fails the module's test; a listed one does not.
func TestAnUndeclaredSeamFailsTheTest(t *testing.T) {
	f := &failures{TB: t}
	h := NewHost(f, moduleapi.Manifest{ID: "seams", Title: "Seams", Owners: []string{"@o"}, Seams: []moduleapi.Seam{moduleapi.SeamPerson}})
	h.Person()
	h.Memory()
	if len(f.errs) != 1 || !strings.Contains(fmt.Sprint(f.errs...), "memory seam") {
		t.Errorf("reported %v, want the one undeclared seam", f.errs)
	}
}
