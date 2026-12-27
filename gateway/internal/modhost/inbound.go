package modhost

import (
	"context"
	"errors"
	"fmt"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Inbound is core's inbound seam scoped to the calling module; a host main gave none refuses every turn.
func (mh *moduleHost) Inbound() moduleapi.InboundPoint {
	mh.useSeam(moduleapi.SeamInbound)
	if in := mh.h.svc.Inbound; in != nil {
		return moduleInbound{id: mh.m.man.ID, inner: in, channels: mh.h.svc.Channels}
	}
	return noInbound{}
}

// moduleInbound enforces that a module never targets dashboard chats or another module's claimed source.
type moduleInbound struct {
	id       string
	inner    moduleapi.InboundPoint
	channels *extpoints.Channels
}

func (m moduleInbound) checkOrigin(origin chatsession.Origin) error {
	if origin.Source == moduleapi.DashboardSource {
		return fmt.Errorf("modhost: module %s may not target core source %q", m.id, origin.Source)
	}
	if owner := m.channels.ClaimedOwner(origin.Source); owner != "" && owner != m.id {
		return fmt.Errorf("modhost: module %s may not target source %q owned by %s", m.id, origin.Source, owner)
	}
	return nil
}

func (m moduleInbound) Open(ctx context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	if err := m.checkOrigin(origin); err != nil {
		return moduleapi.InboundChat{}, err
	}
	return m.inner.Open(ctxutil.WithoutValues(ctx), origin, author)
}

func (m moduleInbound) Host(ctx context.Context, origin chatsession.Origin, author moduleapi.Person) (moduleapi.InboundChat, error) {
	if err := m.checkOrigin(origin); err != nil {
		return moduleapi.InboundChat{}, err
	}
	return m.inner.Host(ctxutil.WithoutValues(ctx), origin, author)
}

func (m moduleInbound) Running(ctx context.Context, origin chatsession.Origin) (bool, error) {
	if err := m.checkOrigin(origin); err != nil {
		return false, err
	}
	return m.inner.Running(ctxutil.WithoutValues(ctx), origin)
}

func (m moduleInbound) FilesEnabled() bool { return m.inner.FilesEnabled() }
func (m moduleInbound) StoreFile(ctx context.Context, author moduleapi.Person, filename, mime string, data []byte) (moduleapi.PromptFile, error) {
	return m.inner.StoreFile(ctxutil.WithoutValues(ctx), author, filename, mime, data)
}

func (m moduleInbound) Record(ctx context.Context, chat moduleapi.InboundChat, text string, files []moduleapi.PromptFile) error {
	if err := m.checkOrigin(chat.Origin); err != nil {
		return err
	}
	return m.inner.Record(ctxutil.WithoutValues(ctx), chat, text, files)
}

func (m moduleInbound) WithFiles(text string, files []moduleapi.PromptFile) string {
	return m.inner.WithFiles(text, files)
}

func (m moduleInbound) Deliver(ctx context.Context, chat moduleapi.InboundChat, prompt string, files []moduleapi.PromptFile) (string, error) {
	if err := m.checkOrigin(chat.Origin); err != nil {
		return "", err
	}
	return m.inner.Deliver(ctxutil.WithoutValues(ctx), chat, prompt, files)
}

// errNoInbound is every turn on a host main gave no inbound seam (tests only).
var errNoInbound = errors.New("modhost: no inbound seam configured")

type noInbound struct{}

func (noInbound) Open(context.Context, chatsession.Origin, moduleapi.Person) (moduleapi.InboundChat, error) {
	return moduleapi.InboundChat{}, errNoInbound
}

func (noInbound) Host(context.Context, chatsession.Origin, moduleapi.Person) (moduleapi.InboundChat, error) {
	return moduleapi.InboundChat{}, errNoInbound
}

func (noInbound) Running(context.Context, chatsession.Origin) (bool, error) {
	return false, errNoInbound
}

func (noInbound) FilesEnabled() bool { return false }

func (noInbound) StoreFile(context.Context, moduleapi.Person, string, string, []byte) (moduleapi.PromptFile, error) {
	return moduleapi.PromptFile{}, errNoInbound
}

func (noInbound) Record(context.Context, moduleapi.InboundChat, string, []moduleapi.PromptFile) error {
	return errNoInbound
}

func (noInbound) WithFiles(text string, _ []moduleapi.PromptFile) string { return text }

func (noInbound) Deliver(context.Context, moduleapi.InboundChat, string, []moduleapi.PromptFile) (string, error) {
	return "", errNoInbound
}
