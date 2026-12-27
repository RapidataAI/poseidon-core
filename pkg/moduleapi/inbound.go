package moduleapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// MaxPromptFileBytes caps one file a person posts with a turn.
const MaxPromptFileBytes = 32 << 20

// PromptFile is a file a person posted with a turn, stored for the chat's vessel to fetch.
type PromptFile struct {
	ID, Filename, Mime string
}

// InboundChat is a channel's chat as one person's turn opened it.
type InboundChat struct {
	Origin chatsession.Origin
	// Author posted the turn: its author in the transcript, and the owner of a vessel it starts.
	Author Person
	// ID is chats.id; AuthorID is the author's user row.
	ID, AuthorID string
	// Vessel is the vessel the chat runs on; Live says its agent already has the conversation.
	Vessel string
	Live   bool
}

// InboundPoint is how a channel brings people's turns in: it opens or finds the channel's chat,
// records each turn under its author, binds its files and delivers the prompt.
type InboundPoint interface {
	// Open finds or opens origin's chat for author's turn.
	Open(ctx context.Context, origin chatsession.Origin, author Person) (InboundChat, error)
	// Host is Open plus the vessel the chat runs on, a fresh name for a chat whose vessel is none or gone.
	Host(ctx context.Context, origin chatsession.Origin, author Person) (InboundChat, error)
	// Running reports whether origin's chat runs on a live vessel.
	Running(ctx context.Context, origin chatsession.Origin) (bool, error)
	// FilesEnabled reports whether StoreFile can keep files (it needs the prompt enqueuer).
	FilesEnabled() bool
	// StoreFile keeps data as a file author posted, bound to no chat until Record.
	StoreFile(ctx context.Context, author Person, filename, mime string, data []byte) (PromptFile, error)
	// Record appends the author's words with files to the chat and binds the files to its vessel.
	Record(ctx context.Context, chat InboundChat, text string, files []PromptFile) error
	// WithFiles is text followed by the note naming each file's path in the vessel.
	WithFiles(text string, files []PromptFile) string
	// Deliver starts or wakes the chat's vessel with prompt and files and names it ("" when none
	// could start); a running or sleeping one queues them for its own session.
	Deliver(ctx context.Context, chat InboundChat, prompt string, files []PromptFile) (string, error)
}
