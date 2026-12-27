package moduleapi

import (
	"context"
	"errors"
)

// ChannelChat is one chat of a channel's source, as core resolved it.
type ChannelChat struct {
	// ID is chats.id; "" when core found the chat only on its vessel, before or without a row.
	ID          string
	Source      string
	ExternalKey string
	// Ref is the session the chat runs in; ChatPoint.ImageLink publishes for its vessel's owner.
	Ref ChatRef
}

// Channel carries the chats of one source (chats.source) to wherever they live outside the dashboard.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type Channel interface {
	// Reply posts an agent's reply; the channel turns the images it can link into its own form.
	Reply(ctx context.Context, chat ChannelChat, text string) error
	// Notify posts a short ping from Poseidon itself: a question waiting, a PR merged or failing.
	Notify(ctx context.Context, chat ChannelChat, text string) error
	// Link is the URL that opens chat where it lives, "" for none.
	Link(chat ChannelChat) string
	// AcceptsDashboard answers, index-aligned, whether the dashboard may send into each chat,
	// its replies then staying there; one call per page of chats.
	AcceptsDashboard(ctx context.Context, chats []ChannelChat) ([]bool, error)
}

// ChannelPoint is where a module claims the chat source it carries.
type ChannelPoint interface {
	// Claim makes ch the one channel of source. Provision only, once per module; a source another
	// claimed, or one core keeps ("dashboard"), fails the module.
	Claim(source string, ch Channel)
}

// DashboardSource is the chats.source of core's own dashboard chats, which no channel may claim.
const DashboardSource = "dashboard"

// ErrNoChannel is a call for a chat whose source no running channel claims.
var ErrNoChannel = errors.New("moduleapi: no running channel carries this chat's source")
