package ghclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListTeamMembersPaginates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/orgs/acme/teams/devs/members" {
			http.NotFound(w, r)
			return
		}
		n := 100
		if r.URL.Query().Get("page") == "2" {
			n = 1
		}
		members := make([]string, n)
		for i := range members {
			members[i] = fmt.Sprintf(`{"login":"u%s-%d"}`, r.URL.Query().Get("page"), i)
		}
		_, _ = fmt.Fprintf(w, "[%s]", strings.Join(members, ","))
	}))
	defer srv.Close()
	got, err := New("tok", srv.URL, srv.Client()).ListTeamMembers(context.Background(), "acme", "devs")
	if err != nil || len(got) != 101 || got[100] != "u2-0" {
		t.Fatalf("ListTeamMembers = %d logins, %v; want 101 ending u2-0", len(got), err)
	}
}
