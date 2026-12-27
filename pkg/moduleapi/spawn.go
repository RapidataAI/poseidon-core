package moduleapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// Spawner is the only way a module starts a vessel. Core resolves the owner's
// credentials, names the vessel and writes the intent; a module never does either.
type Spawner interface {
	// Prepare resolves credentials and the vessel name without a transaction; errors are
	// *SpawnError. Its plan's Enqueue lets a caller commit the spawn with rows of its own.
	Prepare(ctx context.Context, req SpawnRequest) (SpawnPlan, error)
	// Spawn is Prepare, then one transaction: chat, tracked work, intent, then within. An
	// error from within (returned as is) rolls all of it back: no row, no vessel.
	Spawn(ctx context.Context, req SpawnRequest,
		within func(ctx context.Context, tx pgx.Tx, s Spawned) error) (Spawned, error)
}

// SpawnPlan is a prepared spawn for a caller that owns the transaction.
type SpawnPlan interface {
	VesselName() string
	// Enqueue writes the spawn into tx; nothing exists until tx commits. Call it once.
	Enqueue(ctx context.Context, tx pgx.Tx) (Spawned, error)
}

// SpawnRequest says what vessel to start and for whom. An invalid Provider, Harness,
// Effort, AgentMode or Machine is a 400 *SpawnError; Model is written as given.
type SpawnRequest struct {
	OwnerID string // the users.id the vessel works for and bills to
	// OwnerName renames the person ("" keeps their name).
	OwnerName string
	Prompt    string // the brief the vessel boots on
	Title     string // the card and chat title; "" = Prompt, then the vessel name

	Model, Provider, Harness, Effort, AgentMode string
	// Machine is the vessel's machine profile ("" = standard); unknown is a 400. From never fills it.
	Machine string

	Repos []SpawnRepo
	// Source is the poseidon.codes/source label; "" keeps the outbox default.
	Source string
	// Profile names a Profile an enabled module declares; "" is a full vessel.
	Profile string
	// Tracked, when set, makes the vessel building tracked work with a fresh card.
	Tracked *SpawnTracked
	// Chat, when set, opens the dashboard chat keyed on the vessel. Its failure leaves
	// Spawned.ChatID empty and the spawn going, unless Chat.Required.
	Chat *SpawnChat
	// From spawns a child of a live vessel: owner, pack snapshot and every agent field left
	// empty come from it, an invalid agent is a 400 bad_subtask, and Owner* are ignored.
	From *SpawnFrom
	// Resume recreates this gone vessel for its owner on the agent set here (with Harness) or its last spawn's,
	// no prompt, chat or card; its first boot restores every chat in place. 409 not_resumable refuses it.
	Resume string
	// ResumeHarness is the harness a Resume runs, on its defaults, when neither Harness nor a spawn request names one.
	ResumeHarness string
}

// SpawnFrom names the vessel a spawn descends from.
type SpawnFrom struct {
	Vessel string
}

// SpawnTracked asks for the vessel to be tracked work from its first tick.
type SpawnTracked struct{}

// SpawnChat shapes the vessel's dashboard chat.
type SpawnChat struct {
	ParentChatID string // nest under this chat; "" = top level
	ParentVessel string // nest under this vessel's dashboard chat when it has one
	Seed         string // its first user turn; "" = the request's Prompt
	Archived     bool   // open it archived
	Completed    bool   // open it completed
	Unlisted     bool   // keep it out of every chat list and push; it still opens by link
	Required     bool   // a chat that fails to open fails the spawn, which writes nothing
	PRsOpenReady bool   // its PRs skip the draft step: nobody watches the chat to mark them ready
	// Taint names the kind of a top-level chat nobody watches ("crm-research"): listed, but it sends no
	// push and the sidebar's Background section (fact taint) takes it ahead of Needs you.
	Taint string
	// History starts the chat with another chat's conversation instead of Seed.
	History *SpawnHistory
}

// SpawnHistory is the conversation a new chat starts with: FromChatID's messages and tool calls,
// then Note as a system note carrying Action, whose Kind the module claimed.
type SpawnHistory struct {
	FromChatID string
	Note       string
	Action     ChatAction
}

// Spawned names what a spawn created. CardID and ChatID are "" when not asked for.
type Spawned struct {
	VesselName string
	CardID     string
	ChatID     string
}

// SpawnRepo is a repository the vessel clones at boot ("owner/name" or a URL).
type SpawnRepo struct {
	URL    string
	Branch string
}

// SpawnError is a spawn refused before anything was written, with the HTTP answer
// core gives for it.
type SpawnError struct {
	Status  int
	Code    string
	Message string
	Err     error
}

func (e *SpawnError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *SpawnError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// CodeNotResumable is the SpawnError code of a Resume core refuses.
const CodeNotResumable = "not_resumable"

// ErrNoCredentials is the owner lacking a credential their agent needs; errors.Is finds it through
// the 428 *SpawnError a module refuses with.
var ErrNoCredentials = errors.New("owner has no credential the agent needs")

// NoCredentialsMessage tells a person without a credential their agent needs how to add one.
const NoCredentialsMessage = "Add the credential this agent needs in Poseidon → Settings → Credentials, then try again."

// WriteSpawnError writes a *SpawnError's status and {"error","message"} as core answers a
// refused spawn, and reports whether it wrote; any other error is the caller's to answer.
func WriteSpawnError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	se, ok := errors.AsType[*SpawnError](err)
	if !ok || se == nil || se.Status == 0 {
		return false
	}
	WriteError(w, se.Status, se.Code, se.Message)
	return true
}
