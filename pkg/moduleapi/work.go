package moduleapi

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// Person is someone a card or a turn names: its author or its owner.
type Person struct {
	// ID is the users.id; Email and Name are how to show and reach them.
	ID    string
	Email string
	Name  string
}

// WorkOrigin says how a vessel became tracked work.
type WorkOrigin string

// The moments core fires work hooks.
const (
	OriginMirror WorkOrigin = "mirror" // a vessel earned it by doing board work
	OriginSpawn  WorkOrigin = "spawn"  // a spawn asked for it
	OriginStart  WorkOrigin = "start"  // a module's card was started
)

// WorkEvent is what a hook learns: the card the work belongs to, its vessel, and the text
// and owner core tracked it with.
type WorkEvent struct {
	CardID, Vessel string
	Origin         WorkOrigin
	Title, Brief   string
	Owner          Person
}

// WorkHook runs inside core's transaction, in a savepoint with a 2 s statement_timeout.
// An error or panic rolls back only the hook; it is logged and counted, never fails the core write.
type WorkHook func(ctx context.Context, tx pgx.Tx, ev WorkEvent) error

// ConversationCheck reports whether a vessel only hosts a conversation (a module's authoring
// session) and the chat it belongs to ("" for none). An error fails the track that asked.
type ConversationCheck func(ctx context.Context, vessel string) (chatID string, conversation bool, err error)

// CardText is what a module's card says about the vessel started on it.
type CardText struct {
	Title, Brief string
}

// CardTexts returns the card text of each of vessels started on one of the module's cards;
// a vessel it has none for is absent.
type CardTexts func(ctx context.Context, vessels []string) (map[string]CardText, error)

// StartInput is a module's card to start: core spawns a vessel on Prompt and tracks it as
// that card's work, showing Title and Brief instead of the vessel's own summary. Images go
// into the vessel with the prompt.
type StartInput struct {
	ID, Title, Brief, Prompt string
	Images                   []Image
}

// Image is a file a module hands core to deliver into a vessel.
type Image struct {
	Filename, Mime string
	Data           []byte
}

// WorkState is a tracked vessel's board column (vessels.work_state). "Needs you" and
// "merged" are derived, never stored.
type WorkState string

const (
	// WorkTodo is a card with no started vessel.
	WorkTodo WorkState = "todo"
	// WorkBuilding is any started vessel doing the work, planning included.
	WorkBuilding WorkState = "building"
	// WorkReview is a leaf with an open PR awaiting review.
	WorkReview WorkState = "review"
	// WorkDone is complete: PR merged and wrapped up, or all children done.
	WorkDone WorkState = "done"
)

// WorkChange is a tracked vessel's work-state moving From → To. Derived is a roll-up's
// write, not the vessel's own transition.
type WorkChange struct {
	Vessel, From, To string
	Derived          bool
}

// WorkChangeHook runs after core committed a change; it must not block.
type WorkChangeHook func(ctx context.Context, c WorkChange)

// Lineage is where a vessel sits in a feature tree: its parent ("" for a root) and its root.
type Lineage struct {
	Parent, Feature string
}

// Lineages returns the lineage of each of vessels that has one; a root of no tree is absent.
type Lineages func(ctx context.Context, vessels []string) (map[string]Lineage, error)

// WorkPoint is core's tracked work: the vessels whose work-state, PRs and proposals the
// board shows, each belonging to one module's card.
type WorkPoint interface {
	// OnTracked registers a hook core runs whenever a vessel becomes tracked work. Provision only.
	OnTracked(WorkHook)
	// MarkConversations registers a check core asks before tracking a vessel; a vessel it reports
	// is linked to its chat and never tracked. Provision only.
	MarkConversations(ConversationCheck)
	// ShowCardText registers where core reads the title and brief a session started on a
	// module's card shows instead of its agent's own summary and prompt. Provision only.
	ShowCardText(CardTexts)
	// Track makes a live vessel tracked work and returns its card id ("" with no owner or for a
	// conversation); ErrVesselNotFound when no live vessel has that name.
	Track(ctx context.Context, vessel string) (cardID string, err error)
	// OnStateChanged registers a hook core runs after a tracked vessel's work-state changed.
	// Provision only.
	OnStateChanged(WorkChangeHook)
	// ShowLineage registers where core reads the parentRef and featureRef sessions show. Provision only.
	ShowLineage(Lineages)
	// SetState moves a tracked vessel's work-state; a conversation stays one. Derived marks a roll-up.
	SetState(ctx context.Context, vessel, state string, derived bool) error
	// Start spawns the viewer a vessel on the card and fires OriginStart. A refusal is an
	// *HTTPError; the result is core's 201 body.
	Start(ctx context.Context, v Viewer, in StartInput) (json.RawMessage, error)
}
