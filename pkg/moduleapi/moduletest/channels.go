package moduletest

import (
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type claimedChannel struct {
	source string
	ch     moduleapi.Channel
}

// Channels implements moduleapi.Host; it panics where the gateway would fail the module.
func (h *Host) Channels() moduleapi.ChannelPoint {
	h.useSeam(moduleapi.SeamChannels)
	return testChannels{h}
}

type testChannels struct{ h *Host }

func (c testChannels) Claim(source string, ch moduleapi.Channel) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	switch {
	case c.h.sealed:
		panic("moduletest: a channel claimed outside Provision")
	case ch == nil, strings.TrimSpace(source) == "", source != strings.TrimSpace(source), source == moduleapi.DashboardSource:
		panic("moduletest: channel source " + source + " is blank, untrimmed or core's, or the channel is nil")
	case c.h.channel != nil:
		panic("moduletest: a module claims one channel source")
	}
	c.h.channel = &claimedChannel{source: source, ch: ch}
}

// Channel is the channel the module claimed for source, as core dispatches source's chats to it.
func (h *Host) Channel(source string) (moduleapi.Channel, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.channel == nil || h.channel.source != source {
		return nil, false
	}
	return h.channel.ch, true
}
