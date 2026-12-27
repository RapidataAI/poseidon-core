package inbox

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// OwnerCore names core's own buckets (coreBuckets), beside the module ids.
const OwnerCore = "core"

// Registry is the set of buckets added to every Inbox, each owned by core or a module.
// Core's five built-in buckets are reserved in it from the start.
type Registry struct {
	mu      sync.RWMutex
	sealed  bool
	sources []registered
}

type registered struct {
	owner  string
	bucket moduleapi.InboxBucket
	src    moduleapi.InboxSource
}

// NewRegistry returns a Registry holding no sources yet.
func NewRegistry() *Registry { return &Registry{} }

// Check reports why b cannot join the Inbox: a blank Key or Kind, an Order below 1, or a
// Key, Kind or Order core or a registered bucket already has.
func (r *Registry) Check(b moduleapi.InboxBucket) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.check(b)
}

func (r *Registry) check(b moduleapi.InboxBucket) error {
	if strings.TrimSpace(b.Key) == "" || strings.TrimSpace(b.Kind) == "" || b.Order < 1 {
		return fmt.Errorf("inbox bucket %+v: want a Key, a Kind and an Order above 0", b)
	}
	taken := func(other moduleapi.InboxBucket, owner string) error {
		switch {
		case other.Key == b.Key:
			return fmt.Errorf("inbox bucket key %q is %s's", b.Key, owner)
		case other.Kind == b.Kind:
			return fmt.Errorf("inbox bucket kind %q is %s's", b.Kind, owner)
		case other.Order == b.Order:
			return fmt.Errorf("inbox bucket order %d is %s's (bucket %q)", b.Order, owner, other.Key)
		}
		return nil
	}
	for _, c := range coreBuckets {
		if err := taken(c, OwnerCore); err != nil {
			return err
		}
	}
	for _, s := range r.sources {
		if err := taken(s.bucket, s.owner); err != nil {
			return err
		}
	}
	return nil
}

// ErrSealed is a registration after the gateway finished provisioning.
var ErrSealed = errors.New("inbox: sources are registered only while the gateway provisions")

// Register adds src to every Inbox on behalf of owner, a module id.
func (r *Registry) Register(owner string, src moduleapi.InboxSource) error {
	if src == nil {
		return errors.New("inbox: nil source")
	}
	b := src.Bucket()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return ErrSealed
	}
	if err := r.check(b); err != nil {
		return err
	}
	r.sources = append(r.sources, registered{owner: owner, bucket: b, src: src})
	return nil
}

// Drop removes every bucket owner registered, for a module that failed after provisioning.
func (r *Registry) Drop(owner string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.sources[:0]
	for _, s := range r.sources {
		if s.owner != owner {
			kept = append(kept, s)
		}
	}
	r.sources = kept
}

// Seal refuses every later Register.
func (r *Registry) Seal() {
	r.mu.Lock()
	r.sealed = true
	r.mu.Unlock()
}

func (r *Registry) snapshot() []registered {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]registered(nil), r.sources...)
}
