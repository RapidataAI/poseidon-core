package agentapi

import (
	"context"
	"log/slog"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// chatRouterAnnotationSpace and chatRouterAnnotationThread name the chat a vessel's own session runs.
const (
	chatRouterAnnotationSpace  = chatsession.ChatSpaceAnnotation
	chatRouterAnnotationThread = chatsession.ChatThreadAnnotation
)

// ChatIDs finds a chat's id by its source and external key (chatstore.Store).
type ChatIDs interface {
	ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
}

// StoredChatIDs is chats as ChatIDs, keeping a nil store a nil interface.
func StoredChatIDs(chats *chatstore.Store) ChatIDs {
	if chats == nil {
		return nil
	}
	return chats
}

// sessionChatPair is the chat-space and chat-thread pair v's session replies in: its tagged
// session's, else the vessel's own (chatsession.DashboardChatSpace for a dashboard chat, "" for none).
func sessionChatPair(v *poseidonv1alpha1.Vessel, sessionKey string) (space, thread string, tagged bool) {
	if space, thread, ok := vessel.ChatSessionThread(v, sessionKey); ok {
		return space, thread, true
	}
	return v.Annotations[chatRouterAnnotationSpace], v.Annotations[chatRouterAnnotationThread], false
}

// sessionChannelChat is the chat outside the dashboard that v's session replies in, as its
// channel takes it; ok is false for a dashboard chat or none. A failed id lookup leaves ID "".
func sessionChannelChat(ctx context.Context, ids ChatIDs, v *poseidonv1alpha1.Vessel, sessionKey string) (moduleapi.ChannelChat, bool) {
	sessionKey = strings.TrimSpace(sessionKey)
	space, thread, tagged := sessionChatPair(v, sessionKey)
	if sessionKey != "" && sessionKey != v.Name && !tagged {
		return moduleapi.ChannelChat{}, false
	}
	origin, ok := chatsession.ExternalOrigin(v.Annotations, space, thread)
	if !ok {
		return moduleapi.ChannelChat{}, false
	}
	chat := moduleapi.ChannelChat{Source: origin.Source, ExternalKey: origin.Key,
		Ref: moduleapi.ChatRef{Vessel: v.Name, SessionKey: sessionKey}}
	if ids != nil {
		id, err := ids.ChatIDBySourceKey(ctx, origin.Source, origin.Key)
		if err != nil {
			slog.WarnContext(ctx, "channels: chat id lookup failed", "vessel", v.Name, "source", origin.Source, "error", err)
		}
		chat.ID = id
	}
	return chat, true
}
