package moduletest

import (
	"context"
	"sync"
)

// Message is one message a module sent: to a person (Email) or into a group space (Space).
type Message struct {
	Email string
	Space string
	Text  string
}

// Messenger is a fake chatapi.Messenger: it records every message and delivers none.
type Messenger struct {
	// Err, when set, is what every call returns, after recording it.
	Err error
	// SpaceErr fails posts into the named spaces only.
	SpaceErr map[string]error

	mu   sync.Mutex
	sent []Message
}

// Sent returns every message so far, failed ones included, in order.
func (m *Messenger) Sent() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.sent...)
}

func (m *Messenger) record(msg Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
}

// DirectMessage implements chatapi.Messenger.
func (m *Messenger) DirectMessage(_ context.Context, email, text string) error {
	m.record(Message{Email: email, Text: text})
	return m.Err
}

// PostToSpace implements chatapi.Messenger.
func (m *Messenger) PostToSpace(_ context.Context, space, text string) error {
	m.record(Message{Space: space, Text: text})
	if m.Err != nil {
		return m.Err
	}
	return m.SpaceErr[space]
}
