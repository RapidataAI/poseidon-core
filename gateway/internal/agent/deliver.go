// Package agent delivers prompts from core's own entry points into a vessel's sessions.
package agent

import (
	"context"

	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// Service delivers prompts into vessels through the Router.
type Service struct {
	Router *vessel.Router
}

// DeliverToVessel hands a prompt to the selected agent session in the named
// vessel without a chat request attached. It is the non-chat counterpart to
// a channel's inbound delivery, used by GitHub PR webhooks to return updates to the conversation
// that opened the PR. An empty session key targets the vessel's default chat.
//
// It appends to the delivery queue: EnqueuePanePrompt stamps
// LastActivityTime to wake a slept pod and the operator drains the queue once the
// pod is up, with no readiness wait, so a cold start can't outrun the webhook task's deadline.
func (s *Service) DeliverToVessel(ctx context.Context, vesselName, sessionKey, prompt string) error {
	return s.Router.EnqueuePanePrompt(ctx, vesselName, sessionKey, prompt, "review")
}
