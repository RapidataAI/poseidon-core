package extpoints

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/sidebarrules"
)

// NamedChatOverlay is a chat-list overlay and the module that registered it.
type NamedChatOverlay struct {
	Module  string
	Overlay moduleapi.ChatOverlay
}

// NamedKeeper is a retention keeper and the module that registered it.
type NamedKeeper struct {
	Module string
	Keep   moduleapi.ChatKeeper
}

// NamedSettled is a settled-prompt line and the module that registered it.
type NamedSettled struct {
	Module string
	Line   moduleapi.SettledLine
}

// NamedImageLink is a Chat image linker and the module that registered it.
type NamedImageLink struct {
	Module string
	Link   moduleapi.ChatImageLink
}

// NamedTurnEnd is a turn-end hook and the module that registered it.
type NamedTurnEnd struct {
	Module string
	Hook   moduleapi.TurnEndHook
}

// ChatRoute is how /api/chats/{id}/<verb> is served for a module verb. Handle is nil when the
// verb's module registered nothing (it is off); Off is its stub code, "" when it runs.
type ChatRoute struct {
	Module string
	Handle moduleapi.ChatHandler
	Off    string
}

// ChatContribution is everything one module registers on the chat point, committed at once
// or not at all.
type ChatContribution struct {
	Overlays []moduleapi.ChatOverlay
	Keepers  []moduleapi.ChatKeeper
	Settled  []moduleapi.SettledLine
	Images   []moduleapi.ChatImageLink
	TurnEnds []moduleapi.TurnEndHook
	Actions  map[string]moduleapi.ChatHandler
	// Declared are the module's Paths.ChatActions; every action must be one.
	Declared []string
}

// Chats is the chat list's registry: overlays, retention keepers, settled lines, turn-end hooks and
// actions by verb.
type Chats struct {
	gate
	coreKeys  map[string]bool
	coreVerbs map[string]bool
	overlays  []NamedChatOverlay
	keys      map[string]string // overlay key -> module
	facts     map[string]string // rule fact -> module
	keepers   []NamedKeeper
	settled   []NamedSettled
	images    []NamedImageLink
	turnEnds  []NamedTurnEnd
	actions   map[string]NamedChatAction
	declared  map[string]string // verb -> module
}

// NamedChatAction is a chat action and the module that registered it.
type NamedChatAction struct {
	Module string
	Handle moduleapi.ChatHandler
}

// NewChats returns an open registry that refuses coreKeys as overlay keys and coreVerbs as actions.
func NewChats(coreKeys, coreVerbs []string) *Chats {
	c := &Chats{
		coreKeys: map[string]bool{}, coreVerbs: map[string]bool{},
		keys: map[string]string{}, facts: map[string]string{}, actions: map[string]NamedChatAction{}, declared: map[string]string{},
	}
	for _, k := range coreKeys {
		c.coreKeys[k] = true
	}
	for _, v := range coreVerbs {
		c.coreVerbs[v] = true
	}
	return c
}

// Register commits contribution for module, or nothing when any part collides with core or
// with what another module registered. It panics once the registry is sealed.
func (c *Chats) Register(module string, contribution ChatContribution) error {
	c.mustOpen("chat contribution of " + module)
	if err := c.checkDeclared(module, contribution.Declared); err != nil {
		return err
	}
	var keys, facts []string
	for _, o := range contribution.Overlays {
		if o.Read == nil || len(o.Keys) == 0 && len(o.Facts) == 0 {
			return errorf(module, "a chat overlay needs a Read and keys or facts")
		}
		names, err := c.checkFacts(module, o.Facts)
		if err != nil {
			return err
		}
		facts = append(facts, names...)
		for _, k := range o.Keys {
			switch {
			case !overlayKey.MatchString(k):
				return errorf(module, "chat overlay key %q: want a camelCase JSON key", k)
			case c.coreKeys[k]:
				return errorf(module, "chat overlay key %q is a core chat field", k)
			case c.keys[k] != "":
				return errorf(module, "chat overlay key %q is module %s's", k, c.keys[k])
			}
			keys = append(keys, k)
		}
	}
	if k, ok := dup(keys); ok {
		return errorf(module, "chat overlay key %q registered twice", k)
	}
	if f, ok := dup(facts); ok {
		return errorf(module, "chat fact %q registered twice", f)
	}
	if slices.ContainsFunc(contribution.Keepers, func(k moduleapi.ChatKeeper) bool { return k == nil }) {
		return errorf(module, "a nil chat keeper")
	}
	if slices.ContainsFunc(contribution.Settled, func(l moduleapi.SettledLine) bool { return l == nil }) {
		return errorf(module, "a nil settled line")
	}
	if slices.ContainsFunc(contribution.Images, func(l moduleapi.ChatImageLink) bool { return l == nil }) {
		return errorf(module, "a nil chat image linker")
	}
	if slices.ContainsFunc(contribution.TurnEnds, func(h moduleapi.TurnEndHook) bool { return h == nil }) {
		return errorf(module, "a nil turn-end hook")
	}
	for verb, h := range contribution.Actions {
		switch {
		case h == nil:
			return errorf(module, "chat action %q has no handler", verb)
		case !slices.Contains(contribution.Declared, verb):
			return errorf(module, "chat action %q is not in its Paths.ChatActions", verb)
		case c.actions[verb].Handle != nil:
			return errorf(module, "chat action %q is module %s's", verb, c.actions[verb].Module)
		}
	}

	for _, v := range contribution.Declared {
		c.declared[v] = module
	}
	for _, o := range contribution.Overlays {
		c.overlays = append(c.overlays, NamedChatOverlay{Module: module, Overlay: o})
		for _, k := range o.Keys {
			c.keys[k] = module
		}
		for _, f := range o.Facts {
			c.facts[f.Name] = module
		}
	}
	for _, k := range contribution.Keepers {
		c.keepers = append(c.keepers, NamedKeeper{Module: module, Keep: k})
	}
	for _, l := range contribution.Settled {
		c.settled = append(c.settled, NamedSettled{Module: module, Line: l})
	}
	for _, l := range contribution.Images {
		c.images = append(c.images, NamedImageLink{Module: module, Link: l})
	}
	for _, h := range contribution.TurnEnds {
		c.turnEnds = append(c.turnEnds, NamedTurnEnd{Module: module, Hook: h})
	}
	for verb, h := range contribution.Actions {
		c.actions[verb] = NamedChatAction{Module: module, Handle: h}
	}
	return nil
}

// Declare records the chat actions of a module that registered nothing (disabled, or failed
// before committing), so its verbs answer with its stub.
func (c *Chats) Declare(module string, verbs []string) error {
	c.mustOpen("chat actions of " + module)
	if err := c.checkDeclared(module, verbs); err != nil {
		return err
	}
	for _, v := range verbs {
		c.declared[v] = module
	}
	return nil
}

// Withdraw removes module's chat overlays, keepers, settled lines, image linkers, turn-end hooks
// and action handlers so a failed module releases its reservations; declared verbs stay for stubs.
func (c *Chats) Withdraw(module string) {
	if c == nil {
		return
	}
	c.overlays = slices.DeleteFunc(c.overlays, func(o NamedChatOverlay) bool { return o.Module == module })
	for k, m := range c.keys {
		if m == module {
			delete(c.keys, k)
		}
	}
	for f, m := range c.facts {
		if m == module {
			delete(c.facts, f)
		}
	}
	c.keepers = slices.DeleteFunc(c.keepers, func(k NamedKeeper) bool { return k.Module == module })
	c.settled = slices.DeleteFunc(c.settled, func(l NamedSettled) bool { return l.Module == module })
	c.images = slices.DeleteFunc(c.images, func(l NamedImageLink) bool { return l.Module == module })
	c.turnEnds = slices.DeleteFunc(c.turnEnds, func(h NamedTurnEnd) bool { return h.Module == module })
	for v, a := range c.actions {
		if a.Module == module {
			delete(c.actions, v)
		}
	}
}

// checkFacts returns the names of facts, or why one of them may not be registered.
func (c *Chats) checkFacts(module string, facts []moduleapi.ChatFact) ([]string, error) {
	names := make([]string, 0, len(facts))
	for _, f := range facts {
		switch {
		case !sidebarrules.ValidFactName(f.Name):
			return nil, errorf(module, "chat fact %q: want lower-case dotted words, e.g. pr.review_mine", f.Name)
		case f.From == nil:
			return nil, errorf(module, "chat fact %q has no From", f.Name)
		case factType(f.Type) == 0:
			return nil, errorf(module, "chat fact %q: unknown type %q", f.Name, f.Type)
		case sidebarrules.CoreFacts()[f.Name] != 0:
			return nil, errorf(module, "chat fact %q is a core fact", f.Name)
		case c.facts[f.Name] != "":
			return nil, errorf(module, "chat fact %q is module %s's", f.Name, c.facts[f.Name])
		}
		names = append(names, f.Name)
	}
	return names, nil
}

func (c *Chats) checkDeclared(module string, verbs []string) error {
	for _, v := range verbs {
		switch {
		case c.coreVerbs[v]:
			return errorf(module, "chat action %q is a core verb", v)
		case c.declared[v] != "" && c.declared[v] != module:
			return errorf(module, "chat action %q is declared by module %s", v, c.declared[v])
		}
	}
	return nil
}

// Metrics is where overlay and keeper failures are counted; nil-safe.
func (c *Chats) Metrics() *obs.GatewayMetrics {
	if c == nil {
		return nil
	}
	return c.metrics
}

// Overlays are the running modules' chat overlays, in registration order.
func (c *Chats) Overlays() []NamedChatOverlay {
	if c == nil {
		return nil
	}
	return live(&c.gate, c.overlays, func(o NamedChatOverlay) string { return o.Module })
}

// Facts are the rule facts the running modules register, with core's, by type.
func (c *Chats) Facts() sidebarrules.Facts {
	out := maps.Clone(sidebarrules.CoreFacts())
	for _, o := range c.Overlays() {
		for _, f := range o.Overlay.Facts {
			out[f.Name] = factType(f.Type)
		}
	}
	return out
}

// SidebarLayers are the running modules' sidebar rules, in registration order.
func (c *Chats) SidebarLayers() []sidebarrules.Layer {
	var out []sidebarrules.Layer
	for _, o := range c.Overlays() {
		if r := o.Overlay.Sidebar; r.Src != "" {
			out = append(out, sidebarrules.Layer{Name: o.Module, Src: r.Src, Module: true, Ahead: r.Ahead, Behind: r.Behind})
		}
	}
	return out
}

// factType is t as the rules engine types it; 0 for a type it does not know.
func factType(t moduleapi.FactType) sidebarrules.FactType {
	return map[moduleapi.FactType]sidebarrules.FactType{
		moduleapi.FactBool: sidebarrules.TBool, moduleapi.FactText: sidebarrules.TText,
		moduleapi.FactTextSet: sidebarrules.TTextSet, moduleapi.FactTime: sidebarrules.TTime, moduleapi.FactInt: sidebarrules.TInt,
	}[t]
}

// Keepers are the running modules' retention keepers, in registration order.
func (c *Chats) Keepers() []NamedKeeper {
	if c == nil {
		return nil
	}
	return live(&c.gate, c.keepers, func(k NamedKeeper) string { return k.Module })
}

// SettledLines are the running modules' lines for to's settled prompt, in registration order; a
// line that panics is logged and left out.
func (c *Chats) SettledLines(ctx context.Context, to moduleapi.ChatRef) []string {
	if c == nil {
		return nil
	}
	var lines []string
	for _, s := range live(&c.gate, c.settled, func(s NamedSettled) string { return s.Module }) {
		if l := strings.TrimSpace(settledLine(ctx, s, to)); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func settledLine(ctx context.Context, s NamedSettled, to moduleapi.ChatRef) (line string) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "chats: a settled line panicked", "module", s.Module, "panic", r)
			line = ""
		}
	}()
	return s.Line(ctx, to)
}

// ImageLink is the public URL the first running module links ref to for owner; a linker that
// panics is logged and skipped.
func (c *Chats) ImageLink(ctx context.Context, owner, ref string) (string, bool) {
	if c == nil {
		return "", false
	}
	for _, l := range live(&c.gate, c.images, func(l NamedImageLink) string { return l.Module }) {
		if link, ok := imageLink(ctx, l, owner, ref); ok {
			return link, true
		}
	}
	return "", false
}

func imageLink(ctx context.Context, l NamedImageLink, owner, ref string) (link string, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "chats: an image linker panicked", "module", l.Module, "panic", r)
			link, ok = "", false
		}
	}()
	return l.Link(ctx, owner, ref)
}

// TurnEnds are the running modules' turn-end hooks, in registration order.
func (c *Chats) TurnEnds() []NamedTurnEnd {
	if c == nil {
		return nil
	}
	return live(&c.gate, c.turnEnds, func(t NamedTurnEnd) string { return t.Module })
}

// Action routes verb; ok is false for a verb nobody declared.
func (c *Chats) Action(verb string) (ChatRoute, bool) {
	if c == nil {
		return ChatRoute{}, false
	}
	if a, ok := c.actions[verb]; ok {
		off := c.Off(a.Module)
		h := a.Handle
		if off != "" {
			h = nil
		}
		return ChatRoute{Module: a.Module, Handle: h, Off: off}, true
	}
	if m, ok := c.declared[verb]; ok {
		return ChatRoute{Module: m, Off: c.Off(m)}, true
	}
	return ChatRoute{}, false
}
