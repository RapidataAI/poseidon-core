package moduleapi

import (
	"context"
	"errors"
	"time"
)

// PersonPoint acts for one person outside a browser: every method first checks that they may use
// Poseidon now (Allowed), then the chat's own grant, as the dashboard's routes do for them.
type PersonPoint interface {
	// Allowed is nil when userID is a known person with access and not shut out by maintenance.
	Allowed(ctx context.Context, userID string) error
	// Chats is userID's chat list, newest first, each chat in the state the sidebar shows it.
	Chats(ctx context.Context, userID string, q PersonChatsQuery) (PersonChatPage, error)
	// Search is the dashboard's chat search over what userID may open. A limit of 0 or less takes
	// each method's default.
	Search(ctx context.Context, userID, query string, limit int) ([]PersonChat, error)
	// Chat is one chat userID may open, with its open questions.
	Chat(ctx context.Context, userID, chatID string) (PersonChat, error)
	// Messages are chatID's turns after afterSeq, oldest first, at most limit.
	Messages(ctx context.Context, userID, chatID string, afterSeq int64, limit int) ([]ChatTurn, error)
	// Inbox is what waits on userID, newest first within each bucket.
	Inbox(ctx context.Context, userID string) ([]PersonInboxItem, error)
	// Prompt sends text into chatID as userID, recorded as their turn sent through client.
	Prompt(ctx context.Context, userID, chatID, text, client string) error
	// Answer answers chatID's open question questionID as userID, sent through client.
	Answer(ctx context.Context, userID, chatID, questionID string, responses []QuestionResponse, client string) error
	// Interrupt stops chatID's running turn and drops prompts queued ahead of the stop.
	Interrupt(ctx context.Context, userID, chatID string) error
	// MarkDone sets or clears the done flag of a chat userID authored.
	MarkDone(ctx context.Context, userID, chatID string, done bool) error
}

// The errors PersonPoint returns; wrap-checked with errors.Is. A chat the person may not open is
// ErrNoAccess, never told apart from one that does not exist.
var (
	ErrNoAccess = errors.New("moduleapi: no access")
	// ErrNeedsDashboard is a step only the person may take in the dashboard: a plan or tool
	// permission to approve, credentials to claim, or a channel chat that takes no dashboard turns.
	ErrNeedsDashboard = errors.New("moduleapi: this needs the person in the dashboard")
	// ErrQuestionGone is an answer to a question already answered, dismissed or replaced.
	ErrQuestionGone = errors.New("moduleapi: the question is no longer open")
	// ErrInvalidAnswer is an answer that leaves a part of the question unanswered.
	ErrInvalidAnswer = errors.New("moduleapi: answer every part of the question")
	ErrViewOnly      = errors.New("moduleapi: view-only access")
)

// PersonChatsQuery pages a person's chat list.
type PersonChatsQuery struct {
	Limit, Offset int
}

// PersonChatPage is one page of the list; More says a later offset holds more.
type PersonChatPage struct {
	Chats []PersonChat
	More  bool
}

// PersonChat is a chat as its person's sidebar and header show it.
type PersonChat struct {
	ID, Title, ParentChatID string
	// State is chatstate's you, working, waiting, done or open; Reason says why in one line.
	State, Reason string
	// WaitingOn names whom a waiting chat waits on, and for what.
	WaitingOn, WaitingFor string
	// WaitingKind is a wait only the dashboard ends: "plan", "dialog" or "delivery-failed"; set by Chat only.
	WaitingKind string
	// Mine is a chat the person authored; CanSend is whether they may prompt it, set by Chats and Chat only.
	Mine, CanSend       bool
	Completed, Archived bool
	CreatedAt           time.Time
	LastActive          time.Time
	PRs                 []PR
	// Questions are the chat's open questions; set by Chat only.
	Questions []OpenQuestion
	// Snippet is the matching text of a Search hit.
	Snippet string
}

// OpenQuestion is a question the agent put to the person. Dialog is a tool permission or plan
// the pane is blocked on: only the dashboard answers it.
type OpenQuestion struct {
	ID        string
	Dialog    bool
	AskedAt   time.Time
	Questions []QuestionPart
}

// QuestionPart is one question of an ask, with its options.
type QuestionPart struct {
	Question, Header string
	MultiSelect      bool
	Options          []QuestionOption
}

// QuestionOption is one choice of a QuestionPart; Preview is what choosing it would produce, when shown.
type QuestionOption struct {
	Label, Description, Preview string
}

// QuestionResponse answers Questions[i] of an ask: the chosen option labels, and free text.
type QuestionResponse struct {
	Selected []string
	Other    string
}

// PersonInboxItem is an Inbox item with the dashboard page that acts on it.
type PersonInboxItem struct {
	Item InboxItem
	Link string
}
