package agentapi

import (
	"cmp"
	"context"
	"slices"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// VesselLookup finds a vessel by name; nil and no error when there is none.
type VesselLookup func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)

// VesselOf is lookup, answered from the request's authenticated vessel when it is the one named.
func VesselOf(lookup VesselLookup) VesselLookup {
	return func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		if v := VesselFromContext(ctx); v != nil && v.Name == name {
			return v, nil
		}
		if lookup == nil {
			return nil, nil
		}
		return lookup(ctx, name)
	}
}

// grantChats is the slice of chatstore.Store ChatAuthors reads: who opened a chat and its turns.
type grantChats interface {
	ChatAuthorBySourceKey(ctx context.Context, source, externalKey string) (string, bool, error)
	ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
	MessagePage(ctx context.Context, chatID string, before int64, limit int32) ([]chatstore.Msg, bool, error)
	MessagesAfter(ctx context.Context, chatID string, after int64, limit int32) ([]chatstore.Msg, error)
	ChatByRouteID(ctx context.Context, routeID string) (chatstore.ChatRecord, bool, error)
	ChatIDsOnVessel(ctx context.Context, vessel string) ([]string, error)
	UserByID(ctx context.Context, id string) (moduleapi.Person, bool, error)
	VesselGranteeIDs(ctx context.Context, name string) ([]string, error)
	VesselHasRelayedTurns(ctx context.Context, name, ownerID string) (bool, error)
	VesselSharedPolicyState(ctx context.Context, vessel, ownerID string) (chatstore.SharedPolicyState, error)
	ChatReachesOnly(ctx context.Context, chatID, vessel, ownerID string) (bool, error)
}

// ChatAuthors is core's moduleapi.ChatAuthors over the chat store.
type ChatAuthors struct {
	Chats grantChats
	// Vessel finds a vessel the request did not authenticate; nil knows only that one.
	Vessel VesselLookup
	// Grant is whether userID may open rec, as the chat gate decides; nil lets nobody open one.
	Grant func(ctx context.Context, userID string, rec chatstore.ChatRecord) (bool, error)
	// Sends is whether userID may act in rec beyond reading it; nil lets nobody.
	Sends func(ctx context.Context, userID string, rec chatstore.ChatRecord) (bool, error)
}

var _ moduleapi.ChatAuthors = ChatAuthors{}

const maxRecentTurns = 100

func (c ChatAuthors) source(ctx context.Context, vessel, sessionKey string) (source, key string, ok bool, err error) {
	v, err := VesselOf(c.Vessel)(ctx, vessel)
	if err != nil || v == nil {
		return "", "", false, err
	}
	source, key, ok = chatSourceKey(v, sessionKey)
	return source, key, ok, nil
}

// Author implements moduleapi.ChatAuthors.
func (c ChatAuthors) Author(ctx context.Context, vessel, sessionKey string) (string, bool, error) {
	if c.Chats == nil {
		return "", false, nil
	}
	source, key, ok, err := c.source(ctx, vessel, sessionKey)
	if err != nil || !ok {
		return "", false, err
	}
	return c.Chats.ChatAuthorBySourceKey(ctx, source, key)
}

// Recent implements moduleapi.ChatAuthors.
func (c ChatAuthors) Recent(ctx context.Context, vessel, sessionKey string, limit int) ([]moduleapi.ChatTurn, error) {
	if c.Chats == nil {
		return nil, errUnwired
	}
	source, key, ok, err := c.source(ctx, vessel, sessionKey)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, moduleapi.ErrNoChat
	}
	chatID, err := c.Chats.ChatIDBySourceKey(ctx, source, key)
	if err != nil {
		return nil, err
	}
	if chatID == "" {
		return nil, moduleapi.ErrNoChat
	}
	msgs, _, err := c.Chats.MessagePage(ctx, chatID, 0, int32(min(max(limit, 1), maxRecentTurns)))
	if err != nil {
		return nil, err
	}
	return chatTurnsOf(msgs), nil
}

// Messages implements moduleapi.ChatAuthors.
func (c ChatAuthors) Messages(ctx context.Context, chatID string, afterSeq int64, limit int) ([]moduleapi.ChatTurn, error) {
	if c.Chats == nil {
		return nil, errUnwired
	}
	msgs, err := c.Chats.MessagesAfter(ctx, chatID, afterSeq, int32(min(max(limit, 1), maxRecentTurns)))
	if err != nil {
		return nil, err
	}
	return chatTurnsOf(msgs), nil
}

func chatTurnsOf(msgs []chatstore.Msg) []moduleapi.ChatTurn {
	out := make([]moduleapi.ChatTurn, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Turn())
	}
	return out
}

// ChatID implements moduleapi.ChatAuthors.
func (c ChatAuthors) ChatID(ctx context.Context, vessel, sessionKey string) (string, error) {
	if c.Chats == nil {
		return "", errUnwired
	}
	source, key, ok, err := c.source(ctx, vessel, sessionKey)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", moduleapi.ErrNoChat
	}
	id, err := c.Chats.ChatIDBySourceKey(ctx, source, key)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", moduleapi.ErrNoChat
	}
	return id, nil
}

// CanOpen implements moduleapi.ChatAuthors.
func (c ChatAuthors) CanOpen(ctx context.Context, userID, chatID string) (bool, error) {
	if c.Chats == nil || c.Grant == nil {
		return false, nil
	}
	rec, found, err := c.Chats.ChatByRouteID(ctx, chatID)
	if err != nil || !found {
		return false, err
	}
	return c.Grant(ctx, userID, rec)
}

// CanSend implements moduleapi.ChatAuthors.
func (c ChatAuthors) CanSend(ctx context.Context, userID, chatID string) (bool, error) {
	if c.Chats == nil || c.Sends == nil {
		return false, nil
	}
	rec, found, err := c.Chats.ChatByRouteID(ctx, chatID)
	if err != nil || !found {
		return false, err
	}
	return c.Sends(ctx, userID, rec)
}

// Chat implements moduleapi.ChatAuthors.
func (c ChatAuthors) Chat(ctx context.Context, id string) (moduleapi.ChatInfo, error) {
	if c.Chats == nil {
		return moduleapi.ChatInfo{}, errUnwired
	}
	rec, found, err := c.Chats.ChatByRouteID(ctx, id)
	if err != nil {
		return moduleapi.ChatInfo{}, err
	}
	if !found {
		return moduleapi.ChatInfo{}, moduleapi.ErrNoChat
	}
	host, key := chatHostSession(rec)
	return moduleapi.ChatInfo{ID: rec.ID, Vessel: host, SessionKey: key, AuthorID: rec.AuthorID,
		Title: cmp.Or(rec.Title, rec.Preview), Archived: rec.Archived}, nil
}

// VesselChats implements moduleapi.ChatAuthors.
func (c ChatAuthors) VesselChats(ctx context.Context, vessel string) ([]string, error) {
	if c.Chats == nil {
		return nil, errUnwired
	}
	return c.Chats.ChatIDsOnVessel(ctx, vessel)
}

// SharedBeyondOwner implements moduleapi.ChatAuthors.
func (c ChatAuthors) SharedBeyondOwner(ctx context.Context, vessel, ownerID string) (bool, error) {
	if c.Chats == nil {
		return false, errUnwired
	}
	if ownerID == "" {
		return true, nil
	}
	st, err := c.Chats.VesselSharedPolicyState(ctx, vessel, ownerID)
	return st.Shared, err
}

// ReachesOnly implements moduleapi.ChatAuthors.
func (c ChatAuthors) ReachesOnly(ctx context.Context, chatID, vessel, ownerID string) (bool, error) {
	if c.Chats == nil {
		return false, errUnwired
	}
	return c.Chats.ChatReachesOnly(ctx, chatID, vessel, ownerID)
}

// NameSharers implements moduleapi.ChatAuthors, naming current sharers or falling back to shared_ever.
func (c ChatAuthors) NameSharers(ctx context.Context, vessel, ownerID string) ([]string, error) {
	if c.Chats == nil {
		return nil, errUnwired
	}
	if ownerID == "" {
		return []string{"anyone (the vessel has no recorded owner)"}, nil
	}
	ids, err := c.Chats.VesselGranteeIDs(ctx, vessel)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, id := range ids {
		if id == ownerID {
			continue
		}
		p, _, err := c.Chats.UserByID(ctx, id)
		if err != nil {
			return nil, err
		}
		names = append(names, cmp.Or(p.Name, "user "+id))
	}
	relayed, err := c.Chats.VesselHasRelayedTurns(ctx, vessel, ownerID)
	if err != nil {
		return nil, err
	}
	if relayed {
		names = append(names, "a sender relayed in from outside the dashboard")
	}
	if len(names) == 0 {
		if shared, err := c.SharedBeyondOwner(ctx, vessel, ownerID); err != nil {
			return nil, err
		} else if shared {
			names = append(names, "a previous collaborator or owner")
		}
	}
	slices.Sort(names)
	return names, nil
}
