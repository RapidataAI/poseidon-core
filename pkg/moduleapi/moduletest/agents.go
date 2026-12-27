package moduletest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Agents implements moduleapi.Host: it records the keys hooks the module registers.
func (h *Host) Agents() moduleapi.AgentPoint { return agentPoint{h} }

type agentPoint struct{ h *Host }

func (a agentPoint) Keys(fn moduleapi.AgentKeys) {
	h := a.h
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.sealed:
		panic("moduletest: module " + h.manifest.ID + " registered agent keys outside Provision")
	case h.manifest.Agents.IsZero():
		panic("moduletest: module " + h.manifest.ID + " registered agent keys without declaring Manifest.Agents")
	case fn == nil:
		panic("moduletest: module " + h.manifest.ID + " registered nil agent keys")
	}
	h.agentKeys = append(h.agentKeys, fn)
}

func (a agentPoint) Mounts(fn moduleapi.AgentMounts) {
	h := a.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sealed || h.manifest.Agents.IsZero() || fn == nil {
		panic("moduletest: module " + h.manifest.ID + " registered agent mounts outside Provision or without Manifest.Agents")
	}
	h.agentMounts = append(h.agentMounts, fn)
}

func (a agentPoint) Reports(fn moduleapi.AgentReports) {
	h := a.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sealed || h.manifest.Agents.IsZero() || fn == nil {
		panic("moduletest: module " + h.manifest.ID + " registered agent reports outside Provision or without Manifest.Agents")
	}
	h.agentReports = append(h.agentReports, fn)
}

// AgentMount is what the module's mounts hooks take from keys for req, as core asks them, Own set
// from the manifest; the first refusal wins.
func (h *Host) AgentMount(ctx context.Context, req moduleapi.AgentMountRequest, keys map[string][]byte) (map[string]string, *moduleapi.SpawnError) {
	h.mu.Lock()
	hooks := slices.Clone(h.agentMounts)
	h.mu.Unlock()
	req.Own = h.manifest.Agents.Names(req.Sel)
	out := map[string]string{}
	for _, fn := range hooks {
		env, refuse := fn(ctx, req, keys)
		if refuse != nil {
			return nil, refuse
		}
		maps.Copy(out, env)
	}
	return out, nil
}

// AgentReport hands rep to the module's reports hooks, as core does for a vessel on its harness, and
// returns the first usage limit one named.
func (h *Host) AgentReport(ctx context.Context, rep moduleapi.AgentReport) *moduleapi.UsageLimit {
	h.mu.Lock()
	hooks := slices.Clone(h.agentReports)
	h.mu.Unlock()
	var out *moduleapi.UsageLimit
	for _, fn := range hooks {
		if l := fn(ctx, rep); out == nil {
			out = l
		}
	}
	return out
}

// Check serves the built-in harnesses and the module's own declared ones; any other harness is
// refused as core refuses an id no module declares.
func (a agentPoint) Check(sel moduleapi.AgentSelection) *moduleapi.SpawnError {
	if _, ok := a.Harness(sel.Harness); ok || slices.Contains(a.h.manifest.Agents.Harnesses, sel.Harness) {
		return nil
	}
	return &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: "invalid_harness",
		Message: fmt.Sprintf("harness %q is not available on this gateway", sel.Harness)}
}

// Harness answers from the module's own descriptors, else core's built-in ones.
func (a agentPoint) Harness(id string) (moduleapi.Harness, bool) {
	for _, h := range a.harnesses() {
		if h.ID == id {
			return h, true
		}
	}
	return moduleapi.Harness{ID: id}, false
}

// TranscriptStores lists every descriptor's, as core does.
func (a agentPoint) TranscriptStores() []string {
	var out []string
	for _, h := range a.harnesses() {
		for _, s := range h.TranscriptStores {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// WithHarness describes h as another compiled-in module would, for Agents().Harness.
func WithHarness(h moduleapi.Harness) Option {
	return func(host *Host) { host.otherHarnesses = append(host.otherHarnesses, h) }
}

func (a agentPoint) harnesses() []moduleapi.Harness {
	return slices.Concat(a.h.manifest.Harnesses, a.h.otherHarnesses)
}

// Send answers with the host's KeySend, or ErrNoCredentials when it has none.
func (a agentPoint) Send(_ context.Context, kind, _ string, req *http.Request) (*http.Response, error) {
	if a.h.KeySend == nil {
		return nil, moduleapi.ErrNoCredentials
	}
	return a.h.KeySend(kind, req)
}

// AgentKeys is what core asks the module for a vessel on sel through via: nothing unless sel
// names one of its declared ids, else its hooks' keys, one per kind.
func (h *Host) AgentKeys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	h.mu.Lock()
	hooks := slices.Clone(h.agentKeys)
	h.mu.Unlock()
	if !h.manifest.Agents.Names(sel) {
		return nil
	}
	var out []moduleapi.AgentKey
	for _, fn := range hooks {
		for _, k := range fn(sel, via) {
			if k.Kind != "" && !slices.ContainsFunc(out, func(o moduleapi.AgentKey) bool { return o.Kind == k.Kind }) {
				out = append(out, k)
			}
		}
	}
	return out
}
