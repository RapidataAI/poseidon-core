package moduleapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ChatRef names one chat a vessel hosts.
type ChatRef struct {
	Vessel string
	// SessionKey names one of the vessel's chats; "" is its own (the default session).
	SessionKey string
}

var coreChatKinds = []string{
	"disk", "pack", "platform", "port", "pr", "secret", "sidebar",
}

// CoreChatKinds are the ChatAction.Kind prefixes core's own notes use; a module claims others.
func CoreChatKinds() []string { return slices.Clone(coreChatKinds) }

// ChatOverlay adds a module's keys to every row of GET /api/chats and GET /api/sidebar, and its
// facts to the sidebar's placement rules.
type ChatOverlay struct {
	// Keys are permanent wire keys; boot fails on a core key or another module's key. A fact-only
	// overlay may leave them empty.
	Keys []string
	// Read returns one map per row, index-aligned; a nil value leaves the key out. Keys it did not
	// declare reach Facts and Touched but never the wire. An error leaves every row without the
	// module's keys and facts.
	Read func(ctx context.Context, v Viewer, rows []ChatOverlayRow) ([]map[string]any, error)
	// Facts are the rule facts the module derives from its row; boot fails on a name core or
	// another module registered.
	Facts []ChatFact
	// Touched, when set, is the module's contribution to a chat's touched fact (the latest of
	// core's last activity and every module's); zero contributes nothing.
	Touched func(row map[string]any) time.Time
	// Sidebar adds the module's sections to Poseidon's own layer of sidebar rules.
	Sidebar SidebarRules
}

// SidebarRules is rule text that only adds sections and may pick renderers. The sections named in
// Ahead pick before Needs you (a chat they hold is no ask), those in Behind right after the asks.
type SidebarRules struct {
	Src           string
	Ahead, Behind []string
}

// ChatOverlayRow is one chat a ChatOverlay reads: its id and the pull requests core knows it opened.
type ChatOverlayRow struct {
	ID  string
	PRs []PRRef
}

// FactType is the type a rule fact has; From must return that Go type or nil.
type FactType string

const (
	FactBool    FactType = "bool"     // bool
	FactText    FactType = "text"     // string
	FactTextSet FactType = "text set" // []string
	FactTime    FactType = "time"     // time.Time
	FactInt     FactType = "int"      // int
)

// ChatFact is one sidebar rule fact: a lower-case dotted Name (pr.review_mine) and how to read it
// off the module's row for a chat (nil when the module has no row for it). nil means no value.
type ChatFact struct {
	Name string
	Type FactType
	From func(row map[string]any, now time.Time) any
}

// ChatTarget is the chat a chat action names: core resolved the route id and checked that the
// Viewer may read it. CanSend reports whether the Viewer may write/send in the chat (false for viewers).
type ChatTarget struct {
	ID, AuthorID string
	CanSend      bool
}

// ChatHandler serves POST and DELETE /api/chats/{id}/<verb>; the Viewer is in r.Context().
type ChatHandler func(w http.ResponseWriter, r *http.Request, chat ChatTarget)

// ChatKeeper returns the chats among ids that ArchiveQuiet must leave alone.
type ChatKeeper func(ctx context.Context, ids []string) ([]string, error)

// SettledLine is a line for the prompt core sends the agent of chat to once none of that chat's
// PRs is open and one merged; "" adds none.
type SettledLine func(ctx context.Context, to ChatRef) string

// ForkOptions shapes the chat ChatPoint.Fork opens.
type ForkOptions struct {
	Title string // "" names it after the chat it came from
	// Unlisted keeps the fork out of every list; it opens by link for whoever may open its source.
	Unlisted bool
}

// Forked is a chat ChatPoint.Fork opened on its source's vessel, nested under the source chat.
type Forked struct {
	ChatRef
	ChatID, SourceChatID string
}

// ErrNotForkable is a Fork of a chat whose harness cannot fork it, or that has no session to continue.
var ErrNotForkable = errors.New("moduleapi: the chat has no session its harness can fork")

// TurnEnd is an agent stopping in a chat: its turn is done, or it waits on a person mid-turn.
type TurnEnd struct {
	ChatID, Title, AuthorID, AuthorEmail string
	// Waiting is a stop on a person's answer (a question, a plan to approve) rather than a finish.
	Waiting bool
	// Unlisted is a chat nobody should be told finished: no list shows it (a fork answering one
	// thread), or it is tainted.
	Unlisted bool
}

// TurnEndHook hears every TurnEnd, after the agent's request was answered.
type TurnEndHook func(ctx context.Context, ev TurnEnd)

// ChatImageLink is a public URL a chat channel fetches for ref, an image ownerID's agent wrote into a
// reply; ok is false for a ref the module does not serve or ownerID may not publish.
type ChatImageLink func(ctx context.Context, ownerID, ref string) (link string, ok bool)

// ChatUploads reads what a person uploaded from a dashboard composer; core's ChatPoint is one, found by
// type assertion on Host.Chats().
type ChatUploads interface {
	// Upload is the file userID uploaded as id; ErrNoUpload when there is no such file or someone else uploaded it.
	Upload(ctx context.Context, userID, id string) (Image, error)
}

// ChatPoint is how a module writes into chats outside an agent request.
type ChatPoint interface {
	// Kinds claims ChatAction.Kind prefixes in Provision ("note" covers "note.edit");
	// one already held fails the module, and the module's notes of any other kind are dropped.
	Kinds(prefixes ...string)
	// Note posts text with action into to's chat as a system note, for something that
	// happened outside an agent request (a decision on the dashboard). Best-effort.
	Note(ctx context.Context, to ChatRef, text string, action ChatAction)
	// Relay declares during Provision a family of prompts the module injects, by a name
	// unique in the gateway; isEcho must recognise each one as the transcript echoes it.
	Relay(name string, isEcho func(text string) bool)
	// Inject queues prompt into to's session and shows shown in its chat; the prompt itself never
	// renders. Said's turns are recorded first, and failing to record them queues nothing.
	Inject(ctx context.Context, to ChatRef, relay, prompt string, shown Shown) error
	// Share lets userID view to's chat as its author would share it: a new share is view-only, an
	// existing one keeps its role. ErrNoChat when to has none.
	Share(ctx context.Context, to ChatRef, userID string) error
	// ArchiveQuiet archives each active chat in quiet that no keeper keeps (id → how long
	// it must have had no message; 0 = at once) and returns how many it archived.
	ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error)
	// Surface puts chat id back in its author's sidebar, unread; ErrNoChat when there is none.
	Surface(ctx context.Context, id string) error
	// MarkUnreadSince makes chat id unread for userID unless they read it after since.
	MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error
	// MarkDone sets chat id's own done flag, the one Mark as done writes, or clears it when done
	// is false; ErrNoChat for a malformed id.
	MarkDone(ctx context.Context, id string, done bool) error
	// OnSettled adds fn's line to the prompt a chat's agent gets when its PRs settle. Provision only.
	OnSettled(fn SettledLine)
	// SettledLines are the running modules' lines for to, for a module whose prompt replaces
	// core's merged prompt at the settling merge (a split child's report-up).
	SettledLines(ctx context.Context, to ChatRef) []string
	// ImageLinks shows a reply's ![alt](ref) as an image in a chat channel when fn links ref. Provision only.
	ImageLinks(fn ChatImageLink)
	// ImageLink is the public URL of image, published for the owner of ref's vessel, never one a
	// caller names; ok is false when no running module links it.
	ImageLink(ctx context.Context, ref ChatRef, image string) (link string, ok bool)
	// Overlay adds keys to the chat list's rows. Provision only.
	Overlay(ChatOverlay)
	// Keep spares the chats keeper returns from every ArchiveQuiet. Provision only.
	Keep(keeper ChatKeeper)
	// OnTurnEnd runs hook each time an agent ends a turn in a chat or stops to wait on a person,
	// as the chat goes unread; a dashboard question's comes as it is asked, before the turn's last
	// message. Provision only.
	OnTurnEnd(hook TurnEndHook)
	// Action serves verb under /api/chats/{id}/. Provision only; verb must be in
	// Manifest.Paths.ChatActions.
	Action(verb string, h ChatHandler)
	// Fork opens a chat on from's vessel that continues a copy of from's conversation, authored
	// by from's author; its agent starts with the first prompt Inject sends it.
	Fork(ctx context.Context, from ChatRef, opts ForkOptions) (Forked, error)
}

// The origins a Turn may carry: another vessel or chat, an MCP client, a person outside
// Poseidon answering over a channel module (external), or a review-surface comment (review).
const (
	OriginParent = "parent"
	OriginChild  = "child"
	OriginPeer   = "peer"
	OriginMCP    = "mcp"
	// OriginExternal's value is stored on existing messages and read by access.sql: never change it.
	OriginExternal = "stakeholder"
	OriginReview   = "review"
)

// turnOrigins lists every origin a Turn may carry.
var turnOrigins = []string{OriginParent, OriginChild, OriginPeer, OriginMCP, OriginExternal, OriginReview}

// Turn is one message someone other than the chat's author said, as the chat shows it.
type Turn struct {
	Origin string
	// From shows who said it; an ID marks a proven Poseidon user, a name alone an outside sender.
	From Person
	Text string
	// SharedRelay marks a turn relayed from a shared vessel so the recipient enters shared mode too.
	SharedRelay bool
}

// Shown is what a chat shows for a prompt injected into it: Said (optionally WithNote), ShowNote
// or Unshown. The zero Shown is refused.
type Shown struct {
	turns  []Turn
	note   string
	action ChatAction
	quiet  string
}

// Said shows each turn, in order, as its sender's message.
func Said(turns ...Turn) Shown { return Shown{turns: turns} }

// WithNote adds a system note with action after Said's turns, for a link the turns cannot carry.
func (s Shown) WithNote(text string, action ChatAction) Shown {
	s.note, s.action = text, action
	return s
}

// ShowNote shows text as a system note with action, for a prompt nobody wrote in words.
func ShowNote(text string, action ChatAction) Shown { return Shown{note: text, action: action} }

// Unshown shows nothing; reason says why a person need not see the prompt.
func Unshown(reason string) Shown { return Shown{quiet: reason} }

// Turns returns the turns Said shows.
func (s Shown) Turns() []Turn { return s.turns }

// Note returns the note ShowNote or WithNote shows, "" otherwise.
func (s Shown) Note() (string, ChatAction) { return s.note, s.action }

// Validate refuses the zero Shown, a mix of variants, blank text and an origin a Turn may not carry.
func (s Shown) Validate() error {
	shows := len(s.turns) > 0 || s.note != ""
	if shows == (s.quiet != "") {
		return errors.New("moduleapi: an injected prompt needs exactly one of Said, ShowNote or Unshown")
	}
	switch {
	case s.note != "" && strings.TrimSpace(s.note) == "":
		return errors.New("moduleapi: ShowNote needs text")
	case s.quiet != "" && strings.TrimSpace(s.quiet) == "":
		return errors.New("moduleapi: Unshown needs a reason")
	}
	for _, t := range s.turns {
		if !slices.Contains(turnOrigins, t.Origin) {
			return fmt.Errorf("moduleapi: turn origin %q is not one of %v", t.Origin, turnOrigins)
		}
		if strings.TrimSpace(t.Text) == "" {
			return errors.New("moduleapi: a turn needs text")
		}
		if strings.TrimSpace(t.From.Name+t.From.Email+t.From.ID) == "" {
			return errors.New("moduleapi: a turn needs who said it")
		}
	}
	return nil
}
