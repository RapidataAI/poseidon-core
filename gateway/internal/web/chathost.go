package web

import (
	"context"
	"log/slog"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// displayHost is the vessel a chat outside the dashboard runs on. A dashboard chat answers "":
// its host, if any, is Vessel.
func displayHost(source, chatVessel string) string {
	if source == chatstore.SourceDashboard {
		return ""
	}
	return chatVessel
}

// channelChat is a chat row as its channel sees it.
func channelChat(id, source, externalKey, vessel string) moduleapi.ChannelChat {
	return moduleapi.ChannelChat{ID: id, Source: source, ExternalKey: externalKey, Ref: moduleapi.ChatRef{Vessel: vessel}}
}

// recordChat is channelChat for a loaded chat record.
func recordChat(rec chatstore.ChatRecord) moduleapi.ChannelChat {
	return channelChat(rec.ID, rec.Source, rec.ExternalKey, rec.Vessel)
}

// detachedChats answers, index-aligned, which chats their channel lets the dashboard send into;
// a channel that fails answers false for its chats.
func (d *deps) detachedChats(ctx context.Context, chats []moduleapi.ChannelChat) []bool {
	detached, err := d.channels.AcceptsDashboard(ctx, chats)
	if err != nil {
		slog.WarnContext(ctx, "chats: a channel's accepts-dashboard failed", "error", err)
	}
	return detached
}

// detachedChat is detachedChats for one chat.
func (d *deps) detachedChat(ctx context.Context, chat moduleapi.ChannelChat) bool {
	return d.detachedChats(ctx, []moduleapi.ChannelChat{chat})[0]
}

// workVessel names the vessel whose board card is this chat's work record: its
// own vessel, or the vessel a chat outside the dashboard runs on. An extra session has none.
func workVessel(source, chatVessel, ownVessel, sessionKey string) string {
	if sessionKey != "" {
		return ""
	}
	if ownVessel != "" {
		return ownVessel
	}
	return displayHost(source, chatVessel)
}

// chatTarget is chatstore.ResolveTarget plus one case: a chat its channel lets the dashboard
// send into (detached) is addressable through its vessel.
func chatTarget(source, externalKey, hostVessel string, detached bool) (target, sessionKey string) {
	if host := displayHost(source, hostVessel); detached && host != "" {
		return host, ""
	}
	return chatstore.ResolveTarget(source, externalKey, hostVessel)
}
