package modhost

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type bucketSource moduleapi.InboxBucket

func (b bucketSource) Bucket() moduleapi.InboxBucket { return moduleapi.InboxBucket(b) }

func (bucketSource) Items(context.Context, moduleapi.InboxRequest) ([]moduleapi.InboxItem, error) {
	return nil, nil
}

// owners reads which owner registered each bucket key, through a Service's output.
func owners(t *testing.T, reg *inbox.Registry) map[string]bool {
	t.Helper()
	resp := inbox.New(inbox.Config{Sources: reg, Opens: func(context.Context, string, string) bool { return true }}).For(context.Background(), "a@x", moduleapi.Viewer{})
	got := map[string]bool{}
	for _, key := range []string{"checks", "polls", "runs", "dupe"} {
		if _, ok := resp.Buckets.Get(key); ok {
			got[key] = true
		}
	}
	return got
}

// A module's buckets join every Inbox only once its Provision succeeded; a refused or
// failed one leaves no bucket behind and fails that module alone.
func TestModuleInboxBucketsJoinOnlyOnSuccess(t *testing.T) {
	reg := inbox.NewRegistry()
	if err := reg.Register(inbox.OwnerCore, bucketSource{Key: "runs", Kind: "run", Order: 20}); err != nil {
		t.Fatal(err)
	}
	register := func(b moduleapi.InboxBucket, then error) func(moduleapi.Host) error {
		return func(h moduleapi.Host) error {
			h.Inbox().Register(bucketSource(b))
			return then
		}
	}
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{
		fakeModule{man: manifest("checks", dash("/api/checks")), provision: register(moduleapi.InboxBucket{Key: "checks", Kind: "check", Order: 40}, nil)},
		fakeModule{man: manifest("polls", dash("/api/polls")), provision: register(moduleapi.InboxBucket{Key: "polls", Kind: "poll", Order: 45}, errors.New("no"))},
		fakeModule{man: manifest("clash", dash("/api/clash")), provision: register(moduleapi.InboxBucket{Key: "dupe", Kind: "dupe", Order: 20}, nil)},
		fakeModule{man: manifest("twice", dash("/api/twice")), provision: func(h moduleapi.Host) error {
			h.Inbox().Register(bucketSource{Key: "dupe", Kind: "d1", Order: 47})
			h.Inbox().Register(bucketSource{Key: "dupe", Kind: "d2", Order: 48})
			return nil
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Inbox: reg})
	if got := owners(t, reg); !got["runs"] || !got["checks"] || got["polls"] || got["dupe"] {
		t.Fatalf("buckets after provisioning: %v", got)
	}
	for _, id := range []string{"polls", "clash", "twice"} {
		if h.byID[id].status() != StatusFailed {
			t.Errorf("%s: status %s, want failed", id, h.byID[id].status())
		}
	}
	if h.byID["checks"].status() != StatusOK {
		t.Fatalf("checks failed")
	}

	// A module failing at mount (a path reaching core's) takes its buckets with it.
	h.Mount(http.NewServeMux(), Surfaces{
		Dashboard: func(next http.Handler) http.Handler { return next },
		Agent:     func(next http.Handler) http.Handler { return next },
		Notes:     &agentapi.ActionNotes{},
		Core:      []string{"/api/checks/"},
	})
	if got := owners(t, reg); got["checks"] || !got["runs"] {
		t.Fatalf("buckets after a failed mount: %v", got)
	}
}
