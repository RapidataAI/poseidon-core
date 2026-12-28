package moduleapi

import (
	"context"
	"errors"
)

// ChatAuthors reads who is behind a vessel's chats, for a module that acts with a person's
// own account (an OAuth grant) and must know whose chat asked.
type ChatAuthors interface {
	// Author is who opened the chat sessionKey names on vessel ("" = the vessel's own). ok is
	// false when that is not recorded: the session hosts no chat, or no author.
	Author(ctx context.Context, vessel, sessionKey string) (userID string, ok bool, err error)
	// Recent is that chat's latest messages, oldest first, at most limit (up to 100).
	// ErrNoChat for a session with none.
	Recent(ctx context.Context, vessel, sessionKey string, limit int) ([]ChatTurn, error)
	// Messages pages chat chatID (a chats.id, as TurnEnd.ChatID) after seq afterSeq, oldest first, 1-100; empty past the
	// last or for no such chat, also once the vessel is gone. It checks no access: acting for a person, ask CanOpen first.
	Messages(ctx context.Context, chatID string, afterSeq int64, limit int) ([]ChatTurn, error)
	// ChatID is the chats.id of the chat sessionKey names on vessel; ErrNoChat without one.
	ChatID(ctx context.Context, vessel, sessionKey string) (string, error)
	// CanOpen is whether userID may open chat id as GET /api/chats/{id} decides; false for no such chat.
	CanOpen(ctx context.Context, userID, chatID string) (bool, error)
	// CanSend is whether userID may also act in chat id (author, collaborator, admin); false for a viewer.
	CanSend(ctx context.Context, userID, chatID string) (bool, error)
	// Chat reads chat id (its chats.id or dashboard route id), ungated: the caller authorizes.
	// ErrNoChat when there is no such chat.
	Chat(ctx context.Context, id string) (ChatInfo, error)
	// VesselChats is the id of every chat vessel hosts, also once it is gone.
	VesselChats(ctx context.Context, vessel string) ([]string, error)
	// SharedBeyondOwner is whether anyone but ownerID can drive vessel's agent: a collaborator on
	// one of its chats, or a person who sent it a turn. Such a vessel may not act as owner alone.
	SharedBeyondOwner(ctx context.Context, vessel, ownerID string) (bool, error)
	// ReachesOnly is whether chat chatID is ownerID's on vessel and nobody else can read or post in any chat vessel
	// hosts: no share or view grant, no org visibility, no other author or poster, and not SharedBeyondOwner, which a
	// withdrawn edit share leaves true. Ask it before handing the chat's agent what only ownerID may see; false with
	// every error.
	ReachesOnly(ctx context.Context, chatID, vessel, ownerID string) (bool, error)
	// NameSharers is everyone SharedBeyondOwner counts, as names to show; empty exactly when it is false.
	NameSharers(ctx context.Context, vessel, ownerID string) ([]string, error)
}

// ChatInfo is one chat as ChatAuthors.Chat reads it. Vessel and SessionKey name the session
// that hosts it, also once that vessel is gone; Vessel is "" for a chat no session hosts.
type ChatInfo struct {
	ID, Vessel, SessionKey, AuthorID, Title string
	Archived                                bool
}

// ChatTurn is one message of a chat, as ChatAuthors reads it.
type ChatTurn struct {
	Seq  int64
	Role string // "user", "assistant" or "system"
	// Origin is where a turn came from: "" for the chat's own exchange, "terminal" for a turn
	// typed into the pod (its sender unknown), else the relay it came through (a Turn origin or "vcs").
	Origin string
	// AuthorID and AuthorEmail are the person who sent a user turn; SenderID (when the relay proved
	// their account), SenderEmail and Sender name a relay's sender.
	AuthorID    string
	AuthorEmail string
	SenderEmail string
	SenderID    string
	Sender      string
	Text        string
}

// ErrNoChat is a session with no chat record.
var ErrNoChat = errors.New("moduleapi: the session has no chat record")

// ErrNoUpload is an upload id that names no file the caller uploaded.
var ErrNoUpload = errors.New("moduleapi: no such upload")
