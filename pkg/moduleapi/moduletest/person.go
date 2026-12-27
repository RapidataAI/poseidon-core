package moduletest

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// WithPerson serves p behind Host.Person(); without it every call is moduleapi.ErrNoAccess.
func WithPerson(p moduleapi.PersonPoint) Option { return func(h *Host) { h.person = p } }

// Person implements moduleapi.Host.
func (h *Host) Person() moduleapi.PersonPoint {
	h.useSeam(moduleapi.SeamPerson)
	if h.person != nil {
		return h.person
	}
	return refusePerson{}
}

type refusePerson struct{}

func (refusePerson) Allowed(context.Context, string) error { return moduleapi.ErrNoAccess }
func (refusePerson) Chats(context.Context, string, moduleapi.PersonChatsQuery) (moduleapi.PersonChatPage, error) {
	return moduleapi.PersonChatPage{}, moduleapi.ErrNoAccess
}
func (refusePerson) Search(context.Context, string, string, int) ([]moduleapi.PersonChat, error) {
	return nil, moduleapi.ErrNoAccess
}
func (refusePerson) Chat(context.Context, string, string) (moduleapi.PersonChat, error) {
	return moduleapi.PersonChat{}, moduleapi.ErrNoAccess
}
func (refusePerson) Messages(context.Context, string, string, int64, int) ([]moduleapi.ChatTurn, error) {
	return nil, moduleapi.ErrNoAccess
}
func (refusePerson) Inbox(context.Context, string) ([]moduleapi.PersonInboxItem, error) {
	return nil, moduleapi.ErrNoAccess
}
func (refusePerson) Prompt(context.Context, string, string, string, string) error {
	return moduleapi.ErrNoAccess
}
func (refusePerson) Answer(context.Context, string, string, string, []moduleapi.QuestionResponse, string) error {
	return moduleapi.ErrNoAccess
}
func (refusePerson) Interrupt(context.Context, string, string) error { return moduleapi.ErrNoAccess }
func (refusePerson) MarkDone(context.Context, string, string, bool) error {
	return moduleapi.ErrNoAccess
}
