package moduletest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Inbound is a fake moduleapi.InboundPoint: chats live in memory by origin, a vessel is named
// on first Host, and every turn, file and delivery is recorded.
type Inbound struct {
	// Live names the vessels Host and Running report live.
	Live map[string]bool
	// NoFiles makes FilesEnabled false and StoreFile fail.
	NoFiles bool
	// Err, when set, is what Host and Deliver return.
	Err error

	mu        sync.Mutex
	chats     map[chatsession.Origin]moduleapi.InboundChat
	files     []moduleapi.PromptFile
	recorded  []InboundTurn
	delivered []InboundTurn
}

// InboundTurn is one turn the module recorded or delivered.
type InboundTurn struct {
	Chat  moduleapi.InboundChat
	Text  string
	Files []moduleapi.PromptFile
}

// WithInbound replaces the default *Inbound fake.
func WithInbound(i moduleapi.InboundPoint) Option { return func(h *Host) { h.inbound = i } }

// Inbound returns the inbound point the module got.
func (h *Host) Inbound() moduleapi.InboundPoint {
	h.useSeam(moduleapi.SeamInbound)
	return h.inbound
}

// Recorded are the turns Record stored, in order.
func (i *Inbound) Recorded() []InboundTurn {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]InboundTurn(nil), i.recorded...)
}

// Delivered are the prompts Deliver handed a vessel, in order.
func (i *Inbound) Delivered() []InboundTurn {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]InboundTurn(nil), i.delivered...)
}

// Open implements moduleapi.InboundPoint.
func (i *Inbound) Open(_ context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	if author.ID == "" {
		return moduleapi.InboundChat{}, errors.New("moduletest: an inbound turn's author needs a users.id")
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.chats == nil {
		i.chats = map[chatsession.Origin]moduleapi.InboundChat{}
	}
	chat, ok := i.chats[origin]
	if !ok {
		chat = moduleapi.InboundChat{Origin: origin, ID: fmt.Sprintf("cht_%d", len(i.chats)+1)}
		i.chats[origin] = chat
	}
	chat.Author, chat.AuthorID = author, author.ID
	return chat, nil
}

// Host implements moduleapi.InboundPoint.
func (i *Inbound) Host(ctx context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	if i.Err != nil {
		return moduleapi.InboundChat{}, i.Err
	}
	chat, err := i.Open(ctx, origin, author)
	if err != nil {
		return chat, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if chat.Vessel == "" {
		chat.Vessel = "ves-" + strings.TrimPrefix(chat.ID, "cht_")
		stored := i.chats[origin]
		stored.Vessel = chat.Vessel
		i.chats[origin] = stored
	}
	chat.Live = i.Live[chat.Vessel]
	return chat, nil
}

// Running implements moduleapi.InboundPoint.
func (i *Inbound) Running(_ context.Context, origin chatsession.Origin) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	chat, ok := i.chats[origin]
	return ok && i.Live[chat.Vessel], nil
}

// FilesEnabled implements moduleapi.InboundPoint.
func (i *Inbound) FilesEnabled() bool { return !i.NoFiles }

// StoreFile implements moduleapi.InboundPoint.
func (i *Inbound) StoreFile(_ context.Context, _ moduleapi.Person, filename, mime string, _ []byte) (moduleapi.PromptFile, error) {
	if i.NoFiles {
		return moduleapi.PromptFile{}, fmt.Errorf("moduletest: no file store")
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	f := moduleapi.PromptFile{ID: fmt.Sprintf("file-%d", len(i.files)+1), Filename: filename, Mime: mime}
	i.files = append(i.files, f)
	return f, nil
}

// Record implements moduleapi.InboundPoint.
func (i *Inbound) Record(_ context.Context, chat moduleapi.InboundChat, text string, files []moduleapi.PromptFile) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.recorded = append(i.recorded, InboundTurn{Chat: chat, Text: text, Files: files})
	return nil
}

// WithFiles implements moduleapi.InboundPoint: one "[file: <id>]" line per file.
func (i *Inbound) WithFiles(text string, files []moduleapi.PromptFile) string {
	for _, f := range files {
		text += "\n[file: " + f.ID + "]"
	}
	return text
}

// Deliver implements moduleapi.InboundPoint.
func (i *Inbound) Deliver(_ context.Context, chat moduleapi.InboundChat, prompt string, files []moduleapi.PromptFile) (string, error) {
	if i.Err != nil {
		return "", i.Err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.delivered = append(i.delivered, InboundTurn{Chat: chat, Text: prompt, Files: files})
	return chat.Vessel, nil
}
