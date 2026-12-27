package navigation

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Each source reads under the deadline, at most Workers at once: an error, a panic or a miss
// is unavailable, never a zero, and the viewer is passed through.
func TestReadIsBoundedAndFailsPerSource(t *testing.T) {
	var running, peak atomic.Int32
	read := func(b moduleapi.NavigationBadge, err error, wait time.Duration) func(context.Context, moduleapi.Viewer) (moduleapi.NavigationBadge, error) {
		return func(ctx context.Context, v moduleapi.Viewer) (moduleapi.NavigationBadge, error) {
			n := running.Add(1)
			defer running.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
			}
			if v.Email != "a@x" {
				return moduleapi.NavigationBadge{}, errors.New("no viewer")
			}
			return b, err
		}
	}
	reg := NewRegistry()
	cases := map[string]struct {
		src  func(context.Context, moduleapi.Viewer) (moduleapi.NavigationBadge, error)
		want moduleapi.NavigationBadge
	}{
		"count":  {read(moduleapi.CountBadge(3), nil, 20*time.Millisecond), moduleapi.NavigationBadge{Count: ptr(3), Available: true}},
		"lit":    {read(moduleapi.NavigationBadge{Highlight: true}, nil, 20*time.Millisecond), moduleapi.NavigationBadge{Highlight: true, Available: true}},
		"error":  {read(moduleapi.CountBadge(5), errors.New("down"), 0), moduleapi.NavigationBadge{}},
		"slow":   {read(moduleapi.CountBadge(1), nil, time.Second), moduleapi.NavigationBadge{}},
		"panics": {func(context.Context, moduleapi.Viewer) (moduleapi.NavigationBadge, error) { panic("boom") }, moduleapi.NavigationBadge{}},
		"more1":  {read(moduleapi.CountBadge(0), nil, 20*time.Millisecond), moduleapi.NavigationBadge{Count: ptr(0), Available: true}},
		"more2":  {read(moduleapi.CountBadge(0), nil, 20*time.Millisecond), moduleapi.NavigationBadge{Count: ptr(0), Available: true}},
	}
	for tab, c := range cases {
		if err := reg.Register("m-"+tab, moduleapi.NavigationSource{TabID: tab, Read: c.src}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register("other", moduleapi.NavigationSource{TabID: "count", Read: cases["count"].src}); err == nil {
		t.Fatal("a second source for one tab was accepted")
	}
	reg.Drop("m-more2")
	delete(cases, "more2")
	reg.Seal()
	if err := reg.Register("late", moduleapi.NavigationSource{TabID: "late", Read: cases["count"].src}); !errors.Is(err, ErrSealed) {
		t.Fatalf("register after Seal = %v", err)
	}

	got := (&Service{Registry: reg, Deadline: 100 * time.Millisecond,
		Permits: func(context.Context, moduleapi.Viewer, string) bool { return true }}).Read(context.Background(), moduleapi.Viewer{Email: "a@x"})
	if len(got.Tabs) != len(cases) {
		t.Fatalf("tabs = %v, want %d", got.Tabs, len(cases))
	}
	for tab, c := range cases {
		g := got.Tabs[tab]
		if g.Available != c.want.Available || g.Highlight != c.want.Highlight || (g.Count == nil) != (c.want.Count == nil) ||
			(g.Count != nil && *g.Count != *c.want.Count) {
			t.Errorf("%s = %+v, want %+v", tab, g, c.want)
		}
	}
	if p := peak.Load(); p > DefaultWorkers {
		t.Fatalf("%d sources read at once, want at most %d", p, DefaultWorkers)
	}
}

func ptr(n int) *int { return &n }
