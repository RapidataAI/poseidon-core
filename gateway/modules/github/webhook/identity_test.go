package webhook

import (
	"net/http"
	"testing"
)

// A summoned vessel is owned by the person who linked the actor's GitHub account, found by the
// payload's numeric id: a renamed login still resolves, and a login a stranger took over does not.
func TestSpawnOwnerFollowsTheLinkedAccount(t *testing.T) {
	body := func(login, id string) []byte {
		return []byte(`{
		"action":"created",
		"comment":{"id":99,"body":"@poseidon take a look","author_association":"MEMBER","user":{"login":"` + login + `","id":` + id + `}},
		"issue":{"number":42,"title":"a bug","html_url":"https://github.com/example-org/test/issues/42","pull_request":{"url":"x"}},
		"repository":{"full_name":"example-org/test"},
		"sender":{"login":"` + login + `","type":"User"}
	}`)
	}
	for _, tc := range []struct {
		name      string
		login, id string
		identity  stubIdentity
		want      string // the spawned vessel's owner; empty when none spawns
	}{
		{"a linked actor", "alice", "7", stubIdentity{"#7": "u-alice"}, "u-alice"},
		{"a renamed login keeps its account", "alice-renamed", "7", stubIdentity{"#7": "u-alice", "alice": "u-alice"}, "u-alice"},
		{"a login another account took over", "alice", "8", stubIdentity{"#7": "u-alice", "alice": "u-alice"}, ""},
		{"an org member who linked nothing", "alice", "9", stubIdentity{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, r := newHarness("", false)
			h.Identity = tc.identity
			b := body(tc.login, tc.id)
			if w := post(t, h, "issue_comment", string(b), sign(b)); w.Code != http.StatusAccepted {
				t.Fatalf("want 202, got %d", w.Code)
			}
			wantSpawns := 0
			if tc.want != "" {
				wantSpawns = 1
			}
			spawns := of[spawnRecord](r.settle(has[spawnRecord](wantSpawns)))
			if len(spawns) != wantSpawns || (wantSpawns == 1 && spawns[0].ownerID != tc.want) {
				t.Fatalf("spawns = %+v, want owner %q", spawns, tc.want)
			}
		})
	}
}
