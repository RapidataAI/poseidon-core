// Package extpoints holds the registries core reads and modules write during Provision;
// registration stops at Seal, so request-time reads take no lock.
package extpoints

import (
	"fmt"
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// The codes a switched-off module's contributions answer with, as its route stubs do.
const (
	CodeDisabled    = "module_disabled"
	CodeUnavailable = "module_unavailable"
)

// State reports why a module's contributions are off: "" while they run, else
// CodeDisabled or CodeUnavailable. Core's own contributions name no module it knows.
type State func(module string) string

type gate struct {
	state   State
	sealed  bool
	metrics *obs.GatewayMetrics
}

// SetState installs the module states consulted at every read; nil means all run.
func (g *gate) SetState(s State) { g.state = s }

// SetMetrics records hook, overlay, lister and action failures on m.
func (g *gate) SetMetrics(m *obs.GatewayMetrics) { g.metrics = m }

// Seal ends registration: every later one panics.
func (g *gate) Seal() { g.sealed = true }

// Off is module's state: "" while its contributions run.
func (g *gate) Off(module string) string {
	if g == nil || g.state == nil {
		return ""
	}
	return g.state(module)
}

func (g *gate) mustOpen(what string) {
	if g.sealed {
		panic("extpoints: " + what + " registered after the registries were sealed")
	}
}

// NamedHook is a feature hook and the module that registered it.
type NamedHook struct {
	Module string
	Hook   moduleapi.WorkHook
}

// NamedCheck is a conversation check and the module that registered it.
type NamedCheck struct {
	Module string
	Check  moduleapi.ConversationCheck
}

// NamedCardTexts is a card-text source and the module that registered it.
type NamedCardTexts struct {
	Module string
	Texts  moduleapi.CardTexts
}

// NamedChangeHook is a work-state change hook and the module that registered it.
type NamedChangeHook struct {
	Module string
	Hook   moduleapi.WorkChangeHook
}

// NamedLineages is a lineage source and the module that registered it.
type NamedLineages struct {
	Module   string
	Lineages moduleapi.Lineages
}

// WorkHooks are the hooks and conversation checks core's feature writes run, and the
// sources of card text and lineage its session renders read.
type WorkHooks struct {
	gate
	hooks    []NamedHook
	checks   []NamedCheck
	texts    []NamedCardTexts
	changes  []NamedChangeHook
	lineages []NamedLineages
}

// NewWorkHooks returns an empty, open registry.
func NewWorkHooks() *WorkHooks { return &WorkHooks{} }

// Add registers h for module; hooks run in registration order.
func (f *WorkHooks) Add(module string, h moduleapi.WorkHook) {
	f.mustOpen("feature hook of " + module)
	if h == nil {
		panic("extpoints: nil feature hook from " + module)
	}
	f.hooks = append(f.hooks, NamedHook{Module: module, Hook: h})
}

// AddConversationCheck registers c for module.
func (f *WorkHooks) AddConversationCheck(module string, c moduleapi.ConversationCheck) {
	f.mustOpen("conversation check of " + module)
	if c == nil {
		panic("extpoints: nil conversation check from " + module)
	}
	f.checks = append(f.checks, NamedCheck{Module: module, Check: c})
}

// AddCardTexts registers t for module.
func (f *WorkHooks) AddCardTexts(module string, t moduleapi.CardTexts) {
	f.mustOpen("card texts of " + module)
	if t == nil {
		panic("extpoints: nil card texts from " + module)
	}
	f.texts = append(f.texts, NamedCardTexts{Module: module, Texts: t})
}

// AddChangeHook registers h for module; hooks run in registration order.
func (f *WorkHooks) AddChangeHook(module string, h moduleapi.WorkChangeHook) {
	f.mustOpen("work-state hook of " + module)
	if h == nil {
		panic("extpoints: nil work-state hook from " + module)
	}
	f.changes = append(f.changes, NamedChangeHook{Module: module, Hook: h})
}

// AddLineages registers l for module.
func (f *WorkHooks) AddLineages(module string, l moduleapi.Lineages) {
	f.mustOpen("lineages of " + module)
	if l == nil {
		panic("extpoints: nil lineages from " + module)
	}
	f.lineages = append(f.lineages, NamedLineages{Module: module, Lineages: l})
}

// Withdraw removes every hook, check, text, change hook and lineage registered by module.
func (f *WorkHooks) Withdraw(module string) {
	if f == nil {
		return
	}
	f.hooks = slices.DeleteFunc(f.hooks, func(h NamedHook) bool { return h.Module == module })
	f.checks = slices.DeleteFunc(f.checks, func(c NamedCheck) bool { return c.Module == module })
	f.texts = slices.DeleteFunc(f.texts, func(t NamedCardTexts) bool { return t.Module == module })
	f.changes = slices.DeleteFunc(f.changes, func(h NamedChangeHook) bool { return h.Module == module })
	f.lineages = slices.DeleteFunc(f.lineages, func(l NamedLineages) bool { return l.Module == module })
}

// ChangeHooks are the running modules' work-state hooks, in registration order; nil-safe.
func (f *WorkHooks) ChangeHooks() []NamedChangeHook {
	if f == nil {
		return nil
	}
	return live(&f.gate, f.changes, func(h NamedChangeHook) string { return h.Module })
}

// Lineages are the running modules' lineage sources, in registration order; nil-safe.
func (f *WorkHooks) Lineages() []NamedLineages {
	if f == nil {
		return nil
	}
	return live(&f.gate, f.lineages, func(l NamedLineages) string { return l.Module })
}

// CardTexts are the running modules' card-text sources, in registration order; nil-safe.
func (f *WorkHooks) CardTexts() []NamedCardTexts {
	if f == nil {
		return nil
	}
	return live(&f.gate, f.texts, func(t NamedCardTexts) string { return t.Module })
}

// Metrics is where hook failures are counted; nil-safe.
func (f *WorkHooks) Metrics() *obs.GatewayMetrics {
	if f == nil {
		return nil
	}
	return f.metrics
}

// Hooks are the running modules' hooks, in registration order; nil-safe.
func (f *WorkHooks) Hooks() []NamedHook {
	if f == nil {
		return nil
	}
	return live(&f.gate, f.hooks, func(h NamedHook) string { return h.Module })
}

// ConversationChecks are the running modules' checks, in registration order; nil-safe.
func (f *WorkHooks) ConversationChecks() []NamedCheck {
	if f == nil {
		return nil
	}
	return live(&f.gate, f.checks, func(c NamedCheck) string { return c.Module })
}

func live[T any](g *gate, all []T, module func(T) string) []T {
	out := make([]T, 0, len(all))
	for _, x := range all {
		if g.Off(module(x)) == "" {
			out = append(out, x)
		}
	}
	return out
}

// errorf keeps registration errors uniform.
func errorf(module, format string, args ...any) error {
	return fmt.Errorf("module %s: "+format, append([]any{module}, args...)...)
}

func dup[T comparable](xs []T) (T, bool) {
	for i, x := range xs {
		if slices.Contains(xs[:i], x) {
			return x, true
		}
	}
	var zero T
	return zero, false
}
