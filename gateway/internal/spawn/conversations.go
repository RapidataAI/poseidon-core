package spawn

import (
	"context"
	"errors"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// SessionStarter creates an interactive session- vessel and opens chats on it; *vessel.Router is one.
type SessionStarter interface {
	SpawnCliVessel(ctx context.Context, owner moduleapi.Person) (*poseidonv1alpha1.Vessel, error)
	OpenChat(ctx context.Context, vesselName, id, pane, fork string) error
}

// Conversations is core's moduleapi.ConversationPoint.
type Conversations struct {
	Sessions SessionStarter
	Chats    *chatstore.Store
	Items    *productitems.Store
}

var _ moduleapi.ConversationPoint = Conversations{}

// Start implements moduleapi.ConversationPoint.
func (c Conversations) Start(ctx context.Context, owner moduleapi.Person) (string, error) {
	if c.Sessions == nil {
		return "", errors.New("spawn: no session starter configured")
	}
	if strings.TrimSpace(owner.ID) == "" {
		return "", errors.New("spawn: a conversation needs its owner's users.id")
	}
	v, err := c.Sessions.SpawnCliVessel(ctx, owner)
	if err != nil {
		return "", err
	}
	if v == nil {
		return "", errors.New("spawn: the session starter created no vessel")
	}
	return v.Name, nil
}

// Open implements moduleapi.ConversationPoint.
func (c Conversations) Open(ctx context.Context, to moduleapi.ChatRef, owner moduleapi.Person, title string) (string, error) {
	key := strings.TrimSpace(to.SessionKey)
	if key == "" {
		key = strings.TrimSpace(to.Vessel)
	}
	if key == "" {
		return "", errors.New("spawn: a chat needs a vessel or a session key")
	}
	if strings.TrimSpace(owner.ID) == "" {
		return "", errors.New("spawn: a chat needs its owner's users.id")
	}
	id, err := c.Chats.EnsureChatOnVessel(ctx, owner.ID, chatstore.SourceDashboard, key, strings.TrimSpace(to.Vessel), title)
	if err != nil || strings.TrimSpace(to.SessionKey) == "" || strings.TrimSpace(to.Vessel) == "" || c.Sessions == nil {
		return id, err
	}
	return id, c.Sessions.OpenChat(ctx, strings.TrimSpace(to.Vessel), id, key, "")
}

// Detach implements moduleapi.ConversationPoint.
func (c Conversations) Detach(ctx context.Context, vessel string) (bool, error) {
	return c.Items.Untrack(ctx, vessel)
}
