package hostroute

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func says(s string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) })
}

func get(h http.Handler, host, path string) string {
	r := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Body.String()
}

// A host route takes its host (any case or port) except /auth/; a path route wins over it;
// every other request reaches the mux.
func TestRoutesServeByHost(t *testing.T) {
	r := &Routes{Own: []string{"poseidon.example"}}
	if err := r.Host("dump", "Dump.Example.com", says("dump")); err != nil {
		t.Fatal(err)
	}
	if err := r.Path("mcp", "dump.example.com", "/auth/mcp/callback", says("forward")); err != nil {
		t.Fatal(err)
	}
	h := r.Wrap(says("mux"))
	for _, tc := range []struct{ host, path, want string }{
		{"dump.example.com", "/a@example.com/x", "dump"},
		{"DUMP.example.com:443", "/a@example.com/x", "dump"},
		{"dump.example.com", "/auth/login", "mux"},
		{"dump.example.com", "/auth/mcp/callback", "forward"},
		{"dump.example.com", "/auth/mcp/callbackx", "mux"},
		{"poseidon.example", "/a@example.com/x", "mux"},
	} {
		if got := get(h, tc.host, tc.path); got != tc.want {
			t.Errorf("%s%s = %q, want %q", tc.host, tc.path, got, tc.want)
		}
	}
	if err := r.Host("late", "late.example.com", says("x")); !errors.Is(err, ErrSealed) {
		t.Fatalf("a route after Wrap = %v", err)
	}
}

// A module can never take the gateway's own traffic: its public host, the in-cluster names
// vessels call it by, loopback or an address, or a host someone else holds.
func TestRoutesRefuseTheGatewaysOwnHosts(t *testing.T) {
	r := &Routes{Own: []string{"poseidon.example.internal"}}
	_ = r.Host("dump", "dump.example.com", says("x"))
	for _, host := range []string{"", "Poseidon.Example.Internal", "poseidon-gateway", "localhost",
		"poseidon-gateway.poseidon.svc", "poseidon-gateway.poseidon.svc.cluster.local", "gw.cluster.local",
		"10.0.0.1", "[::1]", "dump.example.com:8443", "dump.example.com/x", "dump.example.com"} {
		if err := r.Host("mod", host, says("x")); err == nil {
			t.Errorf("Host(%q) accepted", host)
		}
	}
	if err := r.Path("mod", "ext.example.com", "cb", says("x")); err == nil {
		t.Error("a path without a leading slash was accepted")
	}
	if err := r.Host("mod", "dump.poseidon.example.internal", says("x")); err != nil {
		t.Errorf("a subdomain of the gateway's host was refused: %v", err)
	}
}

func TestWithdrawAndEmptyRoutes(t *testing.T) {
	mux := says("mux")
	r := &Routes{}
	_ = r.Host("failed", "x.example.com", says("x"))
	_ = r.Path("failed", "y.example.com", "/p", says("y"))
	r.Withdraw("failed")
	if got := get(r.Wrap(mux), "x.example.com", "/"); got != "mux" {
		t.Fatalf("a withdrawn route still served: %q", got)
	}
	var none *Routes
	none.Withdraw("x")
}

func TestReservedAuthPathsAllowModuleCallbacks(t *testing.T) {
	r := &Routes{}
	for _, p := range []string{"/auth/login", "/auth/callback", "/auth/logout", "/auth/verify", "/__poseidon/auth"} {
		if err := r.Path("mod", "ext.example.com", p, says("x")); err == nil {
			t.Errorf("Path(%q) accepted, want refusal", p)
		}
	}
	if err := r.Path("github", "ext.example.com", "/auth/github/callback", says("cb")); err != nil {
		t.Errorf("Path(/auth/github/callback) = %v, want nil", err)
	}
}
