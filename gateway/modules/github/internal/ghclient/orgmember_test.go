package ghclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOrgMember(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/o/members/private-member", "/orgs/o/public_members/public-member":
			w.WriteHeader(http.StatusNoContent)
		case "/orgs/o/members/public-member":
			http.Redirect(w, r, "/orgs/o/public_members/public-member", http.StatusFound)
		case "/orgs/o/members/flaky":
			http.Error(w, "boom", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New("tok", srv.URL, srv.Client())
	for _, tc := range []struct {
		login        string
		want, failed bool
	}{
		{login: "private-member", want: true},
		{login: "public-member", want: true}, // answered for a token outside the org
		{login: "outsider"},
		{login: "flaky", failed: true},
	} {
		got, err := c.OrgMember(context.Background(), "o", tc.login)
		if got != tc.want || (err != nil) != tc.failed {
			t.Errorf("OrgMember(%s) = %v, %v; want %v, failed %v", tc.login, got, err, tc.want, tc.failed)
		}
	}
}
