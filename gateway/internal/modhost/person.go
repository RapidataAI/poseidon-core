package modhost

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Person() moduleapi.PersonPoint {
	mh.useSeam(moduleapi.SeamPerson)
	if p := mh.h.svc.Person; p != nil {
		return strippedPerson{inner: p}
	}
	return noPerson{}
}

// strippedPerson hands core only the person the module names, never its request's caller.
type strippedPerson struct{ inner moduleapi.PersonPoint }

func (p strippedPerson) Allowed(ctx context.Context, userID string) error {
	return p.inner.Allowed(ctxutil.WithoutValues(ctx), userID)
}
func (p strippedPerson) Chats(ctx context.Context, userID string, q moduleapi.PersonChatsQuery) (moduleapi.PersonChatPage, error) {
	return p.inner.Chats(ctxutil.WithoutValues(ctx), userID, q)
}
func (p strippedPerson) Search(ctx context.Context, userID, query string, limit int) ([]moduleapi.PersonChat, error) {
	return p.inner.Search(ctxutil.WithoutValues(ctx), userID, query, limit)
}
func (p strippedPerson) Chat(ctx context.Context, userID, chatID string) (moduleapi.PersonChat, error) {
	return p.inner.Chat(ctxutil.WithoutValues(ctx), userID, chatID)
}
func (p strippedPerson) Messages(ctx context.Context, userID, chatID string, afterSeq int64, limit int) ([]moduleapi.ChatTurn, error) {
	return p.inner.Messages(ctxutil.WithoutValues(ctx), userID, chatID, afterSeq, limit)
}
func (p strippedPerson) Inbox(ctx context.Context, userID string) ([]moduleapi.PersonInboxItem, error) {
	return p.inner.Inbox(ctxutil.WithoutValues(ctx), userID)
}
func (p strippedPerson) Prompt(ctx context.Context, userID, chatID, text, client string) error {
	return p.inner.Prompt(ctxutil.WithoutValues(ctx), userID, chatID, text, client)
}
func (p strippedPerson) Answer(ctx context.Context, userID, chatID, questionID string, responses []moduleapi.QuestionResponse, client string) error {
	return p.inner.Answer(ctxutil.WithoutValues(ctx), userID, chatID, questionID, responses, client)
}
func (p strippedPerson) Interrupt(ctx context.Context, userID, chatID string) error {
	return p.inner.Interrupt(ctxutil.WithoutValues(ctx), userID, chatID)
}
func (p strippedPerson) MarkDone(ctx context.Context, userID, chatID string, done bool) error {
	return p.inner.MarkDone(ctxutil.WithoutValues(ctx), userID, chatID, done)
}

// noPerson refuses everyone: a harness without the dashboard acts for nobody.
type noPerson struct{}

func (noPerson) Allowed(context.Context, string) error { return moduleapi.ErrNoAccess }
func (noPerson) Chats(context.Context, string, moduleapi.PersonChatsQuery) (moduleapi.PersonChatPage, error) {
	return moduleapi.PersonChatPage{}, moduleapi.ErrNoAccess
}
func (noPerson) Search(context.Context, string, string, int) ([]moduleapi.PersonChat, error) {
	return nil, moduleapi.ErrNoAccess
}
func (noPerson) Chat(context.Context, string, string) (moduleapi.PersonChat, error) {
	return moduleapi.PersonChat{}, moduleapi.ErrNoAccess
}
func (noPerson) Messages(context.Context, string, string, int64, int) ([]moduleapi.ChatTurn, error) {
	return nil, moduleapi.ErrNoAccess
}
func (noPerson) Inbox(context.Context, string) ([]moduleapi.PersonInboxItem, error) {
	return nil, moduleapi.ErrNoAccess
}
func (noPerson) Prompt(context.Context, string, string, string, string) error {
	return moduleapi.ErrNoAccess
}
func (noPerson) Answer(context.Context, string, string, string, []moduleapi.QuestionResponse, string) error {
	return moduleapi.ErrNoAccess
}
func (noPerson) Interrupt(context.Context, string, string) error      { return moduleapi.ErrNoAccess }
func (noPerson) MarkDone(context.Context, string, string, bool) error { return moduleapi.ErrNoAccess }
