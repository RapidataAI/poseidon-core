// Package chatapi is what a chat platform's module offers every other module: the Messenger
// that posts as its bot. Slack, Teams, Discord or Google Chat each implement it the same way.
package chatapi

import (
	"context"
	"errors"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// MessengerService is the shared name a chat platform's module offers its Messenger under; the
// module listed first in the gateway's registry holds it, and any module may use it.
const MessengerService = moduleapi.ChatMessengerService

// Messenger posts as the deployment's chat bot, on whichever platform offers it.
type Messenger interface {
	// DirectMessage sends text to the account the platform's directory verifies as email's; it fails
	// without one, never falling back to a display-name match.
	DirectMessage(ctx context.Context, email, text string) error
	// PostToSpace posts text into a group space (a Slack or Teams channel, a Google Chat space) on
	// the platform's post allowlist, by its id or a display name naming exactly one; else it fails.
	PostToSpace(ctx context.Context, space, text string) error
}

// ErrOff is every message while no module offers a Messenger.
var ErrOff = errors.New("chatapi: no chat module offers a messenger")

// None is the Messenger of a deployment without a chat module: it delivers nothing.
type None struct{}

// DirectMessage implements Messenger.
func (None) DirectMessage(context.Context, string, string) error { return ErrOff }

// PostToSpace implements Messenger.
func (None) PostToSpace(context.Context, string, string) error { return ErrOff }

// Offer publishes m as the deployment's Messenger, from a chat module's Provision.
func Offer(services moduleapi.ServicePoint, m Messenger) { service.Offer(services, m) }

var service = moduleapi.ServiceKey[Messenger]{Name: MessengerService}

// offered is the Messenger offered now, None while none is.
func offered(services moduleapi.ServicePoint) Messenger {
	if m, ok := service.Use(services); ok {
		return m
	}
	return None{}
}

// Of is the Messenger for a caller that only sends; it looks the offer up on each message, which
// resolves only once Mount is over, and is None while no chat module offers one.
func Of(services moduleapi.ServicePoint) Messenger { return lookup{services} }

type lookup struct{ services moduleapi.ServicePoint }

func (l lookup) DirectMessage(ctx context.Context, email, text string) error {
	return offered(l.services).DirectMessage(ctx, email, text)
}

func (l lookup) PostToSpace(ctx context.Context, space, text string) error {
	return offered(l.services).PostToSpace(ctx, space, text)
}
