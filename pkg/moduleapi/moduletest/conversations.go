package moduletest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// WithConversations replaces the default *Conversations fake, which opens chats in the
// WithDB database.
func WithConversations(c moduleapi.ConversationPoint) Option {
	return func(h *Host) { h.conversations = c }
}

// Conversations implements moduleapi.Host.
func (h *Host) Conversations() moduleapi.ConversationPoint {
	h.useSeam(moduleapi.SeamConversations)
	return h.conversations
}

// OpenedChat is one chat a module opened through Conversations().Open.
type OpenedChat struct {
	To     moduleapi.ChatRef
	Owner  moduleapi.Person
	Title  string
	ChatID string
}

// Conversations is a fake moduleapi.ConversationPoint: Start starts nothing, Open keys chats in
// memory or (with DB) the test database's chats, and Detach drops what Tracked lists.
type Conversations struct {
	DB *pgxpool.Pool
	// Err, when set, is what every Start returns.
	Err error
	// Tracked are the tracked vessels Detach untracks.
	Tracked map[string]bool

	mu       sync.Mutex
	started  []moduleapi.Person
	opened   []OpenedChat
	chats    map[string]string
	detached []string
}

// Started returns the owners Start started a vessel for, in order.
func (c *Conversations) Started() []moduleapi.Person {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]moduleapi.Person(nil), c.started...)
}

// Opened returns every Open call that answered a chat, in order.
func (c *Conversations) Opened() []OpenedChat {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]OpenedChat(nil), c.opened...)
}

// Detached returns the vessels Detach untracked, in order.
func (c *Conversations) Detached() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.detached...)
}

// Start implements moduleapi.ConversationPoint.
func (c *Conversations) Start(_ context.Context, owner moduleapi.Person) (string, error) {
	if c.Err != nil {
		return "", c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = append(c.started, owner)
	return fmt.Sprintf("session-test%04d", len(c.started)), nil
}

// Open implements moduleapi.ConversationPoint.
func (c *Conversations) Open(ctx context.Context, to moduleapi.ChatRef, owner moduleapi.Person, title string) (string, error) {
	key := strings.TrimSpace(to.SessionKey)
	if key == "" {
		key = strings.TrimSpace(to.Vessel)
	}
	if key == "" {
		return "", errors.New("moduletest: a chat needs a vessel or a session key")
	}
	id, err := c.chat(ctx, key, strings.TrimSpace(to.Vessel), owner, title)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opened = append(c.opened, OpenedChat{To: to, Owner: owner, Title: title, ChatID: id})
	return id, nil
}

func (c *Conversations) chat(ctx context.Context, key, vessel string, owner moduleapi.Person, title string) (string, error) {
	if c.DB == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.chats == nil {
			c.chats = map[string]string{}
		}
		if _, ok := c.chats[key]; !ok {
			c.chats[key] = fmt.Sprintf("00000000-0000-4000-a000-%012x", len(c.chats)+1)
		}
		return c.chats[key], nil
	}
	if owner.ID == "" {
		return "", errors.New("moduletest: a chat needs its owner's users.id")
	}
	var id string
	err := c.DB.QueryRow(ctx, `INSERT INTO public.chats (author_id, source, external_key, title, vessel)
		VALUES ($1, 'dashboard', $2, NULLIF($3, ''), NULLIF($4, ''))
		ON CONFLICT (source, external_key) DO UPDATE SET last_message_at = public.chats.last_message_at
		RETURNING id::text`, owner.ID, key, title, vessel).Scan(&id)
	return id, err
}

// Detach implements moduleapi.ConversationPoint.
func (c *Conversations) Detach(_ context.Context, vessel string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.Tracked[vessel] {
		return false, nil
	}
	delete(c.Tracked, vessel)
	c.detached = append(c.detached, vessel)
	return true, nil
}
