package moduletest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// WithWork replaces the default *Work fake behind Host.Work(); the host still records
// OnTracked and MarkConversations itself.
func WithWork(w moduleapi.WorkPoint) Option { return func(h *Host) { h.workPoint = w } }

// WithSessions replaces the default *Sessions fake behind Host.Sessions(); the host
// still records the lister, overlays, actions and owned annotations itself.
func WithSessions(s moduleapi.SessionPoint) Option { return func(h *Host) { h.sessions = s } }

// workRecorder is what a module registered on Work() and Sessions().
type workRecorder struct {
	hooks       []moduleapi.WorkHook
	checks      []moduleapi.ConversationCheck
	changes     []moduleapi.WorkChangeHook
	lineages    []moduleapi.Lineages
	lister      moduleapi.SessionLister
	overlays    []moduleapi.SessionOverlay
	actions     map[string]moduleapi.SessionAction
	ungated     map[string]bool
	annotations []string
	restarts    []moduleapi.RestartReasons
	logins      []moduleapi.SessionLogins
}

// Work implements moduleapi.Host.
func (h *Host) Work() moduleapi.WorkPoint {
	h.useSeam(moduleapi.SeamWork)
	return hostWork{WorkPoint: h.workPoint, h: h}
}

// Sessions implements moduleapi.Host.
func (h *Host) Sessions() moduleapi.SessionPoint {
	return hostSessions{SessionPoint: h.sessions, h: h}
}

// WorkHooks returns the hooks the module registered, in order.
func (h *Host) WorkHooks() []moduleapi.WorkHook {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.hooks)
}

// ConversationChecks returns the conversation checks the module registered.
func (h *Host) ConversationChecks() []moduleapi.ConversationCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.checks)
}

// RunWorkHooks runs the module's hooks for ev in tx, as core does when it tracks a vessel,
// and returns the first error (core would log it and go on).
func (h *Host) RunWorkHooks(ctx context.Context, tx pgx.Tx, ev moduleapi.WorkEvent) error {
	for _, hook := range h.WorkHooks() {
		if err := hook(ctx, tx, ev); err != nil {
			return err
		}
	}
	return nil
}

// RunChangeHooks runs the module's work-state hooks for c, as core does after a change.
func (h *Host) RunChangeHooks(ctx context.Context, c moduleapi.WorkChange) {
	h.mu.Lock()
	hooks := slices.Clone(h.work.changes)
	h.mu.Unlock()
	for _, hook := range hooks {
		hook(ctx, c)
	}
}

// Lineages returns the lineage sources the module registered, in order.
func (h *Host) Lineages() []moduleapi.Lineages {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.lineages)
}

// SessionLister returns the lister the module set, nil when none.
func (h *Host) SessionLister() moduleapi.SessionLister {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.work.lister
}

// SessionOverlays returns the overlays the module registered, in order.
func (h *Host) SessionOverlays() []moduleapi.SessionOverlay {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.overlays)
}

// RestartReasons returns the restart reasons the module registered, in order.
func (h *Host) RestartReasons() []moduleapi.RestartReasons {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.restarts)
}

// SessionLogins returns the login readers the module registered, in order.
func (h *Host) SessionLogins() []moduleapi.SessionLogins {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.logins)
}

// OwnedAnnotations returns the Vessel annotation keys the module claimed.
func (h *Host) OwnedAnnotations() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.work.annotations)
}

// SessionAction returns the module's handler for verb, nil when it registered none.
func (h *Host) SessionAction(verb string) moduleapi.SessionAction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.work.actions[verb]
}

// DoAction serves POST /api/sessions/{vessel}/{verb} as v the way core dispatches it, to a
// caller who may change the session.
func (h *Host) DoAction(v *moduleapi.Viewer, verb, vessel, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.doAction(v, verb, vessel, body, true)
}

// DoUngatedAction serves an ungated action as DoAction does, to a caller who may change the
// session only when canWrite.
func (h *Host) DoUngatedAction(v *moduleapi.Viewer, verb, vessel, body string, canWrite bool) *httptest.ResponseRecorder {
	h.t.Helper()
	h.mu.Lock()
	ungated := h.work.ungated[verb]
	h.mu.Unlock()
	if !ungated {
		h.t.Fatalf("session action %q is not ungated", verb)
	}
	return h.doAction(v, verb, vessel, body, canWrite)
}

func (h *Host) doAction(v *moduleapi.Viewer, verb, vessel, body string, canWrite bool) *httptest.ResponseRecorder {
	h.t.Helper()
	action := h.SessionAction(verb)
	if action == nil {
		h.t.Fatalf("module registered no session action %q", verb)
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/sessions/"+vessel+"/"+verb, strings.NewReader(body))
	ctx := moduleapi.WithCanWriteVessel(r.Context(), canWrite)
	if v != nil {
		ctx = moduleapi.WithViewer(ctx, *v)
	}
	action(rec, r.WithContext(ctx), vessel)
	return rec
}

type hostWork struct {
	moduleapi.WorkPoint
	h *Host
}

func (f hostWork) OnTracked(hook moduleapi.WorkHook) {
	if hook == nil {
		panic("moduletest: a nil work hook")
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	f.h.work.hooks = append(f.h.work.hooks, hook)
}

func (f hostWork) MarkConversations(c moduleapi.ConversationCheck) {
	if c == nil {
		panic("moduletest: a nil conversation check")
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	f.h.work.checks = append(f.h.work.checks, c)
}

func (f hostWork) OnStateChanged(hook moduleapi.WorkChangeHook) {
	if hook == nil {
		panic("moduletest: a nil work-state hook")
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	f.h.work.changes = append(f.h.work.changes, hook)
}

func (f hostWork) ShowLineage(l moduleapi.Lineages) {
	if l == nil {
		panic("moduletest: nil lineages")
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	f.h.work.lineages = append(f.h.work.lineages, l)
}

type hostSessions struct {
	moduleapi.SessionPoint
	h *Host
}

// The registration checks below are the ones the gateway fails a module on; a key
// that collides with a core session field is caught only by the gateway's own test.
func (s hostSessions) SetLister(l moduleapi.SessionLister) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if l == nil || s.h.work.lister != nil {
		panic("moduletest: a nil or second session lister")
	}
	s.h.work.lister = l
}

func (s hostSessions) Overlay(o moduleapi.SessionOverlay) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if o.Read == nil || len(o.Keys) == 0 {
		panic("moduletest: a session overlay needs keys and a Read")
	}
	if o.Pending && o.ReadSummary == nil {
		panic("moduletest: a Pending session overlay needs a ReadSummary")
	}
	for _, prev := range s.h.work.overlays {
		for _, k := range o.Keys {
			if slices.Contains(prev.Keys, k) {
				panic("moduletest: overlay key " + k + " registered twice")
			}
		}
	}
	s.h.work.overlays = append(s.h.work.overlays, o)
}

func (s hostSessions) Action(verb string, a moduleapi.SessionAction, opts ...moduleapi.SessionActionOption) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	switch {
	case a == nil:
		panic("moduletest: session action " + verb + " without a handler")
	case !slices.Contains(s.h.manifest.Paths.SessionActions, verb):
		panic(fmt.Sprintf("moduletest: session action %q is not in Paths.SessionActions %v", verb, s.h.manifest.Paths.SessionActions))
	case s.h.work.actions[verb] != nil:
		panic("moduletest: session action " + verb + " registered twice")
	}
	if s.h.work.actions == nil {
		s.h.work.actions = map[string]moduleapi.SessionAction{}
	}
	s.h.work.actions[verb] = a
	var o moduleapi.SessionActionOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.Ungated {
		if s.h.work.ungated == nil {
			s.h.work.ungated = map[string]bool{}
		}
		s.h.work.ungated[verb] = true
	}
}

func (s hostSessions) OwnAnnotation(key string) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if key == "" || slices.Contains(s.h.work.annotations, key) {
		panic("moduletest: an empty or repeated annotation key " + key)
	}
	s.h.work.annotations = append(s.h.work.annotations, key)
}

func (s hostSessions) RestartReasons(r moduleapi.RestartReasons) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if r == nil {
		panic("moduletest: nil restart reasons")
	}
	s.h.work.restarts = append(s.h.work.restarts, r)
}

func (s hostSessions) Logins(l moduleapi.SessionLogins) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if l == nil {
		panic("moduletest: nil session logins")
	}
	s.h.work.logins = append(s.h.work.logins, l)
}

// Delete refuses a viewer who neither owns vessel nor holds core.open-any-chat under the host's Authz, as core does.
func (s hostSessions) Delete(ctx context.Context, v moduleapi.Viewer, vessel string) error {
	live, err := s.SessionPoint.Live(ctx)
	if err != nil {
		return err
	}
	for _, lv := range live {
		if lv.Name != vessel || (v.UserID != "" && v.UserID == lv.OwnerID) {
			continue
		}
		if !s.h.authz.Can(ctx, v.UserID, moduleapi.PermOpenAnyChat) {
			return moduleapi.ErrNotSessionOwner
		}
	}
	return s.SessionPoint.Delete(ctx, v, vessel)
}

func (s hostSessions) Live(ctx context.Context) ([]moduleapi.LiveVessel, error) {
	live, err := s.SessionPoint.Live(ctx)
	if err != nil {
		return nil, err
	}
	owned := s.h.OwnedAnnotations()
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

func (s hostSessions) SetAnnotation(ctx context.Context, v moduleapi.Viewer, vessel, key string, value *string) (json.RawMessage, error) {
	if !slices.Contains(s.h.OwnedAnnotations(), key) {
		return nil, fmt.Errorf("moduletest: the module does not own annotation %q", key)
	}
	return s.SessionPoint.SetAnnotation(ctx, v, vessel, key, value)
}

// StartCall is one Work.Start the fake recorded.
type StartCall struct {
	Viewer moduleapi.Viewer
	moduleapi.StartInput
}

// Work is a fake moduleapi.WorkPoint: Track mints a card per vessel and Start records the
// call. It fires no hook (call Host.RunWorkHooks for that) and serves no images.
type Work struct {
	// Err, when set, is what Track and Start return.
	Err error
	// Conversations are the vessels Track never tracks, as core treats a module's authoring session.
	Conversations []string

	mu     sync.Mutex
	seq    int
	cards  map[string]string
	starts []StartCall
	states []moduleapi.WorkChange
}

// States returns every SetState so far as a change with no From, in order.
func (w *Work) States() []moduleapi.WorkChange {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.states)
}

// SetState implements moduleapi.WorkPoint: it records the call and fires no hook.
func (w *Work) SetState(_ context.Context, vessel, state string, derived bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.states = append(w.states, moduleapi.WorkChange{Vessel: vessel, To: state, Derived: derived})
	return w.Err
}

// OnStateChanged implements moduleapi.WorkPoint; the Host records it.
func (w *Work) OnStateChanged(moduleapi.WorkChangeHook) {}

// ShowLineage implements moduleapi.WorkPoint; the Host records it.
func (w *Work) ShowLineage(moduleapi.Lineages) {}

// Starts returns every Start so far, refused ones included.
func (w *Work) Starts() []StartCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.starts)
}

// OnTracked implements moduleapi.WorkPoint; the Host records it.
func (w *Work) OnTracked(moduleapi.WorkHook) {}

// MarkConversations implements moduleapi.WorkPoint; the Host records it.
func (w *Work) MarkConversations(moduleapi.ConversationCheck) {}

// ShowCardText implements moduleapi.WorkPoint.
func (w *Work) ShowCardText(moduleapi.CardTexts) {}

// Track implements moduleapi.WorkPoint: the vessel's card, minted on first use.
func (w *Work) Track(_ context.Context, vessel string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Err != nil {
		return "", w.Err
	}
	if slices.Contains(w.Conversations, vessel) {
		return "", nil
	}
	if id, ok := w.cards[vessel]; ok {
		return id, nil
	}
	if w.cards == nil {
		w.cards = map[string]string{}
	}
	w.seq++
	w.cards[vessel] = fmt.Sprintf("00000000-0000-4000-c000-%012x", w.seq)
	return w.cards[vessel], nil
}

// Start implements moduleapi.WorkPoint: it records the call and answers core's 201 body
// for a fake vessel.
func (w *Work) Start(_ context.Context, v moduleapi.Viewer, in moduleapi.StartInput) (json.RawMessage, error) {
	w.mu.Lock()
	w.starts = append(w.starts, StartCall{Viewer: v, StartInput: in})
	w.seq++
	vessel := fmt.Sprintf("session-%08x", w.seq)
	err := w.Err
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"name": vessel, "phase": "Running", "ready": false, "url": "/sessions/" + vessel + "/",
		"mode": "cli", "agentMode": "build", "createdAt": time.Now().UTC().Format(time.RFC3339)})
}

// Sessions is a fake moduleapi.SessionPoint over LiveVessels; Cards and Card render a
// small stand-in object, not core's session JSON.
type Sessions struct {
	// LiveVessels are what Live lists, every annotation included.
	LiveVessels []moduleapi.LiveVessel
	Err         error

	mu sync.Mutex
}

// SetLister implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) SetLister(moduleapi.SessionLister) {}

// Overlay implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) Overlay(moduleapi.SessionOverlay) {}

// Action implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) Action(string, moduleapi.SessionAction, ...moduleapi.SessionActionOption) {}

// OwnAnnotation implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) OwnAnnotation(string) {}

// RestartReasons implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) RestartReasons(moduleapi.RestartReasons) {}

// Logins implements moduleapi.SessionPoint; the Host records it.
func (s *Sessions) Logins(moduleapi.SessionLogins) {}

// Live implements moduleapi.SessionPoint.
func (s *Sessions) Live(context.Context) ([]moduleapi.LiveVessel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return nil, s.Err
	}
	out := slices.Clone(s.LiveVessels)
	for i := range out {
		out[i].Annotations = maps.Clone(out[i].Annotations)
	}
	return out, nil
}

// Cards implements moduleapi.SessionPoint.
func (s *Sessions) Cards(_ context.Context, _ moduleapi.Viewer, refs []moduleapi.CardRef, _ moduleapi.CardOptions) ([]moduleapi.SessionCard, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	out := make([]moduleapi.SessionCard, 0, len(refs))
	for _, ref := range refs {
		obj := map[string]any{"name": ref.Vessel}
		card := moduleapi.SessionCard{Name: ref.Vessel}
		if rec := ref.Record; rec != nil {
			maps.Copy(obj, rec.Extra)
			obj["name"], obj["itemId"], obj["summary"], obj["workState"] = rec.VesselName, rec.ItemID, rec.Title, rec.Status
			card = moduleapi.SessionCard{Name: rec.VesselName, ItemID: rec.ItemID, WorkState: rec.Status,
				Title: rec.Title, OwnerID: rec.Owner.ID, OwnerEmail: rec.Owner.Email, OwnerName: rec.Owner.Name, CreatedAt: rec.CreatedAt}
		}
		raw, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		card.JSON = raw
		out = append(out, card)
	}
	return out, nil
}

// Card implements moduleapi.SessionPoint: {"name": vessel} plus its annotations.
func (s *Sessions) Card(_ context.Context, _ moduleapi.Viewer, vessel string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return nil, s.Err
	}
	for _, lv := range s.LiveVessels {
		if lv.Name == vessel {
			return json.Marshal(map[string]any{"name": vessel, "annotations": lv.Annotations})
		}
	}
	return nil, moduleapi.ErrVesselNotFound
}

// SetAnnotation implements moduleapi.SessionPoint on LiveVessels.
func (s *Sessions) SetAnnotation(ctx context.Context, v moduleapi.Viewer, vessel, key string, value *string) (json.RawMessage, error) {
	s.mu.Lock()
	found := false
	for i := range s.LiveVessels {
		if s.LiveVessels[i].Name != vessel {
			continue
		}
		found = true
		if s.LiveVessels[i].Annotations == nil {
			s.LiveVessels[i].Annotations = map[string]string{}
		}
		if value == nil {
			delete(s.LiveVessels[i].Annotations, key)
		} else {
			s.LiveVessels[i].Annotations[key] = *value
		}
	}
	s.mu.Unlock()
	if !found {
		return nil, moduleapi.ErrVesselNotFound
	}
	return s.Card(ctx, v, vessel)
}

// Delete implements moduleapi.SessionPoint: it drops vessel from LiveVessels; the Host's Sessions checks v.
func (s *Sessions) Delete(_ context.Context, _ moduleapi.Viewer, vessel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return s.Err
	}
	s.LiveVessels = slices.DeleteFunc(s.LiveVessels, func(lv moduleapi.LiveVessel) bool { return lv.Name == vessel })
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
