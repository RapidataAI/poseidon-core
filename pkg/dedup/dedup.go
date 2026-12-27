// Package dedup provides a concurrency-safe, bounded set for deduplicating
// keys (e.g. webhook delivery IDs or chat message names) over a sliding time
// window. Unlike a plain map[string]bool guarded by a mutex, it never grows
// without bound: entries expire after a TTL and a hard size cap is enforced as
// a backstop.
package dedup

import (
	"sync"
	"time"
)

// Set deduplicates string keys over a sliding TTL window with a hard size cap.
// The zero value is not usable; construct with New.
type Set struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	seen map[string]time.Time
	// now is the clock, injectable for tests. nil means time.Now.
	now func() time.Time
}

// New returns a Set that treats a key as a duplicate if it was last seen less
// than ttl ago, retaining at most ~max keys.
func New(ttl time.Duration, max int) *Set {
	if max < 1 {
		max = 1
	}
	return &Set{
		ttl:  ttl,
		max:  max,
		seen: make(map[string]time.Time),
		now:  time.Now,
	}
}

// Seen records key as seen now and reports whether it was already present
// within the TTL window (i.e. this is a duplicate delivery).
func (s *Set) Seen(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if t, ok := s.seen[key]; ok && now.Sub(t) < s.ttl {
		// Refresh so an actively-retried delivery stays deduplicated for as
		// long as the retries keep arriving.
		s.seen[key] = now
		return true
	}
	s.prune(now)
	s.seen[key] = now
	return false
}

// prune drops expired entries and, as a backstop against a burst of unique
// keys within one TTL window, clears the set entirely if it is still at the
// cap. Dedup is best-effort: the cost of the rare full clear is a small
// reopened replay window, never incorrect processing.
func (s *Set) prune(now time.Time) {
	for k, t := range s.seen {
		if now.Sub(t) >= s.ttl {
			delete(s.seen, k)
		}
	}
	if len(s.seen) >= s.max {
		clear(s.seen)
	}
}

// Has reports whether key was seen within the TTL window without recording it
// (unlike Seen). Use it to test membership of a set another caller populates.
func (s *Set) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	t, ok := s.seen[key]
	return ok && s.now().Sub(t) < s.ttl
}

// Len reports the current number of retained keys (for tests / metrics).
func (s *Set) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}
