package modhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// SessionCore is core's session list and card: what moduleapi.SessionPoint serves beyond
// registration. web.CoreSessions implements it.
type SessionCore interface {
	Live(ctx context.Context) ([]moduleapi.LiveVessel, error)
	Cards(ctx context.Context, module string, v moduleapi.Viewer, refs []moduleapi.CardRef, o moduleapi.CardOptions) ([]moduleapi.SessionCard, error)
	Card(ctx context.Context, v moduleapi.Viewer, vessel string) (json.RawMessage, error)
	SetAnnotation(ctx context.Context, v moduleapi.Viewer, vessel, key string, value *string) (json.RawMessage, error)
	Delete(ctx context.Context, v moduleapi.Viewer, vessel string) error
}

// workContrib is what one module registered on Features() and Sessions(); core's
// registries get it only once its Provision returned nil.
type workContrib struct {
	hooks    []moduleapi.WorkHook
	checks   []moduleapi.ConversationCheck
	texts    []moduleapi.CardTexts
	changes  []moduleapi.WorkChangeHook
	lineages []moduleapi.Lineages
	session  extpoints.Contribution
	chats    extpoints.ChatContribution
	creds    []moduleapi.CredentialsOverlay
}

func (mh *moduleHost) mustProvision(what string) {
	if mh.m.sealed {
		panic("modhost: module " + mh.m.man.ID + " registered " + what + " outside Provision")
	}
}

func (mh *moduleHost) Work() moduleapi.WorkPoint {
	mh.useSeam(moduleapi.SeamWork)
	core := mh.h.svc.Work
	if core == nil {
		core = noWork{}
	}
	return moduleWork{inner: core, mh: mh}
}

type moduleWork struct {
	inner moduleapi.WorkPoint
	mh    *moduleHost
}

func (f moduleWork) Track(ctx context.Context, vessel string) (string, error) {
	return f.inner.Track(ctxutil.WithoutValues(ctx), vessel)
}

func (f moduleWork) SetState(ctx context.Context, vessel, state string, derived bool) error {
	return f.inner.SetState(ctxutil.WithoutValues(ctx), vessel, state, derived)
}

func (f moduleWork) Start(ctx context.Context, v moduleapi.Viewer, in moduleapi.StartInput) (json.RawMessage, error) {
	return f.inner.Start(ctxutil.WithoutValues(ctx), v, in)
}

func (f moduleWork) OnTracked(h moduleapi.WorkHook) {
	f.mh.mustProvision("a work hook")
	if h == nil {
		panic("modhost: module " + f.mh.m.man.ID + " registered a nil work hook")
	}
	f.mh.m.work.hooks = append(f.mh.m.work.hooks, h)
}

func (f moduleWork) MarkConversations(c moduleapi.ConversationCheck) {
	f.mh.mustProvision("a conversation check")
	if c == nil {
		panic("modhost: module " + f.mh.m.man.ID + " registered a nil conversation check")
	}
	f.mh.m.work.checks = append(f.mh.m.work.checks, c)
}

func (f moduleWork) ShowCardText(t moduleapi.CardTexts) {
	f.mh.mustProvision("card texts")
	if t == nil {
		panic("modhost: module " + f.mh.m.man.ID + " registered nil card texts")
	}
	f.mh.m.work.texts = append(f.mh.m.work.texts, t)
}

func (f moduleWork) OnStateChanged(h moduleapi.WorkChangeHook) {
	f.mh.mustProvision("a work-state hook")
	if h == nil {
		panic("modhost: module " + f.mh.m.man.ID + " registered a nil work-state hook")
	}
	f.mh.m.work.changes = append(f.mh.m.work.changes, h)
}

func (f moduleWork) ShowLineage(l moduleapi.Lineages) {
	f.mh.mustProvision("lineages")
	if l == nil {
		panic("modhost: module " + f.mh.m.man.ID + " registered nil lineages")
	}
	f.mh.m.work.lineages = append(f.mh.m.work.lineages, l)
}

func (mh *moduleHost) Sessions() moduleapi.SessionPoint { return moduleSessions{mh} }

type moduleSessions struct{ mh *moduleHost }

func (s moduleSessions) SetLister(l moduleapi.SessionLister) {
	s.mh.mustProvision("a session lister")
	if l == nil || s.mh.m.work.session.Lister != nil {
		panic("modhost: module " + s.mh.m.man.ID + " set a nil or second session lister")
	}
	s.mh.m.work.session.Lister = l
}

func (s moduleSessions) Overlay(o moduleapi.SessionOverlay) {
	s.mh.mustProvision("a session overlay")
	s.mh.m.work.session.Overlays = append(s.mh.m.work.session.Overlays, o)
}

func (s moduleSessions) Action(verb string, h moduleapi.SessionAction, opts ...moduleapi.SessionActionOption) {
	s.mh.mustProvision("session action " + verb)
	m := s.mh.m
	switch {
	case h == nil:
		panic("modhost: module " + m.man.ID + " registered session action " + verb + " without a handler")
	case !slices.Contains(m.man.Paths.SessionActions, verb):
		panic(fmt.Sprintf("modhost: module %s: session action %q is not in its Paths.SessionActions %v", m.man.ID, verb, m.man.Paths.SessionActions))
	case m.work.session.Actions[verb] != nil:
		panic("modhost: module " + m.man.ID + " registered session action " + verb + " twice")
	}
	if m.work.session.Actions == nil {
		m.work.session.Actions = map[string]moduleapi.SessionAction{}
	}
	m.work.session.Actions[verb] = h
	var o moduleapi.SessionActionOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.Ungated {
		if m.work.session.Ungated == nil {
			m.work.session.Ungated = map[string]bool{}
		}
		m.work.session.Ungated[verb] = true
	}
}

func (s moduleSessions) OwnAnnotation(key string) {
	s.mh.mustProvision("annotation " + key)
	s.mh.m.work.session.Annotations = append(s.mh.m.work.session.Annotations, key)
}

func (s moduleSessions) RestartReasons(r moduleapi.RestartReasons) {
	s.mh.mustProvision("restart reasons")
	if r == nil {
		panic("modhost: module " + s.mh.m.man.ID + " registered nil restart reasons")
	}
	s.mh.m.work.session.Restarts = append(s.mh.m.work.session.Restarts, r)
}

func (s moduleSessions) Logins(l moduleapi.SessionLogins) {
	s.mh.mustProvision("session logins")
	if l == nil {
		panic("modhost: module " + s.mh.m.man.ID + " registered nil session logins")
	}
	s.mh.m.work.session.Logins = append(s.mh.m.work.session.Logins, l)
}

func (s moduleSessions) core() SessionCore {
	if c := s.mh.h.svc.Sessions; c != nil {
		return c
	}
	return noSessions{}
}

// Live lists the live vessels, each annotation narrowed to the keys this module owns.
func (s moduleSessions) Live(ctx context.Context) ([]moduleapi.LiveVessel, error) {
	live, err := s.core().Live(ctxutil.WithoutValues(ctx))
	if err != nil {
		return nil, err
	}
	owned := s.mh.h.svc.SessionPoints.Owned(s.mh.m.man.ID)
	for i := range live {
		all := live[i].Annotations
		live[i].Annotations = nil
		for _, k := range owned {
			if v, ok := all[k]; ok {
				if live[i].Annotations == nil {
					live[i].Annotations = map[string]string{}
				}
				live[i].Annotations[k] = v
			}
		}
	}
	return live, nil
}

func (s moduleSessions) Cards(ctx context.Context, v moduleapi.Viewer, refs []moduleapi.CardRef, o moduleapi.CardOptions) ([]moduleapi.SessionCard, error) {
	return s.core().Cards(ctxutil.WithoutValues(ctx), s.mh.m.man.ID, v, refs, o)
}

func (s moduleSessions) Card(ctx context.Context, v moduleapi.Viewer, vessel string) (json.RawMessage, error) {
	return s.core().Card(ctxutil.WithoutValues(ctx), v, vessel)
}

func (s moduleSessions) SetAnnotation(ctx context.Context, v moduleapi.Viewer, vessel, key string, value *string) (json.RawMessage, error) {
	if owner := s.mh.h.svc.SessionPoints.OwnerOf(key); owner != s.mh.m.man.ID {
		return nil, fmt.Errorf("modhost: module %s does not own annotation %q", s.mh.m.man.ID, key)
	}
	return s.core().SetAnnotation(ctxutil.WithoutValues(ctx), v, vessel, key, value)
}

func (s moduleSessions) Delete(ctx context.Context, v moduleapi.Viewer, vessel string) error {
	return s.core().Delete(ctxutil.WithoutValues(ctx), v, vessel)
}

// commitWork hands m's feature hooks and session contribution to core's registries; a
// session contribution that collides with core or another module fails m whole.
func (h *Host) commitWork(m *module) error {
	c := m.work.session
	c.Declared = m.man.Paths.SessionActions
	if err := h.svc.SessionPoints.Register(m.man.ID, c); err != nil {
		return err
	}
	chats := m.work.chats
	chats.Declared = m.man.Paths.ChatActions
	if err := h.svc.ChatPoints.Register(m.man.ID, chats); err != nil {
		return err
	}
	if err := h.svc.CredentialPoints.Register(m.man.ID, m.work.creds); err != nil {
		return err
	}
	for _, hook := range m.work.hooks {
		h.svc.WorkHooks.Add(m.man.ID, hook)
	}
	for _, check := range m.work.checks {
		h.svc.WorkHooks.AddConversationCheck(m.man.ID, check)
	}
	for _, t := range m.work.texts {
		h.svc.WorkHooks.AddCardTexts(m.man.ID, t)
	}
	for _, c := range m.work.changes {
		h.svc.WorkHooks.AddChangeHook(m.man.ID, c)
	}
	for _, l := range m.work.lineages {
		h.svc.WorkHooks.AddLineages(m.man.ID, l)
	}
	return nil
}

// sealWork declares the session and chat actions of every module that registered none (off, or
// failed before committing), so they answer its stub, and seals the registries.
func (h *Host) sealWork() {
	for _, m := range h.order {
		if m.status() == StatusOK || len(m.man.Paths.SessionActions) == 0 {
			continue
		}
		if err := h.svc.SessionPoints.Declare(m.man.ID, m.man.Paths.SessionActions); err != nil {
			h.cfg.Log.Error("modules: leaving a module's session actions unanswered", "module", m.man.ID, "error", err)
		}
	}
	for _, m := range h.order {
		if m.status() == StatusOK || len(m.man.Paths.ChatActions) == 0 {
			continue
		}
		if err := h.svc.ChatPoints.Declare(m.man.ID, m.man.Paths.ChatActions); err != nil {
			h.cfg.Log.Error("modules: leaving a module's chat actions unanswered", "module", m.man.ID, "error", err)
		}
	}
	h.svc.WorkHooks.SetState(h.workState)
	h.svc.SessionPoints.SetState(h.workState)
	h.svc.ChatPoints.SetState(h.workState)
	h.svc.CredentialPoints.SetState(h.workState)
	h.svc.Channels.SetState(h.workState)
	h.svc.WorkHooks.Seal()
	h.svc.SessionPoints.Seal()
	h.svc.ChatPoints.Seal()
	h.svc.CredentialPoints.Seal()
	h.svc.Channels.Seal()
}

// workState is a module's state for core's registries; core's own names are live.
func (h *Host) workState(id string) string {
	m := h.byID[id]
	if m == nil {
		return ""
	}
	switch m.status() {
	case StatusDisabled:
		return extpoints.CodeDisabled
	case StatusFailed:
		return extpoints.CodeUnavailable
	}
	return ""
}

// errNoWork is every work or session call on a host main gave no service (tests only).
var errNoWork = errors.New("modhost: no work or session service configured")

type noWork struct{}

func (noWork) OnTracked(moduleapi.WorkHook)                         {}
func (noWork) MarkConversations(moduleapi.ConversationCheck)        {}
func (noWork) ShowCardText(moduleapi.CardTexts)                     {}
func (noWork) OnStateChanged(moduleapi.WorkChangeHook)              {}
func (noWork) ShowLineage(moduleapi.Lineages)                       {}
func (noWork) Track(context.Context, string) (string, error)        { return "", errNoWork }
func (noWork) SetState(context.Context, string, string, bool) error { return errNoWork }
func (noWork) Start(context.Context, moduleapi.Viewer, moduleapi.StartInput) (json.RawMessage, error) {
	return nil, errNoWork
}

type noSessions struct{}

func (noSessions) Live(context.Context) ([]moduleapi.LiveVessel, error) { return nil, errNoWork }
func (noSessions) Cards(context.Context, string, moduleapi.Viewer, []moduleapi.CardRef, moduleapi.CardOptions) ([]moduleapi.SessionCard, error) {
	return nil, errNoWork
}

func (noSessions) Card(context.Context, moduleapi.Viewer, string) (json.RawMessage, error) {
	return nil, errNoWork
}

func (noSessions) SetAnnotation(context.Context, moduleapi.Viewer, string, string, *string) (json.RawMessage, error) {
	return nil, errNoWork
}

func (noSessions) Delete(context.Context, moduleapi.Viewer, string) error { return errNoWork }
