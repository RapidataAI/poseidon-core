package ghinstall

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

// fakeGitHub serves the App and user-to-server endpoints the broker calls.
type fakeGitHub struct {
	ttl          time.Duration
	installRepos map[int64]int
	refuse       map[string]bool // installations whose mints GitHub refuses
	gone         map[int64]bool  // repos deleted since listed: a mint naming one is refused

	mu      sync.Mutex
	mints   []map[string]any // bodies, in order
	revoked []string
	n       int
	lookups int // installation list reads
	lists   int // repository listings of a person's installation
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/installation"):
		http.Error(w, "per-account installation probes 404 for people", http.StatusNotFound)
	case r.Method == http.MethodGet && path == "/app/installations" && strings.HasPrefix(auth, "Bearer "):
		f.lookups++
		writeJSON(w, []map[string]any{
			{"id": 2, "account": map[string]any{"login": "Octocat"},
				"permissions": map[string]any{"contents": "read", "issues": "write", "metadata": "read"}},
			{"id": 1, "account": map[string]any{"login": "example-org"}},
		})
	case r.Method == http.MethodGet && path == "/user/installations" && auth == "token user-tok":
		writeJSON(w, map[string]any{"installations": []map[string]any{
			{"id": 2, "account": map[string]any{"login": "Octocat"},
				"permissions": map[string]any{"contents": "read", "issues": "write", "metadata": "read"}},
			{"id": 4, "account": map[string]any{"login": "Broken"}},
			{"id": 1, "account": map[string]any{"login": "example-org"}},
			{"id": 3, "account": map[string]any{"login": "Empty"}},
		}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/user/installations/"):
		f.lists++
		id, _ := strconv.ParseInt(strings.Split(path, "/")[3], 10, 64)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var repos []map[string]any
		for i := (page - 1) * 100; i < min(page*100, f.installRepos[id]); i++ {
			repos = append(repos, map[string]any{"id": id*1000 + int64(i)})
		}
		writeJSON(w, map[string]any{"repositories": repos})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/"):
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "jwt", http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["installation"] = strings.Split(path, "/")[3]
		if body["installation"] == "4" {
			http.Error(w, `{"message":"The permissions requested are not granted to this installation."}`, http.StatusUnprocessableEntity)
			return
		}
		ids, _ := body["repository_ids"].([]any)
		if f.refuse[body["installation"].(string)] || slices.ContainsFunc(ids, func(id any) bool {
			n, _ := id.(float64)
			return f.gone[int64(n)]
		}) {
			http.Error(w, `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`,
				http.StatusUnprocessableEntity)
			return
		}
		f.mints = append(f.mints, body)
		f.n++
		writeJSON(w, map[string]any{"token": fmt.Sprintf("ghs_%s_%d", body["installation"], f.n),
			"expires_at": time.Now().Add(f.ttl).UTC().Format(time.RFC3339)})
	case r.Method == http.MethodDelete && path == "/installation/token":
		f.revoked = append(f.revoked, strings.TrimPrefix(auth, "token "))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && path == "/app":
		writeJSON(w, map[string]any{"id": 5, "slug": "poseidon"})
	case r.Method == http.MethodGet && path == "/users/poseidon[bot]":
		writeJSON(w, map[string]any{"id": 99, "login": "poseidon[bot]"})
	default:
		http.Error(w, "unexpected "+r.Method+" "+path, http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newBroker(t *testing.T, ttl time.Duration, scope string, allowFallback bool, repoCounts map[int64]int) (*Service, *fakeGitHub, client.Client) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if repoCounts == nil {
		repoCounts = map[int64]int{1: 2, 2: 3, 3: 0, 4: 1}
	}
	gh := &fakeGitHub{ttl: ttl, installRepos: repoCounts}
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	k8s := k8stest.NewClient()
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	user := func(_ context.Context, email string) (string, bool, error) {
		if email == "error@example.com" {
			return "", false, errors.New("credential refresh failed")
		}
		return "user-tok", email == "connected@example.com", nil
	}
	svc, err := New(Config{
		AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: scope,
		AllowOrgFallback: allowFallback, Org: "example-org", BaseURL: srv.URL,
	}, k8s, "gw", "sessions", user, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc, gh, k8s
}

func TestBroker(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name          string
		ttl           time.Duration
		scope         string
		allowFallback bool
		repoCounts    map[int64]int
		run           func(t *testing.T, s *Service, gh *fakeGitHub, k8s client.Client)
	}{{
		name: "unconnected owner gets org installation only when AllowOrgFallback is true",
		ttl:  time.Hour, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if err != nil || a.Primary != "ghs_1_1" || len(a.ByNamespace) != 1 || a.Host != "github.com" {
				t.Fatalf("first = %+v, %v", a, err)
			}
			b, _ := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if b.Primary != a.Primary || len(gh.mints) != 1 {
				t.Fatalf("second = %+v after %d mints, want cached token", b, len(gh.mints))
			}
			if gh.mints[0]["repository_ids"] != nil || gh.mints[0]["permissions"].(map[string]any)["contents"] != "write" {
				t.Fatalf("mint body = %v", gh.mints[0])
			}
		},
	}, {
		name: "Renew replaces only tokens due within renewAhead, for their own owner, and never creates an entry",
		ttl:  time.Hour, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			start := time.Now()
			renew := func(key, owner string, after time.Duration, wantMints int) time.Time {
				t.Helper()
				s.now = func() time.Time { return start.Add(after) }
				next, err := s.Renew(ctx, key, owner)
				if err != nil || len(gh.mints) != wantMints {
					t.Fatalf("Renew(%s, %s) at +%v = %v after %d mints, want %d", key, owner, after, err, len(gh.mints), wantMints)
				}
				return next
			}
			renew("ves-1", "plain@example.com", 0, 0)
			first, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if err != nil || len(gh.mints) != 1 {
				t.Fatalf("For = %+v, %v after %d mints", first, err, len(gh.mints))
			}
			if next := renew("ves-1", "plain@example.com", 0, 1); next.Sub(first.ExpiresAt.Add(-renewAhead)).Abs() > time.Second {
				t.Fatalf("next look = %v, want %v", next, first.ExpiresAt.Add(-renewAhead))
			}
			renew("ves-1", "other@example.com", 41*time.Minute, 1)
			renew("ves-1", "plain@example.com", 41*time.Minute, 2)
			got, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if err != nil || got.Primary == first.Primary || len(gh.mints) != 2 {
				t.Fatalf("For after renewal = %+v, %v after %d mints, want the renewed token from the cache", got, err, len(gh.mints))
			}
			renew("ves-1", "plain@example.com", 3*time.Hour, 2)
		},
	}, {
		name: "S1: unconnected owner fails closed when AllowOrgFallback is false",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: false,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			if _, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{}); !errors.Is(err, ErrNoInstallation) {
				t.Fatalf("err = %v, want ErrNoInstallation", err)
			}
			if len(gh.mints) != 0 {
				t.Fatalf("mints = %d, want 0", len(gh.mints))
			}
		},
	}, {
		name: "S1: credential lookup error propagates and never falls back to org installation",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			_, err := s.For(ctx, "ves-1", "error@example.com", vcsapi.TokenOptions{})
			if err == nil || errors.Is(err, ErrNoInstallation) || !strings.Contains(err.Error(), "credential refresh failed") {
				t.Fatalf("err = %v, want propagated credential lookup error", err)
			}
			if len(gh.mints) != 0 {
				t.Fatalf("mints = %d, want 0 (must not widen to org installation)", len(gh.mints))
			}
		},
	}, {
		name: ">500 repos skips overflowing installation and mints remaining valid ones",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: false,
		repoCounts: map[int64]int{1: 2, 2: 600, 3: 0, 4: 0},
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			set, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil {
				t.Fatalf("For = %v, want success for non-overflow installation", err)
			}
			if len(set.ByNamespace) != 1 || set.ByNamespace["example-org"] == "" || set.ByNamespace["Octocat"] != "" {
				t.Fatalf("ByNamespace = %v, want only example-org", set.ByNamespace)
			}
			if len(gh.mints) != 1 || gh.mints[0]["installation"] != "1" {
				t.Fatalf("mints = %v, want 1 mint for installation 1", gh.mints)
			}
			if ids, _ := gh.mints[0]["repository_ids"].([]any); len(ids) != 2 {
				t.Fatalf("mint body = %v, want 2 scoped repository_ids", gh.mints[0])
			}
		},
	}, {
		name: "fails closed with ErrTooManyRepositories when only overflowing installations remain",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: false,
		repoCounts: map[int64]int{1: 600, 2: 600, 3: 0, 4: 0},
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			_, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if !errors.Is(err, vcsapi.ErrTooManyRepositories) {
				t.Fatalf("err = %v, want vcsapi.ErrTooManyRepositories", err)
			}
			if len(gh.mints) != 0 {
				t.Fatalf("mints = %d, want 0 (must not mint installation-wide)", len(gh.mints))
			}
			msg := s.Explain(ctx, "connected@example.com", err)
			if !strings.Contains(msg, "500") || strings.Contains(msg, "connected@example.com") {
				t.Fatalf("Explain = %q, want the limit and no owner id", msg)
			}
		},
	}, {
		name: "primary org >500 repos fails closed even when non-primary installation is under limit",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: false,
		repoCounts: map[int64]int{1: 600, 2: 3, 3: 0, 4: 0},
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			_, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if !errors.Is(err, vcsapi.ErrTooManyRepositories) {
				t.Fatalf("err = %v, want vcsapi.ErrTooManyRepositories", err)
			}
			if len(gh.mints) != 0 {
				t.Fatalf("mints = %d, want 0 (must fail closed on primary org overflow)", len(gh.mints))
			}
		},
	}, {
		name: "a token near expiry is renewed", ttl: 10 * time.Minute, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, _ := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			b, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if err != nil || a.Primary == b.Primary || len(gh.mints) != 2 {
				t.Fatalf("renew = %+v -> %+v, %d mints", a, b, len(gh.mints))
			}
			if err := s.Revoke(ctx, "ves-1"); err != nil || !slices.Contains(gh.revoked, a.Primary) ||
				!slices.Contains(gh.revoked, b.Primary) {
				t.Fatalf("revoke after renewal reached %v, want both %s and %s (%v)", gh.revoked, a.Primary, b.Primary, err)
			}
		},
	}, {
		name: "revoke skips tokens already expired", ttl: 10 * time.Minute, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			_, _ = s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			if _, err := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{}); err != nil {
				t.Fatal(err)
			}
			start := s.now()
			s.now = func() time.Time { return start.Add(11 * time.Minute) }
			if err := s.Revoke(ctx, "ves-1"); err != nil || len(gh.revoked) != 0 {
				t.Fatalf("revoke after expiry reached %v (%v), want none", gh.revoked, err)
			}
		},
	}, {
		name: "connected owner: repo-scoped, empty and refused skipped, narrowed to granted",
		ttl:  time.Hour, scope: RepoScopeUser, allowFallback: false,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			set, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || len(set.ByNamespace) != 2 || set.Primary != set.ByNamespace["example-org"] {
				t.Fatalf("set = %+v, %v", set, err)
			}
			byInst := map[string]map[string]any{}
			for _, m := range gh.mints {
				byInst[m["installation"].(string)] = m
			}
			if ids, _ := byInst["1"]["repository_ids"].([]any); len(ids) != 2 {
				t.Fatalf("org mint = %v, want its 2 repos", byInst["1"])
			}
			if ids, _ := byInst["2"]["repository_ids"].([]any); len(ids) != 3 {
				t.Fatalf("Octocat mint = %v, want its 3 repos", byInst["2"])
			}
			if p := byInst["2"]["permissions"].(map[string]any); len(p) != 3 || p["contents"] != "read" || p["issues"] != "write" {
				t.Fatalf("Octocat mint asked %v, want only what it accepted", p)
			}
		},
	}, {
		name: "fresh re-mints past a good token and re-reads the person's repos", ttl: time.Hour, scope: RepoScopeUser,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, _ := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			mints, lists := len(gh.mints), gh.lists
			if c, _ := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{Fresh: true}); c.Primary != a.Primary {
				t.Fatalf("fresh within a minute of a mint = %+v, want cached set", c)
			}
			start := s.now()
			s.now = func() time.Time { return start.Add(2 * time.Minute) }
			b, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{Fresh: true})
			if err != nil || b.Primary == a.Primary || len(gh.mints) != 2*mints || gh.lists != 2*lists || len(gh.revoked) != 0 {
				t.Fatalf("fresh = %+v after %d/%d mints, %d/%d lists, revoked %v (%v)",
					b, len(gh.mints), mints, gh.lists, lists, gh.revoked, err)
			}
		},
	}, {
		name: "a mint refused over a repo gone since its list was cached lists once more and mints", ttl: time.Hour, scope: RepoScopeUser,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			if _, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{}); err != nil {
				t.Fatal(err)
			}
			gh.mu.Lock()
			gh.installRepos[1], gh.gone = 1, map[int64]bool{1001: true}
			lists := gh.lists
			gh.mu.Unlock()
			set, err := s.For(ctx, "ves-2", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || set.ByNamespace["example-org"] == "" || set.Primary != set.ByNamespace["example-org"] {
				t.Fatalf("set = %+v, %v; want the org minted from a fresh list", set.ByNamespace, err)
			}
			if gh.lists != lists+2 {
				t.Fatalf("%d lists, want one fresh list per refused installation (org and Broken)", gh.lists-lists)
			}
			if ids, _ := gh.mints[len(gh.mints)-1]["repository_ids"].([]any); len(ids) != 1 {
				t.Fatalf("org re-mint = %v, want only the repo still listed", gh.mints[len(gh.mints)-1])
			}
		},
	}, {
		name: "a set the org refused is due by incompleteRetry and minted again then", ttl: time.Hour, scope: RepoScopeUser,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			gh.mu.Lock()
			gh.refuse = map[string]bool{"1": true}
			gh.mu.Unlock()
			a, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || a.ByNamespace["example-org"] != "" || a.ByNamespace["Octocat"] == "" ||
				a.ExpiresAt.After(s.now().Add(incompleteRetry)) {
				t.Fatalf("without the org = %+v, %v; want Octocat only, due within %v", a, err, incompleteRetry)
			}
			mints := len(gh.mints)
			if b, _ := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{}); b.Primary != a.Primary || len(gh.mints) != mints {
				t.Fatalf("before retryAt = %+v after %d mints, want the cached set", b, len(gh.mints))
			}
			gh.mu.Lock()
			gh.refuse = nil
			gh.mu.Unlock()
			start := s.now()
			s.now = func() time.Time { return start.Add(incompleteRetry) }
			c, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || c.Primary == "" || c.Primary != c.ByNamespace["example-org"] || c.ExpiresAt.Before(time.Now().Add(50*time.Minute)) {
				t.Fatalf("at retryAt = %+v, %v; want the org back with a full hour", c, err)
			}
		},
	}, {
		name: "a renewal the org refuses serves the unexpired set and revokes what it minted", ttl: 10 * time.Minute, scope: RepoScopeUser,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || a.ByNamespace["example-org"] == "" {
				t.Fatalf("first = %+v, %v", a, err)
			}
			gh.mu.Lock()
			gh.refuse = map[string]bool{"1": true}
			gh.mu.Unlock()
			b, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if err != nil || b.Primary != a.Primary || b.ByNamespace["Octocat"] != a.ByNamespace["Octocat"] {
				t.Fatalf("renewal without the org = %+v, %v; want the unexpired set %+v", b, err, a)
			}
			if fresh := "ghs_2_" + strconv.Itoa(gh.n); !slices.Contains(gh.revoked, fresh) {
				t.Fatalf("revoked %v, want the unserved %s", gh.revoked, fresh)
			}
		},
	}, {
		name: "installation scope never lists repos", ttl: time.Hour, scope: RepoScopeAll, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			if _, err := s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{}); err != nil || len(gh.mints) != 3 {
				t.Fatalf("mints = %d, %v", len(gh.mints), err)
			}
		},
	}, {
		name: "read-only asks contents:read", ttl: time.Hour, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			_, _ = s.For(ctx, "workspace/a", "plain@example.com", vcsapi.TokenOptions{ReadOnly: true})
			if p := gh.mints[0]["permissions"].(map[string]any); p["contents"] != "read" || p["issues"] != nil {
				t.Fatalf("permissions = %v", p)
			}
		},
	}, {
		name: "an owner change revokes the old owner's tokens", ttl: time.Hour, scope: RepoScopeUser, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, _ := s.For(ctx, "ves-1", "plain@example.com", vcsapi.TokenOptions{})
			_, _ = s.For(ctx, "ves-1", "connected@example.com", vcsapi.TokenOptions{})
			if len(gh.revoked) != 1 || gh.revoked[0] != a.Primary {
				t.Fatalf("revoked = %v, want %s", gh.revoked, a.Primary)
			}
		},
	}, {
		name: "publish writes the pod's Secret; revoke clears both", ttl: time.Hour, allowFallback: true,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, k8s client.Client) {
			owner := &metav1.OwnerReference{APIVersion: "workloads.example.org/v1", Kind: "Workspace", Name: "a", UID: "u"}
			renew, err := s.Publish(ctx, "workspace/a", "plain@example.com", vcsapi.TokenOptions{ReadOnly: true},
				vcsapi.TokenSecret{Name: "a-github", Owner: owner})
			if err != nil || time.Until(renew) > 46*time.Minute || time.Until(renew) < 44*time.Minute {
				t.Fatalf("renewAt in %v, %v", time.Until(renew), err)
			}
			var sec corev1.Secret
			if err := k8s.Get(ctx, client.ObjectKey{Namespace: "sessions", Name: "a-github"}, &sec); err != nil {
				t.Fatal(err)
			}
			if string(sec.Data["token"]) != "ghs_1_1" || string(sec.Data["tokens"]) != "example-org=ghs_1_1" ||
				len(sec.Data["expires"]) == 0 || sec.OwnerReferences[0].Name != "a" {
				t.Fatalf("published = %v %v", sec.Data, sec.OwnerReferences)
			}
			if err := s.Revoke(ctx, "workspace/a"); err != nil || len(gh.revoked) != 1 {
				t.Fatalf("revoke = %v, revoked %v", err, gh.revoked)
			}
			for _, key := range []client.ObjectKey{{Namespace: "sessions", Name: "a-github"}, {Namespace: "gw", Name: SecretName("workspace/a")}} {
				if err := k8s.Get(ctx, key, &corev1.Secret{}); err == nil {
					t.Fatalf("%v survived the revoke", key)
				}
			}
			if err := s.Revoke(ctx, "workspace/a"); err != nil {
				t.Fatalf("second revoke = %v", err)
			}
		},
	}, {
		name: "the author is the App's bot", ttl: time.Hour,
		run: func(t *testing.T, s *Service, _ *fakeGitHub, _ client.Client) {
			a := s.Author(ctx, "ghs_x")
			if a.Name != "poseidon[bot]" || a.Email != "99+poseidon[bot]@users.noreply.github.com" {
				t.Fatalf("author = %+v", a)
			}
		},
	}, {
		name: "gateway token: cached per owner, renewed before expiry, narrowed to what is granted", ttl: time.Hour,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			a, err := s.GatewayToken(ctx, "")
			b, _ := s.GatewayToken(ctx, "Example-Org")
			if err != nil || a != b || len(gh.mints) != 1 {
				t.Fatalf("tokens %q, %q after %d mints (%v), want one cached token", a, b, len(gh.mints), err)
			}
			if p := gh.mints[0]["permissions"].(map[string]any); p["statuses"] != "write" || p["contents"] != "read" {
				t.Fatalf("gateway mint asked %v", p)
			}
			start := s.now()
			s.now = func() time.Time { return start.Add(50 * time.Minute) }
			if c, _ := s.GatewayToken(ctx, "example-org"); c == a || len(gh.mints) != 2 {
				t.Fatalf("near expiry got %q after %d mints, want a renewed token", c, len(gh.mints))
			}
			if _, err := s.GatewayToken(ctx, "Octocat"); err != nil {
				t.Fatal(err)
			}
			if p := gh.mints[2]["permissions"].(map[string]any); len(p) != 3 || p["issues"] != "read" {
				t.Fatalf("Octocat gateway mint asked %v, want only what it grants", p)
			}
		},
	}, {
		name: "gateway token: an owner without the App is answered from memory until retry", ttl: time.Hour,
		run: func(t *testing.T, s *Service, gh *fakeGitHub, _ client.Client) {
			for range 3 {
				if _, err := s.GatewayToken(ctx, "acme"); !errors.Is(err, ErrNoInstallation) {
					t.Fatalf("err = %v, want ErrNoInstallation", err)
				}
			}
			if gh.lookups != 1 {
				t.Fatalf("%d installation list reads, want one", gh.lookups)
			}
			start := s.now()
			later := func() time.Time { return start.Add(noInstallationRetry + time.Second) }
			s.now, s.app.Now = later, later
			_, _ = s.GatewayToken(ctx, "acme")
			if gh.lookups != 2 {
				t.Fatalf("%d list reads after retry window, want a fresh one", gh.lookups)
			}
		},
	}, {
		name: "no App configured", ttl: time.Hour,
		run: func(t *testing.T, _ *Service, _ *fakeGitHub, _ client.Client) {
			var off *Service
			if _, err := off.For(ctx, "ves-1", "a@example.com", vcsapi.TokenOptions{}); !errors.Is(err, vcsapi.ErrAppOff) {
				t.Fatalf("err = %v", err)
			}
			if err := off.Revoke(ctx, "ves-1"); err != nil {
				t.Fatal(err)
			}
			if _, err := off.GatewayToken(ctx, "example-org"); !errors.Is(err, vcsapi.ErrAppOff) {
				t.Fatalf("gateway err = %v", err)
			}
		},
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, gh, k8s := newBroker(t, tc.ttl, tc.scope, tc.allowFallback, tc.repoCounts)
			tc.run(t, s, gh, k8s)
		})
	}
}

func TestVaultBackedBroker(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHub{ttl: time.Hour, installRepos: map[int64]int{1: 2}}
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	vault := &moduletest.Vault{}
	vp := &moduletest.VCSProvider{}
	svc, err := NewWithVault(Config{
		AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: RepoScopeAll,
		AllowOrgFallback: true, Org: "example-org", BaseURL: srv.URL,
	}, vault, nil, nil, nil, WithSecretPublisher(vp))
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.For(ctx, "ves-vault", "plain@example.com", vcsapi.TokenOptions{})
	if err != nil || a.Primary != "ghs_1_1" {
		t.Fatalf("For = %+v, %v", a, err)
	}
	b, err := svc.For(ctx, "ves-vault", "plain@example.com", vcsapi.TokenOptions{})
	if err != nil || b.Primary != a.Primary || len(gh.mints) != 1 {
		t.Fatalf("cached For = %+v after %d mints (%v)", b, len(gh.mints), err)
	}

	owner := &metav1.OwnerReference{APIVersion: "workloads.example.org/v1", Kind: "Workspace", Name: "env-a", UID: "u-1"}
	if _, err := svc.Publish(ctx, "workspace/a", "plain@example.com", vcsapi.TokenOptions{ReadOnly: true},
		vcsapi.TokenSecret{Name: "env-a-vcs", Owner: owner}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	secs := vp.WorkloadSecrets()
	rec, ok := secs["env-a-vcs"]
	if !ok {
		t.Fatalf("WorkloadSecrets = %v, want env-a-vcs", secs)
	}
	if string(rec.Data["token"]) == "" || string(rec.Data["tokens"]) == "" || len(rec.Data["expires"]) == 0 ||
		string(rec.Data["host"]) != "github.com" || string(rec.Data["username"]) != "x-access-token" {
		t.Fatalf("published secret data = %v", rec.Data)
	}
	if rec.Owner == nil || rec.Owner.Name != "env-a" {
		t.Fatalf("published secret owner = %+v", rec.Owner)
	}

	// RevokeOwner revokes every workload belonging to plain@example.com without touching other@example.com.
	if _, err := svc.For(ctx, "ves-other", "other@example.com", vcsapi.TokenOptions{}); err != nil {
		t.Fatalf("For other: %v", err)
	}
	if err := svc.RevokeOwner(ctx, "plain@example.com"); err != nil {
		t.Fatalf("RevokeOwner: %v", err)
	}
	if len(vp.WorkloadSecrets()) != 0 || !slices.Contains(vp.DeletedWorkloadSecrets(), "env-a-vcs") {
		t.Fatalf("after RevokeOwner: secrets=%v deleted=%v", vp.WorkloadSecrets(), vp.DeletedWorkloadSecrets())
	}
	if len(gh.revoked) != 2 {
		t.Fatalf("revoked = %v, want 2 tokens for plain@example.com", gh.revoked)
	}
	if _, ok, err := vault.Get(ctx, vaultKind, "ves-other"); err != nil || !ok {
		t.Fatalf("other@example.com vault entry = ok:%v err:%v, want still cached", ok, err)
	}
	if err := svc.Revoke(ctx, "ves-other"); err != nil || len(gh.revoked) != 3 {
		t.Fatalf("Revoke ves-other = %v, revoked %v", err, gh.revoked)
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if cfg, err := ConfigFromEnv(env(nil)); cfg != nil || err != nil {
		t.Fatalf("no app = %v, %v", cfg, err)
	}
	if _, err := ConfigFromEnv(env(map[string]string{"POSEIDON_GITHUB_APP_ID": "5"})); err == nil {
		t.Fatal("an id without a key must fail the boot")
	}
	// Default RepoScopeUser sets AllowOrgFallback=false.
	cfgUser, err := ConfigFromEnv(env(map[string]string{
		"POSEIDON_GITHUB_APP_ID": "5", "POSEIDON_GITHUB_APP_PRIVATE_KEY": "k",
	}))
	if err != nil || cfgUser.RepoScope != RepoScopeUser || cfgUser.AllowOrgFallback || cfgUser.Host != "github.com" {
		t.Fatalf("cfgUser = %+v, %v", cfgUser, err)
	}
	cfg, err := ConfigFromEnv(env(map[string]string{
		"POSEIDON_GITHUB_APP_ID": "5", "POSEIDON_GITHUB_APP_PRIVATE_KEY": "k",
		"POSEIDON_GITHUB_APP_PERMISSIONS": `{"contents":"read"}`,
		"POSEIDON_GITHUB_APP_REPO_SCOPE":  "installation",
		"POSEIDON_VCS_HOST":               "ghe.corp.example",
	}))
	if err != nil || cfg.Permissions["contents"] != "read" || cfg.RepoScope != RepoScopeAll ||
		!cfg.AllowOrgFallback || cfg.Host != "ghe.corp.example" || cfg.BaseURL != "https://ghe.corp.example/api/v3" {
		t.Fatalf("cfg = %+v, %v", cfg, err)
	}
	if _, err := ConfigFromEnv(env(map[string]string{"POSEIDON_GITHUB_APP_ID": "5", "POSEIDON_GITHUB_APP_PRIVATE_KEY": "k",
		"POSEIDON_GITHUB_APP_REPO_SCOPE": "everything"})); err == nil {
		t.Fatal("an unknown repo scope must fail the boot")
	}
}

// RevokeOwner racing with an in-flight mint revokes the freshly minted tokens and never caches or returns them.
func TestRevokeOwnerDuringInFlightMintRevokesAndDoesNotCache(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	mintEntered := make(chan struct{})
	releaseMint := make(chan struct{})
	var mu sync.Mutex
	var minted, revoked []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
			writeJSON(w, map[string]any{"installations": []map[string]any{
				{"id": 1, "account": map[string]any{"login": "example-org"}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/1/repositories":
			writeJSON(w, map[string]any{"repositories": []map[string]any{{"id": 101}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			close(mintEntered)
			<-releaseMint
			mu.Lock()
			tok := "ghs_inflight_1"
			minted = append(minted, tok)
			mu.Unlock()
			writeJSON(w, map[string]any{
				"token":      tok,
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			mu.Lock()
			revoked = append(revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "token "))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	vault := &moduletest.Vault{}
	user := func(context.Context, string) (string, bool, error) { return "user-tok", true, nil }
	svc, err := NewWithVault(Config{
		AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: RepoScopeUser,
		AllowOrgFallback: false, Org: "example-org", BaseURL: srv.URL,
	}, vault, user, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var gotSet vcsapi.TokenSet
	var gotErr error
	wg.Go(func() {
		gotSet, gotErr = svc.For(ctx, "ves-race", "connected@example.com", vcsapi.TokenOptions{})
	})

	<-mintEntered
	if err := svc.RevokeOwner(ctx, "connected@example.com"); err != nil {
		t.Fatalf("RevokeOwner: %v", err)
	}
	close(releaseMint)
	wg.Wait()

	if !errors.Is(gotErr, vcsapi.ErrNotConnected) || gotSet.Primary != "" {
		t.Fatalf("For = (%+v, %v), want empty TokenSet and vcsapi.ErrNotConnected", gotSet, gotErr)
	}
	mu.Lock()
	gotMinted := slices.Clone(minted)
	gotRevoked := slices.Clone(revoked)
	mu.Unlock()
	if len(gotMinted) != 1 || !slices.Contains(gotRevoked, "ghs_inflight_1") {
		t.Fatalf("minted=%v revoked=%v, want ghs_inflight_1 revoked", gotMinted, gotRevoked)
	}
	if _, ok, err := vault.Get(ctx, vaultKind, "ves-race"); err != nil || ok {
		t.Fatalf("vault entry survived race: ok=%v err=%v", ok, err)
	}
}

func testRSAKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

// Two replicas sharing a SecretVault without fanout fence in-flight mints and reject stale cached tokens.
func TestCrossReplicaSharedOwnerGenerationFence(t *testing.T) {
	ctx := context.Background()
	pemKey := testRSAKeyPEM(t)

	mintEntered := make(chan struct{})
	releaseMint := make(chan struct{})
	var blockFirstMint atomic.Bool
	blockFirstMint.Store(true)

	var mu sync.Mutex
	var minted, revoked []string
	var seq int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
			writeJSON(w, map[string]any{"installations": []map[string]any{
				{"id": 1, "account": map[string]any{"login": "example-org"}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/1/repositories":
			writeJSON(w, map[string]any{"repositories": []map[string]any{{"id": 101}}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			if blockFirstMint.CompareAndSwap(true, false) {
				close(mintEntered)
				<-releaseMint
			}
			mu.Lock()
			seq++
			tok := fmt.Sprintf("ghs_xrep_%d", seq)
			minted = append(minted, tok)
			mu.Unlock()
			writeJSON(w, map[string]any{
				"token":      tok,
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			mu.Lock()
			revoked = append(revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "token "))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	vault := &moduletest.Vault{}
	var connected atomic.Bool
	connected.Store(true)
	user := func(context.Context, string) (string, bool, error) {
		if !connected.Load() {
			return "", false, nil
		}
		return "user-tok", true, nil
	}
	cfg := Config{
		AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: RepoScopeUser,
		AllowOrgFallback: false, Org: "example-org", BaseURL: srv.URL,
	}
	repA, err := NewWithVault(cfg, vault, user, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	repB, err := NewWithVault(cfg, vault, user, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-evict repB 3x so its replica-local epoch drifts ahead of the vault shared generation.
	for range 3 {
		repB.EvictOwnerCache("alice@example.com")
	}

	var wg sync.WaitGroup
	var gotSet vcsapi.TokenSet
	var gotErr error
	wg.Go(func() {
		gotSet, gotErr = repB.For(ctx, "ves-xrep", "alice@example.com", vcsapi.TokenOptions{})
	})

	<-mintEntered
	connected.Store(false)
	if err := repA.RevokeOwner(ctx, "alice@example.com"); err != nil {
		t.Fatalf("repA.RevokeOwner: %v", err)
	}
	close(releaseMint)
	wg.Wait()

	if !errors.Is(gotErr, vcsapi.ErrNotConnected) || gotSet.Primary != "" {
		t.Fatalf("repB.For = (%+v, %v), want empty TokenSet and vcsapi.ErrNotConnected", gotSet, gotErr)
	}
	mu.Lock()
	gotMinted := slices.Clone(minted)
	gotRevoked := slices.Clone(revoked)
	mu.Unlock()
	if len(gotMinted) != 1 || !slices.Contains(gotRevoked, "ghs_xrep_1") {
		t.Fatalf("minted=%v revoked=%v, want ghs_xrep_1 revoked", gotMinted, gotRevoked)
	}
	if _, ok, err := vault.Get(ctx, vaultKind, "ves-xrep"); err != nil || ok {
		t.Fatalf("vault entry survived cross-replica revoke: ok=%v err=%v", ok, err)
	}
	for name, svc := range map[string]*Service{"repA": repA, "repB": repB} {
		if set, err := svc.For(ctx, "ves-xrep", "alice@example.com", vcsapi.TokenOptions{}); !errors.Is(err, ErrNoInstallation) || set.Primary != "" {
			t.Fatalf("%s.For after revoke = (%+v, %v), want ErrNoInstallation", name, set, err)
		}
	}

	// Stale cached entry with OwnerGen < shared vault gen must be discarded and revoked, never served.
	staleRaw, err := json.Marshal(cached{
		OwnerID:  "alice@example.com",
		Primary:  "example-org",
		OwnerGen: 0,
		Tokens:   []cachedToken{{Account: "example-org", Installation: 1, Token: "ghs_stale_0", ExpiresAt: time.Now().Add(time.Hour)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, moduleapi.VaultEntry{
		Kind:   vaultKind,
		UserID: "ves-stale",
		Data:   map[string][]byte{secretKey: staleRaw},
	}); err != nil {
		t.Fatal(err)
	}
	if set, err := repB.For(ctx, "ves-stale", "alice@example.com", vcsapi.TokenOptions{}); !errors.Is(err, ErrNoInstallation) || set.Primary != "" {
		t.Fatalf("repB.For on stale cache (disconnected) = (%+v, %v), want ErrNoInstallation", set, err)
	}
	mu.Lock()
	gotRevoked = slices.Clone(revoked)
	mu.Unlock()
	if !slices.Contains(gotRevoked, "ghs_stale_0") {
		t.Fatalf("revoked = %v, want ghs_stale_0 revoked", gotRevoked)
	}
	if _, ok, err := vault.Get(ctx, vaultKind, "ves-stale"); err != nil || ok {
		t.Fatalf("stale vault entry survived: ok=%v err=%v", ok, err)
	}

	// Reconnected owner mints fresh tokens stamped with the current shared OwnerGen.
	connected.Store(true)
	fresh, err := repB.For(ctx, "ves-stale", "alice@example.com", vcsapi.TokenOptions{})
	if err != nil || fresh.Primary != "ghs_xrep_2" {
		t.Fatalf("repB.For after reconnect = (%+v, %v), want ghs_xrep_2", fresh, err)
	}
	stored, found, err := repB.read(ctx, "ves-stale")
	if err != nil || !found || stored.OwnerGen != 1 {
		t.Fatalf("stored entry = (%+v, found=%v, err=%v), want OwnerGen=1", stored, found, err)
	}
}

// Renewal propagates scope-limit and auth refusals instead of falling back to an unexpired cached token.
func TestRenewalPropagatesScopeLimitAndAuthRefusals(t *testing.T) {
	ctx := context.Background()
	pemKey := testRSAKeyPEM(t)

	var mu sync.Mutex
	repoCount := 1
	transientFail := false
	installsStatus := 0
	reposStatus := 0
	userErr := error(nil)
	mints := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
			if installsStatus != 0 {
				http.Error(w, "unauthorized", installsStatus)
				return
			}
			if transientFail {
				http.Error(w, "upstream outage", http.StatusInternalServerError)
				return
			}
			writeJSON(w, map[string]any{"installations": []map[string]any{
				{"id": 1, "account": map[string]any{"login": "example-org"}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/1/repositories":
			if reposStatus != 0 {
				http.Error(w, "unauthorized", reposStatus)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			var repos []map[string]any
			for i := (page - 1) * 100; i < min(page*100, repoCount); i++ {
				repos = append(repos, map[string]any{"id": int64(1000 + i)})
			}
			writeJSON(w, map[string]any{"repositories": repos})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			mints++
			writeJSON(w, map[string]any{
				"token":      fmt.Sprintf("ghs_renew_%d", mints),
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	user := func(context.Context, string) (string, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if userErr != nil {
			return "", false, userErr
		}
		return "user-tok", true, nil
	}
	svc, err := NewWithVault(Config{
		AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: RepoScopeUser,
		AllowOrgFallback: false, Org: "example-org", BaseURL: srv.URL,
	}, &moduletest.Vault{}, user, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseNow := time.Now()
	svc.now = func() time.Time { return baseNow }

	first, err := svc.For(ctx, "ves-renew", "alice@example.com", vcsapi.TokenOptions{})
	if err != nil || first.Primary != "ghs_renew_1" {
		t.Fatalf("initial For = (%+v, %v), want ghs_renew_1", first, err)
	}

	// Move into the renewal window (10m left, past repoCacheTTL) while the cached token is still unexpired.
	svc.now = func() time.Time { return baseNow.Add(50 * time.Minute) }

	// Primary org grows from 1 repo to 501 repos -> must fail closed with ErrTooManyRepositories.
	mu.Lock()
	repoCount = 501
	mu.Unlock()
	if set, err := svc.For(ctx, "ves-renew", "alice@example.com", vcsapi.TokenOptions{}); !errors.Is(err, vcsapi.ErrTooManyRepositories) || set.Primary != "" {
		t.Fatalf("renewal at 501 repos = (%+v, %v), want vcsapi.ErrTooManyRepositories", set, err)
	}

	// Auth refusals (ErrReconnect, ErrNotConnected) must also propagate rather than serve stale cache.
	for _, wantErr := range []error{vcsapi.ErrReconnect, vcsapi.ErrNotConnected} {
		mu.Lock()
		repoCount = 1
		userErr = wantErr
		mu.Unlock()
		if set, err := svc.For(ctx, "ves-renew", "alice@example.com", vcsapi.TokenOptions{}); !errors.Is(err, wantErr) || set.Primary != "" {
			t.Fatalf("renewal with %v = (%+v, %v), want %v", wantErr, set, err, wantErr)
		}
	}

	// Upstream HTTP 401/403 on user installations or repo listing must translate to ErrReconnect, never fall back.
	for _, tc := range []struct {
		name           string
		installs, repo int
	}{
		{"installations-401", http.StatusUnauthorized, 0},
		{"repos-401", 0, http.StatusUnauthorized},
		{"installations-403", http.StatusForbidden, 0},
	} {
		mu.Lock()
		userErr, installsStatus, reposStatus = nil, tc.installs, tc.repo
		mu.Unlock()
		if set, err := svc.For(ctx, "ves-renew", "alice@example.com", vcsapi.TokenOptions{}); !errors.Is(err, vcsapi.ErrReconnect) || set.Primary != "" {
			t.Fatalf("renewal %s = (%+v, %v), want vcsapi.ErrReconnect", tc.name, set, err)
		}
	}

	// Transient GitHub 500 still falls back to the unexpired cached token.
	mu.Lock()
	userErr, installsStatus, reposStatus = nil, 0, 0
	transientFail = true
	mu.Unlock()
	fallback, err := svc.For(ctx, "ves-renew", "alice@example.com", vcsapi.TokenOptions{})
	if err != nil || fallback.Primary != first.Primary {
		t.Fatalf("renewal on transient 500 = (%+v, %v), want fallback %s", fallback, err, first.Primary)
	}
}

type hookSecretPublisher struct {
	*moduletest.VCSProvider
	onPublish func(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error
}

func (h *hookSecretPublisher) PublishWorkloadSecret(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error {
	if h.onPublish != nil {
		return h.onPublish(ctx, name, owner, data)
	}
	return h.VCSProvider.PublishWorkloadSecret(ctx, name, owner, data)
}

// Publish racing against RevokeOwner never leaves a Secret with revoked tokens or reports success.
func TestPublishSerializedAgainstRevokeOwner(t *testing.T) {
	ctx := context.Background()
	pemKey := testRSAKeyPEM(t)

	for _, crossReplica := range []bool{false, true} {
		name := "same-replica"
		if crossReplica {
			name = "cross-replica"
		}
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var revoked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
					writeJSON(w, map[string]any{"installations": []map[string]any{
						{"id": 1, "account": map[string]any{"login": "example-org"}},
					}})
				case r.Method == http.MethodGet && r.URL.Path == "/user/installations/1/repositories":
					writeJSON(w, map[string]any{"repositories": []map[string]any{{"id": 101}}})
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
					writeJSON(w, map[string]any{
						"token":      "ghs_pub_race_1",
						"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
					})
				case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
					mu.Lock()
					revoked = append(revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "token "))
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			vault := &moduletest.Vault{}
			baseVP := &moduletest.VCSProvider{Org: "example-org"}
			publishEntered := make(chan struct{})
			releasePublish := make(chan struct{})
			pub := &hookSecretPublisher{
				VCSProvider: baseVP,
				onPublish: func(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error {
					close(publishEntered)
					<-releasePublish
					return baseVP.PublishWorkloadSecret(ctx, name, owner, data)
				},
			}
			user := func(context.Context, string) (string, bool, error) { return "user-tok", true, nil }
			cfg := Config{
				AppID: "5", PrivateKey: pemKey, Permissions: DefaultPermissions, RepoScope: RepoScopeUser,
				AllowOrgFallback: false, Org: "example-org", BaseURL: srv.URL,
			}
			pubSvc, err := NewWithVault(cfg, vault, user, nil, nil, WithSecretPublisher(pub))
			if err != nil {
				t.Fatal(err)
			}
			revSvc := pubSvc
			if crossReplica {
				revSvc, err = NewWithVault(cfg, vault, user, nil, nil, WithSecretPublisher(baseVP))
				if err != nil {
					t.Fatal(err)
				}
			}

			var wg sync.WaitGroup
			var renewAt time.Time
			var pubErr error
			wg.Go(func() {
				renewAt, pubErr = pubSvc.Publish(ctx, "workspace/race", "alice@example.com", vcsapi.TokenOptions{ReadOnly: true},
					vcsapi.TokenSecret{Name: "race-vcs"})
			})

			<-publishEntered
			revDone := make(chan error, 1)
			go func() {
				revDone <- revSvc.RevokeOwner(ctx, "alice@example.com")
			}()

			// Wait deterministically until RevokeOwner has bumped the shared vault generation.
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if cur, ok, err := vault.Get(ctx, vaultOwnerGenKind, "alice@example.com"); err == nil && ok && parseOwnerGen(cur.Data[ownerGenField]) >= 1 {
					break
				}
				time.Sleep(time.Millisecond)
			}
			close(releasePublish)
			wg.Wait()
			if err := <-revDone; err != nil {
				t.Fatalf("RevokeOwner: %v", err)
			}

			if !errors.Is(pubErr, vcsapi.ErrNotConnected) || !renewAt.IsZero() {
				t.Fatalf("Publish = (%v, %v), want zero renewAt and vcsapi.ErrNotConnected", renewAt, pubErr)
			}
			if secs := baseVP.WorkloadSecrets(); len(secs) != 0 {
				t.Fatalf("WorkloadSecrets after race = %v, want empty", secs)
			}
			if _, ok, err := vault.Get(ctx, vaultKind, "workspace/race"); err != nil || ok {
				t.Fatalf("vault entry survived publish/revoke race: ok=%v err=%v", ok, err)
			}
			mu.Lock()
			gotRevoked := slices.Clone(revoked)
			mu.Unlock()
			if !slices.Contains(gotRevoked, "ghs_pub_race_1") {
				t.Fatalf("revoked = %v, want ghs_pub_race_1 revoked", gotRevoked)
			}
		})
	}
}
