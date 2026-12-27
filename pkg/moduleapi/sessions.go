package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// LiveVessel is one Vessel CR as core listed it for a session-list request.
type LiveVessel struct {
	Name, OwnerID string
	Created       time.Time
	Conversation  bool              // it hosts a dashboard or Chat conversation
	Tracked       bool              // it is tracked work
	Annotations   map[string]string // only the keys the calling module owns
}

// RecordCard is a card with no live vessel; Extra holds the caller's own overlay keys,
// applied before every overlay.
type RecordCard struct {
	ItemID, VesselName, Title, Brief, ParentID string
	Status                                     string // todo, building, review, done or cancelled
	Owner                                      Person // the assignee
	CreatedAt                                  time.Time
	Extra                                      map[string]any
}

// CardRef names one card to render: exactly one of Vessel (a live vessel) and Record.
type CardRef struct {
	Vessel string
	Record *RecordCard
}

// SessionQuery is one GET /api/sessions: who asks, its ?assignee=, and the live
// vessels core listed once for it.
type SessionQuery struct {
	Viewer Viewer
	// Assignee narrows the feed to the vessels of one users.id; "" is everyone's.
	Assignee string
	Live     []LiveVessel
}

// SessionLister picks the cards GET /api/sessions serves; core renders, filters by
// ?phase=, and sorts them newest first.
type SessionLister interface {
	// List returns the cards, unpaged; ok=false makes core serve its own feed instead.
	List(ctx context.Context, q SessionQuery) (cards []CardRef, ok bool)
}

// CardOptions adds the work record (work-state, PRs, proposal), the Pending overlays,
// hasChat, and the item id on every record card.
type CardOptions struct{ WorkRecord, Pending, HasChat, RecordItemIDs bool }

// PR is a pull request a session tracks.
type PR struct {
	Repo   string
	Number int
	State  string
	URL    string
}

// SessionCard is one rendered card. JSON is the exact wire object, overlays applied;
// the other fields are read from it for a caller that needs no parsing.
type SessionCard struct {
	Name, ItemID, Phase, Mode, WorkState, Title, OwnerID, OwnerEmail, OwnerName string
	CreatedAt                                                                   time.Time
	NeedsYou                                                                    bool // a question, a pending proposal, or a block
	PRs                                                                         []PR
	JSON                                                                        json.RawMessage
}

// OverlayRow is one card an overlay decorates. ItemID is its card, "" when it has
// none; Annotations holds only the keys the overlay's module owns, on live rows.
type OverlayRow struct {
	Vessel, ItemID string
	Live           bool
	// Card marks one session's own card (GET /api/sessions/{id}, a mutation reply), not a list row.
	Card bool
	// Work marks a render that carries the work record (CardOptions.WorkRecord).
	Work        bool
	Annotations map[string]string
}

// SessionOverlay adds a module's keys to every session object core serves.
type SessionOverlay struct {
	// Keys are permanent wire keys; boot fails on a core key or another module's key.
	Keys []string
	// Pending keys list what a session waits on a human for; core reads them only for the
	// session list, one session's card and CardOptions.Pending.
	Pending bool
	// Asks words a Pending key's value as the ask a chat's state shows ("" for none); a
	// Pending key without it reads as a held write.
	Asks func(key string, value json.RawMessage) string
	// Read returns one map per row, index-aligned; a key it omits is left as it is,
	// and a nil value removes the key. An error leaves every row untouched.
	Read func(ctx context.Context, v Viewer, rows []OverlayRow) ([]map[string]any, error)
	// ReadSummary is the overlay on GET /api/sessions?view=summary: index-aligned, no bodies.
	// Without it the overlay is absent from summaries; a Pending overlay must have one.
	ReadSummary func(ctx context.Context, v Viewer, rows []OverlayRow) ([]SessionSummaryPatch, error)
}

// SessionSummaryPatch is one row's part of a compact session: whether it waits on a human,
// and display keys from the overlay's Keys (a JSON null removes one).
type SessionSummaryPatch struct {
	NeedsYou bool
	Fields   map[string]json.RawMessage
}

// NeedsYouWhere is a ReadSummary for a Pending overlay: a row needs its human when waiting
// says so for its vessel; it adds no fields.
func NeedsYouWhere(waiting func(ctx context.Context, vessels []string) (map[string]bool, error),
) func(ctx context.Context, v Viewer, rows []OverlayRow) ([]SessionSummaryPatch, error) {
	return func(ctx context.Context, _ Viewer, rows []OverlayRow) ([]SessionSummaryPatch, error) {
		names := make([]string, 0, len(rows))
		for _, r := range rows {
			if r.Vessel != "" {
				names = append(names, r.Vessel)
			}
		}
		patches := make([]SessionSummaryPatch, len(rows))
		if len(names) == 0 {
			return patches, nil
		}
		w, err := waiting(ctx, names)
		if err != nil {
			return nil, err
		}
		for i, r := range rows {
			patches[i].NeedsYou = r.Vessel != "" && w[r.Vessel]
		}
		return patches, nil
	}
}

// RestartReason is something a live session's pod misses until it restarts, as the
// dashboard lists it beside the pack updates.
type RestartReason struct {
	Change string `json:"change"`
	Server string `json:"server,omitempty"`
}

// RestartReasons lists what v's pod, started at podStart, misses; core asks only for a running pod.
type RestartReasons func(ctx context.Context, v LiveVessel, podStart time.Time) ([]RestartReason, error)

// SessionAction serves POST /api/sessions/{vessel}/<verb>; the Viewer is in r.Context().
type SessionAction func(w http.ResponseWriter, r *http.Request, vessel string)

// SessionActionOptions shape how core serves a session action.
type SessionActionOptions struct {
	// Ungated serves anyone signed in, past the session's access gate.
	Ungated bool
}

// SessionActionOption sets one of SessionActionOptions.
type SessionActionOption func(*SessionActionOptions)

// Ungated serves the action without a grant on the session; the handler decides who may act,
// reading CanWriteVessel.
func Ungated() SessionActionOption { return func(o *SessionActionOptions) { o.Ungated = true } }

type canWriteKey struct{}

// WithCanWriteVessel records whether a session action's caller may change its session (core).
func WithCanWriteVessel(ctx context.Context, ok bool) context.Context {
	return context.WithValue(ctx, canWriteKey{}, ok)
}

// CanWriteVessel reports the caller's write grant on the session; false when the vessel is gone.
func CanWriteVessel(ctx context.Context) bool {
	ok, _ := ctx.Value(canWriteKey{}).(bool)
	return ok
}

// ErrVesselNotFound is a vessel name no live Vessel CR has.
var ErrVesselNotFound = errors.New("moduleapi: vessel not found")

// ErrNotSessionOwner is SessionPoint.Delete for a viewer who neither owns the session nor is an admin.
var ErrNotSessionOwner = errors.New("moduleapi: only the session's owner or an admin can end it")

// SessionPoint is core's session list and session card, and the hooks on them.
type SessionPoint interface {
	// SetLister makes this module pick GET /api/sessions' cards. Provision only; a
	// second lister in the deployment fails the module that registers it.
	SetLister(SessionLister)
	// Overlay adds keys to every session object. Provision only.
	Overlay(SessionOverlay)
	// Action serves POST /api/sessions/{id}/<verb>. Provision only; verb must be in
	// Manifest.Paths.SessionActions and not a core verb.
	Action(verb string, h SessionAction, opts ...SessionActionOption)
	// OwnAnnotation claims a Vessel annotation key for SetAnnotation and LiveVessel. Provision only.
	OwnAnnotation(key string)
	// RestartReasons adds to what a session's restart would apply. Provision only.
	RestartReasons(RestartReasons)
	// Logins adds the module's rows to a session card's agent logins. Provision only.
	Logins(SessionLogins)
	// Live lists the live vessels.
	Live(ctx context.Context) ([]LiveVessel, error)
	// Cards renders refs in order, as v sees them: a module's overlay runs only for a viewer holding its
	// "<id>.view", which a viewer without a user id holds only where sign-in is off.
	Cards(ctx context.Context, v Viewer, refs []CardRef, o CardOptions) ([]SessionCard, error)
	// Card is GET /api/sessions/{id}'s body; ErrVesselNotFound when no live vessel has the name.
	Card(ctx context.Context, v Viewer, vessel string) (json.RawMessage, error)
	// SetAnnotation sets (nil: deletes) an owned annotation on a live vessel and returns
	// the card as GET /api/sessions/{id} would.
	SetAnnotation(ctx context.Context, v Viewer, vessel, key string, value *string) (json.RawMessage, error)
	// Delete ends a session as the dashboard's delete does: its work untracked, its chats archived,
	// its Vessel CR deleted. v must own it or be an admin (ErrNotSessionOwner); a gone vessel is nil. A worker acting
	// on its own rule passes the vessel's owner (LiveVessel.OwnerID), which makes the module the authorizer.
	Delete(ctx context.Context, v Viewer, vessel string) error
}
