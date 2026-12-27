package moduleapi

import "context"

// ConversationPoint starts and binds vessels that only host a conversation (a module's
// authoring session), which are never tracked work (WorkPoint.MarkConversations).
type ConversationPoint interface {
	// Start starts an interactive session- vessel for owner now, with no prompt, chat or
	// tracked work; inject its first prompt through ChatPoint.Inject.
	Start(ctx context.Context, owner Person) (vessel string, err error)
	// Open returns the dashboard chat to names (its SessionKey, or the vessel's own), opening
	// it for owner titled title when there is none. An existing owner keeps their name.
	Open(ctx context.Context, to ChatRef, owner Person, title string) (chatID string, err error)
	// Detach stops tracking vessel's work, leaving its chat and pod; dropped is false when it
	// was not tracked.
	Detach(ctx context.Context, vessel string) (dropped bool, err error)
}
