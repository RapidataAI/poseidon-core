package prlink

import (
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// Core is what core's reactions to version-control events are built from.
type Core struct {
	Bus               *vcsbus.Bus
	Router            *vessel.Router
	SessionBaseDomain string
	Stream            Deliverer // wakes a sleeping pod, then injects
	Channels          *extpoints.Channels
	ChatStore         *chatstore.Store
	ChatKey           ChatKey
	Settled           SettledLines
	Hints             moduleapi.PRHintsFunc
}

// SubscribeCore subscribes core's reactions to the events a provider module publishes.
func SubscribeCore(c Core) {
	c.Bus.OnPR(LinkPR(c.Router, c.SessionBaseDomain, c.Bus,
		NotifyMerged(c.Router, c.Stream, c.Channels, c.ChatStore, c.ChatKey, c.Settled)))
	c.Bus.OnPush(LinkPush(c.Router))
	c.Bus.OnReview(DeliverReview(c.Router, c.Stream, c.ChatStore, c.Hints))
	c.Bus.OnReadyForReview(RecordReadyForReview(c.Router, c.ChatStore))
	c.Bus.OnComment(DeliverComment(c.Router, c.Stream, c.ChatStore, c.Hints))
}
