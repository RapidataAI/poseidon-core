package authz

import (
	"context"
	"sync"
	"time"
)

const (
	// subjectCacheTTL bounds how long another replica keeps answering with a person's groups from before a change.
	subjectCacheTTL   = 5 * time.Second
	maxCachedSubjects = 4096
)

// SubjectCache is a SubjectSource that keeps each person's Subject for subjectCacheTTL, so the access gate,
// /auth/verify and one page's permission checks share a single users read. A failed read is never kept.
type SubjectCache struct {
	src SubjectSource
	now func() time.Time

	mu      sync.Mutex
	gen     uint64
	entries map[string]cachedSubject
}

type cachedSubject struct {
	subject Subject
	at      time.Time
}

// NewSubjectCache caches src's answers.
func NewSubjectCache(src SubjectSource) *SubjectCache {
	return &SubjectCache{src: src, now: time.Now, entries: map[string]cachedSubject{}}
}

// SubjectByID implements SubjectSource.
func (c *SubjectCache) SubjectByID(ctx context.Context, userID string) (Subject, error) {
	now := c.now()
	c.mu.Lock()
	e, hit := c.entries[userID]
	gen := c.gen
	c.mu.Unlock()
	if hit && now.Sub(e.at) < subjectCacheTTL {
		return e.subject.clone(), nil
	}
	subject, err := c.src.SubjectByID(ctx, userID)
	if err != nil {
		return Subject{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A read that began before Forget may hold the old groups.
	if c.gen != gen {
		return subject, nil
	}
	if len(c.entries) >= maxCachedSubjects {
		for id, old := range c.entries {
			if now.Sub(old.at) >= subjectCacheTTL {
				delete(c.entries, id)
			}
		}
		if len(c.entries) >= maxCachedSubjects {
			clear(c.entries)
		}
	}
	c.entries[userID] = cachedSubject{subject: subject.clone(), at: now}
	return subject, nil
}

// Forget drops every cached answer, so a change to someone's groups takes effect on this replica at once.
func (c *SubjectCache) Forget() {
	c.mu.Lock()
	c.gen++
	clear(c.entries)
	c.mu.Unlock()
}
