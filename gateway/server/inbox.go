package server

import (
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
)

// newInboxRegistry holds the Inbox's sources beside core's own buckets; modules add theirs
// while they provision.
func newInboxRegistry() *inbox.Registry {
	return inbox.NewRegistry()
}
