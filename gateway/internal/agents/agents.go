// Package agents is core's registry of what a vessel runs on: the providers, harnesses and model
// families modules declare. Every spawn surface asks it first.
package agents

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

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// State is whether an owner serves its ids right now.
type State int

// The states an owner's ids can be in; core's are always Serving.
const (
	Serving State = iota
	Disabled
	Failed
)

// ErrSealed is a keys registration after boot.
var ErrSealed = errors.New("agents: registered after the gateway sealed its agent registry")

// Registry knows who serves each provider, harness and model prefix. A nil *Registry serves nothing.
type Registry struct {
	Log *slog.Logger

	mu     sync.RWMutex
	owners []*owner
	sealed bool
}

type owner struct {
	// name is the module id, or a core feature's name when module is false.
	name    string
	module  bool
	ids     moduleapi.AgentIDs
	state   func() State
	keys    []moduleapi.AgentKeys
	mounts  []mountHook
	reports []moduleapi.AgentReports
}

// KeyReader reads a module's keys in userID's credential Secret.
type KeyReader func(ctx context.Context, userID string) (map[string][]byte, error)

type mountHook struct {
	read KeyReader
	fn   moduleapi.AgentMounts
}

func (o *owner) serving() bool { return !o.module || o.state() == Serving }

// New is an empty registry.
func New() *Registry { return &Registry{} }

var empty = New()

func (r *Registry) orNew() *Registry {
	if r == nil {
		return empty
	}
	return r
}

// Core adds ids core serves itself under name, with the keys a vessel on them mounts.
func (r *Registry) Core(name string, ids moduleapi.AgentIDs, keys moduleapi.AgentKeys) error {
	o := &owner{name: name, ids: ids}
	if keys != nil {
		o.keys = []moduleapi.AgentKeys{keys}
	}
	return r.add(o)
}

// Declare records module's ids; state says whether it serves them now. An id another owner
// already claims is an error, and the first owner keeps it.
func (r *Registry) Declare(module string, ids moduleapi.AgentIDs, state func() State) error {
	if state == nil {
		return fmt.Errorf("agents: module %s declared ids without a state", module)
	}
	return r.add(&owner{name: module, module: true, ids: ids, state: state})
}

func (r *Registry) add(o *owner) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return ErrSealed
	}
	for _, other := range r.owners {
		if what := idsOverlap(other.ids, o.ids); what != "" {
			return fmt.Errorf("agents: %s claims %s, which %s already serves", o.name, what, other.name)
		}
	}
	r.owners = append(r.owners, o)
	return nil
}

// AddKeys registers a declared module's keys hook.
func (r *Registry) AddKeys(module string, fn moduleapi.AgentKeys) error {
	if fn == nil {
		return fmt.Errorf("agents: module %s registered nil keys", module)
	}
	return r.register(module, "keys", func(o *owner) { o.keys = append(o.keys, fn) })
}

// AddMounts registers a declared module's mounts hook, asked with the keys read reads.
func (r *Registry) AddMounts(module string, read KeyReader, fn moduleapi.AgentMounts) error {
	if fn == nil || read == nil {
		return fmt.Errorf("agents: module %s registered nil mounts", module)
	}
	return r.register(module, "mounts", func(o *owner) { o.mounts = append(o.mounts, mountHook{read: read, fn: fn}) })
}

// AddReports registers a declared module's reports hook.
func (r *Registry) AddReports(module string, fn moduleapi.AgentReports) error {
	if fn == nil {
		return fmt.Errorf("agents: module %s registered nil reports", module)
	}
	return r.register(module, "reports", func(o *owner) { o.reports = append(o.reports, fn) })
}

func (r *Registry) register(module, what string, add func(*owner)) error {
	if r == nil {
		return errors.New("agents: nil registry")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return ErrSealed
	}
	o := r.find(module)
	if o == nil {
		return fmt.Errorf("agents: module %s registered %s without declaring Manifest.Agents", module, what)
	}
	add(o)
	return nil
}

func (r *Registry) find(module string) *owner {
	for _, o := range r.owners {
		if o.module && o.name == module {
			return o
		}
	}
	return nil
}

// Withdraw drops the hooks of a module that failed; its ids stay declared, refused as failed.
func (r *Registry) Withdraw(module string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.find(module); o != nil {
		o.keys, o.mounts, o.reports = nil, nil, nil
	}
}

// Seal refuses every later registration.
func (r *Registry) Seal() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sealed = true
}

func normalizeSelection(sel moduleapi.AgentSelection) moduleapi.AgentSelection {
	sel.Harness = strings.TrimSpace(sel.Harness)
	sel.Provider = strings.TrimSpace(sel.Provider)
	if moduleapi.IsNativeProvider(sel.Provider) {
		sel.Provider = moduleapi.NativeProvider
	}
	sel.Model = strings.TrimSpace(sel.Model)
	return sel
}

// Check refuses a selection naming an id nobody serves: 400 module_disabled for a switched-off
// module, 503 module_unavailable for a failed one, 400 invalid_* for an id no owner declares.
func (r *Registry) Check(sel moduleapi.AgentSelection) *moduleapi.SpawnError {
	r = r.orNew()
	sel = normalizeSelection(sel)
	r.mu.RLock()
	defer r.mu.RUnlock()
	harnesses := func(ids moduleapi.AgentIDs) []string { return ids.Harnesses }
	if sel.Harness != "" {
		if se := r.checkID("harness", "invalid_harness", sel.Harness, harnesses); se != nil {
			return se
		}
	}
	providers := func(ids moduleapi.AgentIDs) []string { return ids.Providers }
	if sel.Provider != "" && !moduleapi.IsNativeProvider(sel.Provider) {
		if se := r.checkID("provider", "invalid_provider", sel.Provider, providers); se != nil {
			return se
		}
	}
	modelLower := strings.ToLower(sel.Model)
	for _, o := range r.owners {
		if slices.ContainsFunc(o.ids.ModelPrefixes, func(p string) bool {
			return p != "" && strings.HasPrefix(modelLower, strings.ToLower(p))
		}) {
			return refusal(o, "model", sel.Model)
		}
	}
	return nil
}

func (r *Registry) checkID(what, invalid, id string, of func(moduleapi.AgentIDs) []string) *moduleapi.SpawnError {
	for _, o := range r.owners {
		if slices.Contains(of(o.ids), id) {
			return refusal(o, what, id)
		}
	}
	return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: invalid,
		Message: fmt.Sprintf("%s %q is not available on this gateway", what, id)}
}

func refusal(o *owner, what, id string) *moduleapi.SpawnError {
	if !o.module {
		return nil
	}
	switch o.state() {
	case Disabled:
		return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: "module_disabled",
			Message: fmt.Sprintf("%s %q needs the %s module, which is not enabled on this deployment", what, id, o.name)}
	case Failed:
		return &moduleapi.SpawnError{Status: http.StatusServiceUnavailable, Code: "module_unavailable",
			Message: fmt.Sprintf("%s %q needs the %s module, which failed to start on this gateway", what, id, o.name)}
	}
	return nil
}

// ServingHarnesses returns the sorted harness ids currently served by any owner.
func (r *Registry) ServingHarnesses() []string {
	r = r.orNew()
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for _, o := range r.owners {
		for _, h := range o.ids.Harnesses {
			if o.serving() && h != "" && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Keys lists what a vessel on sel mounts, one key per kind, asking every serving owner sel
// names. A hook that panics is logged and adds nothing.
func (r *Registry) Keys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	r = r.orNew()
	sel = normalizeSelection(sel)
	r.mu.RLock()
	var hooks []ownedHook
	for _, o := range r.owners {
		if ownerMatches(o.ids, sel) && o.serving() {
			for _, fn := range o.keys {
				hooks = append(hooks, ownedHook{o.name, fn})
			}
		}
	}
	r.mu.RUnlock()
	var out []moduleapi.AgentKey
	for _, h := range hooks {
		for _, k := range r.ask(h, sel, via) {
			if k.Kind != "" && !slices.ContainsFunc(out, func(o moduleapi.AgentKey) bool { return o.Kind == k.Kind }) {
				out = append(out, k)
			}
		}
	}
	return out
}

type ownedHook struct {
	owner string
	fn    moduleapi.AgentKeys
}

func (r *Registry) ask(h ownedHook, sel moduleapi.AgentSelection, via moduleapi.SpawnVia) (keys []moduleapi.AgentKey) {
	defer func() {
		if p := recover(); p != nil {
			r.logger().Error("agents: keys hook panicked; the vessel mounts nothing for it", "owner", h.owner,
				"panic", p, "stack", string(debug.Stack()))
			keys = nil
		}
	}()
	return h.fn(sel, via)
}

func ownerMatches(ids moduleapi.AgentIDs, sel moduleapi.AgentSelection) bool {
	if slices.Contains(ids.Providers, sel.Provider) {
		return true
	}
	if slices.Contains(ids.Harnesses, sel.Harness) {
		return true
	}
	modelLower := strings.ToLower(sel.Model)
	return slices.ContainsFunc(ids.ModelPrefixes, func(p string) bool {
		return p != "" && strings.HasPrefix(modelLower, strings.ToLower(p))
	})
}

func idsOverlap(a, b moduleapi.AgentIDs) string {
	if what := a.Overlaps(b); what != "" {
		return what
	}
	for _, x := range a.Providers {
		if slices.ContainsFunc(b.Providers, func(y string) bool { return strings.EqualFold(x, y) }) {
			return "provider " + x
		}
	}
	for _, x := range a.Harnesses {
		if slices.ContainsFunc(b.Harnesses, func(y string) bool { return strings.EqualFold(x, y) }) {
			return "harness " + x
		}
	}
	for _, x := range a.ModelPrefixes {
		xl := strings.ToLower(x)
		for _, y := range b.ModelPrefixes {
			yl := strings.ToLower(y)
			if xl != "" && yl != "" && (strings.HasPrefix(xl, yl) || strings.HasPrefix(yl, xl)) {
				return "model prefix " + y
			}
		}
	}
	return ""
}

func (r *Registry) logger() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}
