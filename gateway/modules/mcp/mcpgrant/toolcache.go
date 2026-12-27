package mcpgrant

import (
	"context"
	"sync"
	"time"
)

// Kind is how the proxy treats a tools/call.
type Kind int

const (
	// KindUnknown is a name the upstream does not list: refused.
	KindUnknown Kind = iota
	// KindRead is a tool the upstream annotates readOnlyHint: true: forwarded.
	KindRead
	// KindWrite is every other listed tool: held for the owner's approval.
	KindWrite
)

const (
	toolCacheTTL = 10 * time.Minute
	// toolRefetchEvery bounds how often a name the cache lacks triggers a fresh tools/list,
	// so an agent calling made-up names cannot turn each call into an upstream round trip.
	toolRefetchEvery = 30 * time.Second
)

// ToolCache keeps each server's upstream tools/list per person, as the gateway itself fetched it.
// Classification never trusts the client's request or a list the client relayed.
type ToolCache struct {
	mu      sync.Mutex
	entries map[string]toolEntry
	now     func() time.Time
}

type toolEntry struct {
	tools map[string]Tool
	at    time.Time
}

// Classify looks name up under key (server, person and url), fetching the list when it is missing,
// stale, or lacks name. A fetch error is returned, so the caller fails closed.
func (c *ToolCache) Classify(ctx context.Context, key, name string,
	fetch func(context.Context) ([]Tool, error),
) (Tool, Kind, error) {
	now := c.clock()
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if ok && now.Sub(e.at) < toolCacheTTL {
		if t, found := e.tools[name]; found {
			return t, kindOf(t), nil
		}
		if now.Sub(e.at) < toolRefetchEvery {
			return Tool{Name: name}, KindUnknown, nil
		}
	}
	tools, err := fetch(ctx)
	if err != nil {
		return Tool{Name: name}, KindUnknown, err
	}
	e = toolEntry{tools: make(map[string]Tool, len(tools)), at: now}
	for _, t := range tools {
		e.tools[t.Name] = t
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]toolEntry{}
	}
	for k, old := range c.entries {
		if now.Sub(old.at) > toolCacheTTL {
			delete(c.entries, k)
		}
	}
	c.entries[key] = e
	c.mu.Unlock()
	t, found := e.tools[name]
	if !found {
		return Tool{Name: name}, KindUnknown, nil
	}
	return t, kindOf(t), nil
}

func kindOf(t Tool) Kind {
	if t.ReadOnly {
		return KindRead
	}
	return KindWrite
}

func (c *ToolCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
