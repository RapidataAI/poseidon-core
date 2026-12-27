package extpoints

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// NamedLister is the session lister and the module that registered it.
type NamedLister struct {
	Module string
	Lister moduleapi.SessionLister
}

// NamedOverlay is a session overlay and the module that registered it.
type NamedOverlay struct {
	Module  string
	Overlay moduleapi.SessionOverlay
}

// NamedRestarts is a module's restart reasons and the module that registered them.
type NamedRestarts struct {
	Module  string
	Reasons moduleapi.RestartReasons
}

// NamedLogins is a module's login reader and the module that registered it.
type NamedLogins struct {
	Module string
	Read   moduleapi.SessionLogins
}

// ActionRoute is how POST /api/sessions/{id}/<verb> is served. Handle is nil when the
// verb's module registered nothing (it is off); Off is its stub code, "" when it runs.
type ActionRoute struct {
	Module string
	Handle moduleapi.SessionAction
	Off    string
	// Ungated actions skip the session's access gate.
	Ungated bool
}

// Contribution is everything one module registers on the session point, committed at
// once or not at all.
type Contribution struct {
	Lister   moduleapi.SessionLister
	Overlays []moduleapi.SessionOverlay
	Actions  map[string]moduleapi.SessionAction
	// Ungated are the actions served past the session's access gate.
	Ungated     map[string]bool
	Annotations []string
	Restarts    []moduleapi.RestartReasons
	Logins      []moduleapi.SessionLogins
	// Declared are the module's Paths.SessionActions; every action must be one.
	Declared []string
}

// Sessions is the session list's registry: one lister, overlays, actions by verb, and
// the Vessel annotation keys each module owns.
type Sessions struct {
	gate
	coreKeys  map[string]bool
	coreVerbs map[string]bool
	lister    *NamedLister
	overlays  []NamedOverlay
	keys      map[string]string // overlay key -> module
	actions   map[string]NamedAction
	declared  map[string]string // verb -> module
	owned     map[string]string // annotation key -> module
	restarts  []NamedRestarts
	logins    []NamedLogins
}

// NamedAction is an action and the module that registered it.
type NamedAction struct {
	Module  string
	Handle  moduleapi.SessionAction
	Ungated bool
}

var overlayKey = regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)

var coreAnnotations = map[string]bool{
	"poseidon.codes/chat-space":                true,
	"poseidon.codes/chat-thread":               true,
	"poseidon.codes/chat-source":               true,
	"poseidon.codes/chat-key":                  true,
	"poseidon.codes/pin-platform":              true,
	"poseidon.codes/platform-repinned":         true,
	"poseidon.codes/credential-changed-at":     true,
	"poseidon.codes/needs-owner-credential":    true,
	"poseidon.codes/startup":                   true,
	"poseidon.codes/traceparent":               true,
	"poseidon.codes/startup-trace":             true,
	"poseidon.codes/evict-resume-count":        true,
	"poseidon.codes/evict-resume-window-start": true,
	"poseidon.codes/blocked-dismissed":         true,
	"poseidon.codes/question-dismissed":        true,
	"poseidon.codes/spec-hash":                 true,
	"poseidon.codes/user-email":                true,
	"poseidon.codes/env-meta":                  true,
}

var coreAnnotationPrefixes = []string{
	"poseidon.codes/chat-session-",
	"poseidon.codes/chat-fork-",
	"poseidon.codes/chat-rewind-",
	"poseidon.codes/draft-pr-dismissed-",
	"kubernetes.io/",
	"k8s.io/",
}

func isCoreAnnotation(key string) bool {
	if coreAnnotations[key] {
		return true
	}
	for _, p := range coreAnnotationPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// NewSessions returns an open registry that refuses coreKeys as overlay keys and
// coreVerbs as actions.
func NewSessions(coreKeys, coreVerbs []string) *Sessions {
	s := &Sessions{
		coreKeys: map[string]bool{}, coreVerbs: map[string]bool{},
		keys: map[string]string{}, actions: map[string]NamedAction{},
		declared: map[string]string{}, owned: map[string]string{},
	}
	for _, k := range coreKeys {
		s.coreKeys[k] = true
	}
	for _, v := range coreVerbs {
		s.coreVerbs[v] = true
	}
	return s
}

// Register commits c for module, or nothing when any part collides with core or with
// what another module registered. It panics once the registry is sealed.
func (s *Sessions) Register(module string, c Contribution) error {
	s.mustOpen("session contribution of " + module)
	if err := s.checkDeclared(module, c.Declared); err != nil {
		return err
	}
	if c.Lister != nil && s.lister != nil {
		return errorf(module, "a second session lister (module %s set one)", s.lister.Module)
	}
	keys, err := s.checkOverlays(module, c.Overlays)
	if err != nil {
		return err
	}
	if k, ok := dup(keys); ok {
		return errorf(module, "overlay key %q registered twice", k)
	}
	for verb, h := range c.Actions {
		switch {
		case h == nil:
			return errorf(module, "session action %q has no handler", verb)
		case !slices.Contains(c.Declared, verb):
			return errorf(module, "session action %q is not in its Paths.SessionActions", verb)
		case s.actions[verb].Handle != nil:
			return errorf(module, "session action %q is module %s's", verb, s.actions[verb].Module)
		}
	}
	for _, a := range c.Annotations {
		if a == "" {
			return errorf(module, "an empty annotation key")
		}
		if errs := validation.IsQualifiedName(a); len(errs) > 0 {
			return errorf(module, "annotation %q: invalid Kubernetes annotation key (%s)", a, errs[0])
		}
		if isCoreAnnotation(a) {
			return errorf(module, "annotation %q is a core vessel annotation", a)
		}
		if m := s.owned[a]; m != "" && m != module {
			return errorf(module, "annotation %q is module %s's", a, m)
		}
	}
	if a, ok := dup(c.Annotations); ok {
		return errorf(module, "annotation %q claimed twice", a)
	}
	for _, r := range c.Restarts {
		if r == nil {
			return errorf(module, "nil restart reasons")
		}
	}
	for _, l := range c.Logins {
		if l == nil {
			return errorf(module, "nil session logins")
		}
	}

	for _, v := range c.Declared {
		s.declared[v] = module
	}
	if c.Lister != nil {
		s.lister = &NamedLister{Module: module, Lister: c.Lister}
	}
	for _, o := range c.Overlays {
		s.overlays = append(s.overlays, NamedOverlay{Module: module, Overlay: o})
		for _, k := range o.Keys {
			s.keys[k] = module
		}
	}
	for verb, h := range c.Actions {
		s.actions[verb] = NamedAction{Module: module, Handle: h, Ungated: c.Ungated[verb]}
	}
	for _, a := range c.Annotations {
		s.owned[a] = module
	}
	for _, r := range c.Restarts {
		s.restarts = append(s.restarts, NamedRestarts{Module: module, Reasons: r})
	}
	for _, l := range c.Logins {
		s.logins = append(s.logins, NamedLogins{Module: module, Read: l})
	}
	return nil
}

// Declare records the session actions of a module that registered nothing (disabled,
// or failed before committing), so its verbs answer with its stub.
func (s *Sessions) Declare(module string, verbs []string) error {
	s.mustOpen("session actions of " + module)
	if err := s.checkDeclared(module, verbs); err != nil {
		return err
	}
	for _, v := range verbs {
		s.declared[v] = module
	}
	return nil
}

func (s *Sessions) checkDeclared(module string, verbs []string) error {
	for _, v := range verbs {
		switch {
		case s.coreVerbs[v]:
			return errorf(module, "session action %q is a core verb", v)
		case s.declared[v] != "" && s.declared[v] != module:
			return errorf(module, "session action %q is declared by module %s", v, s.declared[v])
		}
	}
	return nil
}

// Metrics is where overlay, lister and action failures are counted; nil-safe.
func (s *Sessions) Metrics() *obs.GatewayMetrics {
	if s == nil {
		return nil
	}
	return s.metrics
}

// Lister is the running lister, if any.
func (s *Sessions) Lister() (NamedLister, bool) {
	if s == nil || s.lister == nil || s.Off(s.lister.Module) != "" {
		return NamedLister{}, false
	}
	return *s.lister, true
}

// RestartReasons are the running modules' restart reasons, in registration order.
func (s *Sessions) RestartReasons() []NamedRestarts {
	if s == nil {
		return nil
	}
	return live(&s.gate, s.restarts, func(r NamedRestarts) string { return r.Module })
}

// Logins are the running modules' login readers, in registration order.
func (s *Sessions) Logins() []NamedLogins {
	if s == nil {
		return nil
	}
	return live(&s.gate, s.logins, func(l NamedLogins) string { return l.Module })
}

// checkOverlays returns the overlays' keys, or why one cannot join.
func (s *Sessions) checkOverlays(module string, overlays []moduleapi.SessionOverlay) ([]string, error) {
	var keys []string
	for _, o := range overlays {
		if o.Read == nil || len(o.Keys) == 0 {
			return nil, errorf(module, "a session overlay needs keys and a Read")
		}
		if o.Pending && o.ReadSummary == nil {
			return nil, errorf(module, "a Pending session overlay needs a ReadSummary, or summaries lose its needs-you")
		}
		for _, k := range o.Keys {
			switch {
			case !overlayKey.MatchString(k):
				return nil, errorf(module, "overlay key %q: want a camelCase JSON key", k)
			case s.coreKeys[k]:
				return nil, errorf(module, "overlay key %q is a core session field", k)
			case s.keys[k] != "":
				return nil, errorf(module, "overlay key %q is module %s's", k, s.keys[k])
			}
			keys = append(keys, k)
		}
	}
	return keys, nil
}

// Overlays are the running modules' overlays, in registration order.
func (s *Sessions) Overlays() []NamedOverlay {
	if s == nil {
		return nil
	}
	return live(&s.gate, s.overlays, func(o NamedOverlay) string { return o.Module })
}

// Withdraw drops module's lister, overlays, actions, annotations, restart reasons and logins so a failed
// module frees every reservation; declared verbs remain so disabled/failed stubs still answer.
func (s *Sessions) Withdraw(module string) {
	if s == nil {
		return
	}
	if s.lister != nil && s.lister.Module == module {
		s.lister = nil
	}
	s.overlays = slices.DeleteFunc(s.overlays, func(o NamedOverlay) bool { return o.Module == module })
	for k, m := range s.keys {
		if m == module {
			delete(s.keys, k)
		}
	}
	for v, a := range s.actions {
		if a.Module == module {
			delete(s.actions, v)
		}
	}
	for k, m := range s.owned {
		if m == module {
			delete(s.owned, k)
		}
	}
	s.restarts = slices.DeleteFunc(s.restarts, func(r NamedRestarts) bool { return r.Module == module })
	s.logins = slices.DeleteFunc(s.logins, func(l NamedLogins) bool { return l.Module == module })
}

// Action routes verb; ok is false for a verb nobody declared.
func (s *Sessions) Action(verb string) (ActionRoute, bool) {
	if s == nil {
		return ActionRoute{}, false
	}
	if a, ok := s.actions[verb]; ok {
		if off := s.Off(a.Module); off != "" {
			return ActionRoute{Module: a.Module, Off: off}, true
		}
		return ActionRoute{Module: a.Module, Handle: a.Handle, Ungated: a.Ungated}, true
	}
	if m, ok := s.declared[verb]; ok {
		return ActionRoute{Module: m, Off: s.Off(m)}, true
	}
	return ActionRoute{}, false
}

// Owned lists the annotation keys module owns, sorted.
func (s *Sessions) Owned(module string) []string {
	if s == nil {
		return nil
	}
	var out []string
	for k, m := range s.owned {
		if m == module {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// OwnerOf names the module owning annotation key, "" for none.
func (s *Sessions) OwnerOf(key string) string {
	if s == nil {
		return ""
	}
	return s.owned[key]
}

// KeyOwner names the module whose overlay declared key, "" for none.
func (s *Sessions) KeyOwner(key string) string {
	if s == nil {
		return ""
	}
	return s.keys[key]
}
