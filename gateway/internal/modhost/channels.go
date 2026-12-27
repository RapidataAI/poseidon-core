package modhost

import (
	"context"
	"fmt"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type pendingChannel struct {
	source string
	ch     moduleapi.Channel
}

func (mh *moduleHost) Channels() moduleapi.ChannelPoint {
	mh.useSeam(moduleapi.SeamChannels)
	return moduleChannels{mh}
}

type moduleChannels struct{ mh *moduleHost }

// Claim keeps the channel until Provision returns nil; a taken or core source fails the module.
func (c moduleChannels) Claim(source string, ch moduleapi.Channel) {
	m := c.mh.m
	c.mh.mustProvision("a channel")
	if ch == nil {
		panic("modhost: module " + m.man.ID + " claimed " + source + " with a nil channel")
	}
	if m.channel != nil {
		panic("modhost: module " + m.man.ID + " claims one channel source")
	}
	if err := c.mh.h.svc.Channels.CheckClaim(m.man.ID, source); err != nil {
		panic(fmt.Sprintf("modhost: %v", err))
	}
	m.channel = &pendingChannel{source: source, ch: ch}
}

func (h *Host) commitChannel(m *module) error {
	if m.channel == nil {
		return nil
	}
	return h.svc.Channels.ClaimWithTitle(m.man.ID, m.man.Title, m.channel.source, m.channel.ch)
}

func (c moduleChats) ImageLink(ctx context.Context, ref moduleapi.ChatRef, image string) (string, bool) {
	return c.point().ImageLink(ctx, ref, image)
}
