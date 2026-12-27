package moduletest

import (
	"context"
	"fmt"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Inbox implements moduleapi.Host: it records each source and panics on a bucket the
// gateway would refuse (blank, or sharing a Key, Kind or Order with core or another).
func (h *Host) Inbox() moduleapi.InboxPoint { return testInbox{h} }

type testInbox struct{ h *Host }

func (p testInbox) Register(src moduleapi.InboxSource) {
	if src == nil {
		panic("moduletest: nil inbox source")
	}
	b := src.Bucket()
	if strings.TrimSpace(b.Key) == "" || strings.TrimSpace(b.Kind) == "" || b.Order < 1 {
		panic(fmt.Sprintf("moduletest: inbox bucket %+v needs a Key, a Kind and an Order above 0", b))
	}
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	taken := append([]moduleapi.InboxBucket{moduleapi.AccessRequestInboxBucket()}, moduleapi.CoreInboxBuckets()...)
	for _, s := range p.h.inbox {
		taken = append(taken, s.Bucket())
	}
	for _, o := range taken {
		if o.Key == b.Key || o.Kind == b.Kind || o.Order == b.Order {
			panic(fmt.Sprintf("moduletest: inbox bucket %+v collides with %+v", b, o))
		}
	}
	p.h.inbox = append(p.h.inbox, src)
}

// InboxSources returns the sources the module registered, in order.
func (h *Host) InboxSources() []moduleapi.InboxSource {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]moduleapi.InboxSource(nil), h.inbox...)
}

// InboxItems runs the source of bucket key for req, failing the test when it errors or
// when the module registered no such bucket.
func (h *Host) InboxItems(ctx context.Context, key string, req moduleapi.InboxRequest) []moduleapi.InboxItem {
	h.t.Helper()
	for _, s := range h.InboxSources() {
		if s.Bucket().Key != key {
			continue
		}
		items, err := s.Items(ctx, req)
		if err != nil {
			h.t.Fatalf("inbox bucket %s: %v", key, err)
		}
		return items
	}
	h.t.Fatalf("no inbox bucket %q", key)
	return nil
}
