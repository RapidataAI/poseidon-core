package server

import (
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// newChatPoint is core's chat point; every relay is a module's, declared as it provisions.
func newChatPoint(router *vessel.Router, chats *chatstore.Store, images agentapi.ImageLinker) *agentapi.ChatPoint {
	return &agentapi.ChatPoint{Vessel: router.VesselByName, Rec: chats, Prompts: router, Rows: chats,
		Forks: &agentapi.ChatForks{Sessions: router, Rows: chats}, Images: images, Shares: chats, Uploads: chats}
}
