package moduletest

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// WithRunners replaces the default *Runners, which knows no vessel.
func WithRunners(r moduleapi.Runners) Option { return func(h *Host) { h.platform.runners = r } }

// Runners implements moduleapi.Host.
func (h *Host) Runners() moduleapi.Runners {
	h.useSeam(moduleapi.SeamRunners)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.platform.runners == nil {
		h.platform.runners = &Runners{}
	}
	return h.platform.runners
}

// Runners is a moduleapi.Runners fake. Tokens holds each runner-enabled vessel's runner token and
// RunPods each run pod's; Authenticate checks a bearer against them as core does, and Err fails
// Dispatch and Heartbeat.
type Runners struct {
	Tokens  map[string]string
	RunPods map[string]string
	Err     error

	mu         sync.Mutex
	dispatched []Dispatch
	beats      []Heartbeat
}

// Dispatch is one started run the module handed to a vessel's runner.
type Dispatch struct {
	Vessel string
	RunID  int64
}

// Heartbeat is one stamp (or, with a nil At, clear) of a vessel's run heartbeat.
type Heartbeat struct {
	Vessel string
	At     *time.Time
}

// Authenticate implements moduleapi.Runners.
func (f *Runners) Authenticate(r *http.Request) (moduleapi.SidecarCaller, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token = strings.TrimSpace(token)
	if !ok || token == "" {
		return moduleapi.SidecarCaller{}, errors.New("missing or malformed Authorization header")
	}
	vessel := r.Header.Get("X-Poseidon-Vessel")
	if vessel == "" {
		for pod, want := range f.RunPods {
			if want != "" && subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1 {
				return moduleapi.SidecarCaller{RunPod: pod}, nil
			}
		}
		return moduleapi.SidecarCaller{}, errors.New("token is not bound to a run pod")
	}
	want, known := f.Tokens[vessel]
	switch {
	case !known || want == "":
		return moduleapi.SidecarCaller{}, errors.New("vessel has no runner token issued")
	case subtle.ConstantTimeCompare([]byte(token), []byte(want)) != 1:
		return moduleapi.SidecarCaller{}, errors.New("invalid token")
	}
	return moduleapi.SidecarCaller{Vessel: vessel}, nil
}

// Enabled implements moduleapi.Runners: a vessel with a runner token has a runner.
func (f *Runners) Enabled(_ context.Context, vessel string) (bool, error) {
	_, ok := f.Tokens[vessel]
	return ok, nil
}

// Dispatch implements moduleapi.Runners.
func (f *Runners) Dispatch(_ context.Context, vessel string, runID int64) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dispatched = append(f.dispatched, Dispatch{vessel, runID})
	return nil
}

// Heartbeat implements moduleapi.Runners.
func (f *Runners) Heartbeat(_ context.Context, vessel string, at *time.Time) error {
	if f.Err != nil {
		return f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beats = append(f.beats, Heartbeat{vessel, at})
	return nil
}

// Dispatched returns the runs handed to runners so far.
func (f *Runners) Dispatched() []Dispatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dispatched)
}

// Heartbeats returns the heartbeat stamps and clears so far.
func (f *Runners) Heartbeats() []Heartbeat {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.beats)
}
