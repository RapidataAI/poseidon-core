// Package threadsapi is the contract of the threads module: comments a person leaves on what
// another module shows (a PR's diff, a document), each with the replies the chat's agent and
// people write under it. A module Requires "threads" and reaches the Store through Use.
package threadsapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ServiceName is what the threads module offers its Store under.
const ServiceName = ModuleID + ".store"

// ModuleID is the threads module's id, for Manifest.Requires and Uses.
const ModuleID = "threads"

// Who wrote a reply.
const (
	AuthorHuman    = "human"
	AuthorPoseidon = "poseidon"
)

// ErrNotFound is a thread id that names no thread, malformed ids included, or one Resolve finds
// already resolved.
var ErrNotFound = errors.New("threads: thread not found")

// Thread is one comment with its replies, oldest first. Subject names what it is on and belongs to
// the module that opened it ("<module id>:<key>"); Anchor is that module's own JSON for where.
type Thread struct {
	ID          string
	Subject     string
	Anchor      json.RawMessage
	Quote       string
	Body        string
	AuthorEmail string
	AuthorName  string
	// VesselName is the session whose agent may answer; empty lets any.
	VesselName string
	CreatedAt  time.Time
	ResolvedAt *time.Time
	ResolvedBy string
	// Images are the pictures on the comment and on its replies, oldest first.
	Images  []Image
	Replies []Reply
}

// Reply is one answer under a thread.
type Reply struct {
	ID          string
	AuthorKind  string
	AuthorEmail string
	AuthorName  string
	Body        string
	CreatedAt   time.Time
}

// NewThread is what Create stores.
type NewThread struct {
	Subject     string
	Anchor      json.RawMessage
	Quote       string
	Body        string
	AuthorEmail string
	AuthorName  string
	VesselName  string
	Images      []NewImage
}

// Image is a picture a person attached to a thread's comment or to a reply.
type Image struct {
	ID string
	// ReplyID is the reply it was attached to; empty for the thread's own comment.
	ReplyID  string
	Filename string
	Mime     string
}

// NewImage is a picture Create or Reply stores.
type NewImage struct {
	Filename, Mime string
	Data           []byte
}

// Store keeps the threads. Every method takes the caller's context and is safe for concurrent use.
type Store interface {
	Create(ctx context.Context, t NewThread) (Thread, error)
	// List is subject's threads, oldest first, each with its replies; resolved ones only with resolved.
	List(ctx context.Context, subject string, resolved bool) ([]Thread, error)
	// Get is one thread with its replies, resolved or not.
	Get(ctx context.Context, id string) (Thread, error)
	Reply(ctx context.Context, id, kind, email, name, body string) (Reply, error)
	// Resolve closes thread id; by is a person's email, or AuthorPoseidon.
	Resolve(ctx context.Context, id, by string) error
}

// Offer publishes the threads module's Store, from its Provision.
func Offer(services moduleapi.ServicePoint, s Store) { service.Offer(services, s) }

var service = moduleapi.ServiceKey[Store]{Name: ServiceName}

// Pictures is what a Store that keeps pictures adds; a module finds it by type assertion on the Store.
type Pictures interface {
	// ReplyWithImages is Reply carrying images.
	ReplyWithImages(ctx context.Context, id, kind, email, name, body string, images []NewImage) (Reply, []Image, error)
	// Image is the bytes of picture imageID attached to thread id or one of its replies; ErrNotFound otherwise.
	Image(ctx context.Context, id, imageID string) (Image, []byte, error)
}

// Use returns the Store the threads module offers; ok is false while the module is off.
func Use(services moduleapi.ServicePoint) (Store, bool) { return service.Use(services) }

// AwaitsAgent is an open thread whose last word is a person's, so the agent still owes it an answer.
func AwaitsAgent(t Thread) bool {
	if t.ResolvedAt != nil {
		return false
	}
	return len(t.Replies) == 0 || t.Replies[len(t.Replies)-1].AuthorKind != AuthorPoseidon
}
