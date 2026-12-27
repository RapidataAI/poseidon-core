package modhost

import (
	"context"
	"errors"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Conversations() moduleapi.ConversationPoint {
	mh.useSeam(moduleapi.SeamConversations)
	if c := mh.h.svc.Conversations; c != nil {
		return ctxStrippedConversations{inner: c}
	}
	return noConversations{}
}

type ctxStrippedConversations struct{ inner moduleapi.ConversationPoint }

func (c ctxStrippedConversations) Start(ctx context.Context, p moduleapi.Person) (string, error) {
	return c.inner.Start(ctxutil.WithoutValues(ctx), p)
}

func (c ctxStrippedConversations) Open(ctx context.Context, ref moduleapi.ChatRef, p moduleapi.Person, prompt string) (string, error) {
	return c.inner.Open(ctxutil.WithoutValues(ctx), ref, p, prompt)
}

func (c ctxStrippedConversations) Detach(ctx context.Context, chatID string) (bool, error) {
	return c.inner.Detach(ctxutil.WithoutValues(ctx), chatID)
}

// errNoConversations is every call on a host main gave no ConversationPoint (tests only).
var errNoConversations = errors.New("modhost: no conversation point configured")

type noConversations struct{}

func (noConversations) Start(context.Context, moduleapi.Person) (string, error) {
	return "", errNoConversations
}

func (noConversations) Open(context.Context, moduleapi.ChatRef, moduleapi.Person, string) (string, error) {
	return "", errNoConversations
}

func (noConversations) Detach(context.Context, string) (bool, error) {
	return false, errNoConversations
}
