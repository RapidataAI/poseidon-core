// Package navigation serves GET /api/navigation: the top bar's badges, one count reader per
// registered source, so no page polls a full feature list for a number.
package navigation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// Defaults for Service: how many sources read at once, and how long one may take.
const (
	DefaultWorkers         = 4
	DefaultDeadline        = 250 * time.Millisecond
	maxConcurrentPerSource = 2
)

type registered struct {
	owner string
	src   moduleapi.NavigationSource
}

// Registry is the set of badge sources, each owned by a module.
type Registry struct {
	mu      sync.RWMutex
	sealed  bool
	sources []registered
}

// NewRegistry returns a Registry holding no sources yet.
func NewRegistry() *Registry { return &Registry{} }

// ErrSealed is a registration after the gateway finished provisioning.
var ErrSealed = errors.New("navigation: sources are registered only while the gateway provisions")

// Check reports why src cannot join: no TabID or Read, or a TabID another source has.
func (r *Registry) Check(src moduleapi.NavigationSource) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.check(src)
}

func (r *Registry) check(src moduleapi.NavigationSource) error {
	if strings.TrimSpace(src.TabID) == "" || src.Read == nil {
		return fmt.Errorf("navigation source %q: want a TabID and a Read", src.TabID)
	}
	for _, s := range r.sources {
		if s.src.TabID == src.TabID {
			return fmt.Errorf("navigation tab %q is %s's", src.TabID, s.owner)
		}
	}
	return nil
}

// Register adds src on behalf of owner, a module id.
func (r *Registry) Register(owner string, src moduleapi.NavigationSource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return ErrSealed
	}
	if err := r.check(src); err != nil {
		return err
	}
	r.sources = append(r.sources, registered{owner: owner, src: src})
	return nil
}

// Drop removes every source owner registered, for a module that failed after provisioning.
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

// Response is GET /api/navigation's body.
type Response struct {
	Tabs        map[string]moduleapi.NavigationBadge `json:"tabs"`
	GeneratedAt time.Time                            `json:"generatedAt"`
}

// Service reads every registered source for one viewer.
type Service struct {
	Registry *Registry
	Workers  int
	Deadline time.Duration
	// Metrics records navigation badge outcomes when set; nil-safe.
	Metrics *obs.GatewayMetrics
	// Viewer is the signed-in caller of a request; ok is false without one.
	Viewer func(r *http.Request) (moduleapi.Viewer, bool)
	// Permits says whether the viewer may open a module's pages; a source of a module they may not is not read,
	// and without Permits none is.
	Permits func(ctx context.Context, v moduleapi.Viewer, module string) bool

	semMu      sync.Mutex
	sourceSems map[string]chan struct{}
	flights    singleflight.Group
}

func (s *Service) sourceSem(tabID string) chan struct{} {
	s.semMu.Lock()
	defer s.semMu.Unlock()
	if s.sourceSems == nil {
		s.sourceSems = map[string]chan struct{}{}
	}
	sem, ok := s.sourceSems[tabID]
	if !ok {
		sem = make(chan struct{}, maxConcurrentPerSource)
		s.sourceSems[tabID] = sem
	}
	return sem
}

// Read runs the sources, at most Workers at a time, each under Deadline. A source that
// errors, panics or misses the deadline is unavailable; per-source caps isolate a hung
// module from starving others while singleflight coalesces concurrent reads per viewer.
func (s *Service) Read(ctx context.Context, v moduleapi.Viewer) Response {
	sources := s.Registry.snapshot()
	sources = slices.DeleteFunc(sources, func(r registered) bool { return s.Permits == nil || !s.Permits(ctx, v, r.owner) })
	workers, deadline := s.Workers, s.Deadline
	if workers <= 0 {
		workers = DefaultWorkers
	}
	if deadline <= 0 {
		deadline = DefaultDeadline
	}
	reqSem := make(chan struct{}, workers)
	badges := make([]moduleapi.NavigationBadge, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Go(func() {
			badges[i] = s.readOne(ctx, reqSem, src, v, deadline)
		})
	}
	wg.Wait()
	out := Response{Tabs: make(map[string]moduleapi.NavigationBadge, len(sources)), GeneratedAt: time.Now().UTC()}
	for i, src := range sources {
		out.Tabs[src.src.TabID] = badges[i]
	}
	return out
}

func (s *Service) readOne(ctx context.Context, reqSem chan struct{}, src registered, v moduleapi.Viewer, deadline time.Duration) moduleapi.NavigationBadge {
	select {
	case reqSem <- struct{}{}:
		defer func() { <-reqSem }()
	case <-ctx.Done():
		return moduleapi.NavigationBadge{}
	}

	waitCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	key := src.src.TabID + "|" + v.UserID
	ch := s.flights.DoChan(key, func() (any, error) {
		return s.fetchSource(ctx, src, v, deadline), nil
	})
	select {
	case res := <-ch:
		b, _ := res.Val.(moduleapi.NavigationBadge)
		return b
	case <-waitCtx.Done():
		return moduleapi.NavigationBadge{}
	}
}

func (s *Service) fetchSource(parentCtx context.Context, src registered, v moduleapi.Viewer, deadline time.Duration) moduleapi.NavigationBadge {
	rctx, cancel := context.WithTimeout(moduleapi.WithViewer(context.WithoutCancel(parentCtx), v), deadline)
	defer cancel()
	start := time.Now()
	sem := s.sourceSem(src.src.TabID)

	select {
	case sem <- struct{}{}:
	case <-rctx.Done():
		slog.WarnContext(parentCtx, "navigation: badge missed its deadline waiting for source slot", "module", src.owner, "tab", src.src.TabID)
		s.Metrics.RecordModuleHook(parentCtx, src.owner, "navigation", obs.HookTimeout, time.Since(start))
		return moduleapi.NavigationBadge{}
	}

	type result struct {
		b   moduleapi.NavigationBadge
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("panic: %v\n%s", p, debug.Stack())}
			}
			<-sem
		}()
		b, err := src.src.Read(rctx, v)
		done <- result{b, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			outcome := obs.HookError
			if rctx.Err() == context.DeadlineExceeded {
				outcome = obs.HookTimeout
			}
			slog.WarnContext(parentCtx, "navigation: badge unavailable", "module", src.owner, "tab", src.src.TabID, "error", r.err)
			s.Metrics.RecordModuleHook(parentCtx, src.owner, "navigation", outcome, time.Since(start))
			return moduleapi.NavigationBadge{}
		}
		s.Metrics.RecordModuleHook(parentCtx, src.owner, "navigation", obs.HookOK, time.Since(start))
		r.b.Available = true
		return r.b
	case <-rctx.Done():
		slog.WarnContext(parentCtx, "navigation: badge missed its deadline", "module", src.owner, "tab", src.src.TabID)
		s.Metrics.RecordModuleHook(parentCtx, src.owner, "navigation", obs.HookTimeout, time.Since(start))
		return moduleapi.NavigationBadge{}
	}
}

// ServeHTTP answers GET /api/navigation for the signed-in caller.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	v, ok := s.Viewer(r)
	if !ok || v.Email == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in to read navigation")
		return
	}
	moduleapi.WriteJSON(w, s.Read(r.Context(), v))
}
