package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/attention"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const (
	defaultPersonChats  = 50
	defaultPersonSearch = 20
	maxPersonChats      = 200
	maxPersonMessages   = 100
)

// CorePerson is core's moduleapi.PersonPoint: the dashboard's own operations, run for a person
// whose browser is not in the request.
type CorePerson struct {
	h *sessionsHandler
	// grants judges chats without the admin pass: a client acting for a person sees what was
	// shared with them, never what their admin role alone opens.
	grants *access.Checker
}

// CorePerson is core's half of every module's Person().
func (h *Handler) CorePerson() CorePerson {
	return CorePerson{h: h.sessions, grants: &access.Checker{Chats: h.chatStore, K8s: h.k8s, Namespace: h.namespace}}
}

// Allowed implements moduleapi.PersonPoint.
func (p CorePerson) Allowed(ctx context.Context, userID string) error {
	_, err := p.person(ctx, userID)
	return err
}

// person is userID as the dashboard would sign them in, once Allowed holds.
func (p CorePerson) person(ctx context.Context, userID string) (*auth.User, error) {
	if userID == "" {
		return nil, moduleapi.ErrNoAccess
	}
	u, ok, err := p.h.chatStore.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, moduleapi.ErrNoAccess
	}
	// A failed role lookup is an error to retry, not a refusal.
	switch role, err := p.h.policy().HighestRole(ctx, userID); {
	case err != nil:
		return nil, err
	case !role.Valid():
		return nil, moduleapi.ErrNoAccess
	}
	if err := p.h.maintenance.Check(ctx, userID); err != nil {
		return nil, err
	}
	return &auth.User{ID: userID, Email: u.Email, Name: u.Name}, nil
}

// chat is chatID once userID may use Poseidon and open it, with their grant on it.
func (p CorePerson) chat(ctx context.Context, userID, chatID string) (*auth.User, chatstore.ChatRecord, access.Grant, error) {
	user, err := p.person(ctx, userID)
	if err != nil {
		return nil, chatstore.ChatRecord{}, access.Denied, err
	}
	rec, found, err := p.h.chatStore.ChatByRouteID(ctx, strings.TrimSpace(chatID))
	if err != nil || !found {
		return nil, rec, access.Denied, cmp.Or(err, moduleapi.ErrNoAccess)
	}
	g, err := p.grants.Chat(ctx, userID, rec)
	if err != nil || !g.Allowed() {
		return nil, rec, access.Denied, cmp.Or(err, moduleapi.ErrNoAccess)
	}
	return user, rec, g, nil
}

// Chats implements moduleapi.PersonPoint. The whole list is derived before it is sliced, so a
// parent shows its nested chats' asks whichever page it falls on, as the sidebar shows it.
func (p CorePerson) Chats(ctx context.Context, userID string, q moduleapi.PersonChatsQuery) (moduleapi.PersonChatPage, error) {
	if _, err := p.person(ctx, userID); err != nil {
		return moduleapi.PersonChatPage{}, err
	}
	list, err := p.h.loadChatList(ctx, p.h.viewerFor(ctx, userID), math.MaxInt32, time.Now(), p.grants)
	if err != nil {
		return moduleapi.PersonChatPage{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultPersonChats
	}
	from := min(max(q.Offset, 0), len(list.items))
	to := min(from+min(limit, maxPersonChats), len(list.items))
	page := moduleapi.PersonChatPage{Chats: make([]moduleapi.PersonChat, 0, to-from), More: to < len(list.items)}
	for _, c := range list.items[from:to] {
		page.Chats = append(page.Chats, personChat(c))
	}
	return page, nil
}

// Search implements moduleapi.PersonPoint over the person's own feed.
func (p CorePerson) Search(ctx context.Context, userID, query string, limit int) ([]moduleapi.PersonChat, error) {
	if _, err := p.person(ctx, userID); err != nil {
		return nil, err
	}
	if query = strings.TrimSpace(query); query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultPersonSearch
	}
	hits, err := p.h.chatStore.SearchChats(ctx, userID, query, chatstore.SearchMine, int32(min(limit, maxPersonChats)))
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.PersonChat, 0, len(hits))
	for _, c := range hits {
		out = append(out, moduleapi.PersonChat{ID: c.ID, Title: c.Title, ParentChatID: c.ParentChatID, Mine: c.Mine,
			Completed: c.Completed, CreatedAt: c.CreatedAt, LastActive: c.LastMessageAt, Snippet: c.Snippet})
	}
	return out, nil
}

// Chat implements moduleapi.PersonPoint: the list's row when the chat is in the person's list, so
// both agree, else the chat alone; with the open questions of its own pane.
func (p CorePerson) Chat(ctx context.Context, userID, chatID string) (moduleapi.PersonChat, error) {
	_, rec, g, err := p.chat(ctx, userID, chatID)
	if err != nil {
		return moduleapi.PersonChat{}, err
	}
	now := time.Now()
	viewer := p.h.viewerFor(ctx, userID)
	list, err := p.h.loadChatList(ctx, viewer, math.MaxInt32, now, p.grants)
	if err != nil {
		return moduleapi.PersonChat{}, err
	}
	var row *chatResponse
	for i := range list.items {
		if list.items[i].ID == rec.ID {
			row = &list.items[i]
			break
		}
	}
	if row == nil {
		detail, err := p.h.chatDetail(ctx, userID, rec, g)
		if err != nil {
			return moduleapi.PersonChat{}, err
		}
		items := []chatResponse{detail}
		live := map[string]*poseidonv1alpha1.Vessel{}
		if v, ok := p.vessel(ctx, rec.Vessel); ok {
			live[v.Name] = v
		}
		p.h.attachLive(ctx, viewer, items, nil, live)
		p.h.attachState(ctx, userID, items, now)
		row = &items[0]
	}
	out := personChat(*row)
	out.CanSend = g.Writes()
	if v, ok := p.vessel(ctx, rec.Vessel); ok {
		c, hosted := v.Chat(rec.ID)
		if !hosted {
			return out, nil
		}
		out.WaitingKind = c.WaitingKind
		for _, q := range attention.OpenQuestions(v, v.Annotations[vessel.QuestionDismissAnnotation]) {
			if q.SessionKey == c.Session {
				out.Questions = append(out.Questions, openQuestion(q))
			}
		}
	}
	return out, nil
}

// vessel is the live CR of name; false when it is gone or unreadable.
func (p CorePerson) vessel(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, bool) {
	if name == "" {
		return nil, false
	}
	var v poseidonv1alpha1.Vessel
	if err := p.h.k8s.Get(ctx, client.ObjectKey{Namespace: p.h.namespace, Name: name}, &v); err != nil {
		return nil, false
	}
	return &v, true
}

// Messages implements moduleapi.PersonPoint.
func (p CorePerson) Messages(ctx context.Context, userID, chatID string, afterSeq int64, limit int) ([]moduleapi.ChatTurn, error) {
	_, rec, _, err := p.chat(ctx, userID, chatID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = maxPersonMessages
	}
	msgs, err := p.h.chatStore.MessagesAfter(ctx, rec.ID, afterSeq, int32(min(limit, maxPersonMessages)))
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.ChatTurn, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Turn())
	}
	return out, nil
}

// Inbox implements moduleapi.PersonPoint: the person's own Inbox, each item with the chat that acts on it.
func (p CorePerson) Inbox(ctx context.Context, userID string) ([]moduleapi.PersonInboxItem, error) {
	if _, err := p.person(ctx, userID); err != nil {
		return nil, err
	}
	items := p.h.inboxService().For(ctx, userID, p.h.viewerFor(ctx, userID)).Buckets.Items()
	out := make([]moduleapi.PersonInboxItem, 0, len(items))
	for _, it := range items {
		link := "/inbox"
		if id := cmp.Or(it.ChatID, p.inboxChat(ctx, it)); id != "" {
			link = "/chat/" + id
		}
		out = append(out, moduleapi.PersonInboxItem{Item: it, Link: link})
	}
	return out, nil
}

// inboxChat is the chat route of an item's vessel and pane, which /chat/{route} opens; a question's
// is the chat that asked it, which may not be the vessel's own. "" when the item names no vessel.
func (p CorePerson) inboxChat(ctx context.Context, it moduleapi.InboxItem) string {
	if it.Kind == inbox.KindQuestion {
		if v, ok := p.vessel(ctx, it.Vessel); ok {
			q, asked := attention.LatestQuestion(v, v.Annotations[vessel.QuestionDismissAnnotation])
			if chat, ok := v.ChatOfSession(q.SessionKey); asked && ok {
				return chat
			}
			if chat, _, ok := v.AnyWaiting(); !asked && ok {
				return chat
			}
		}
	}
	return cmp.Or(it.SessionKey, it.Vessel)
}

// turnTarget is chatID's vessel and pane once userID may prompt it from outside the dashboard:
// a step only the person may take there (a plan or dialog to approve, credentials to claim) refuses.
func (p CorePerson) turnTarget(ctx context.Context, userID, chatID string) (*auth.User, *poseidonv1alpha1.Vessel, chatstore.ChatRecord, string, error) {
	user, rec, g, err := p.chat(ctx, userID, chatID)
	if err != nil {
		return nil, nil, rec, "", err
	}
	if !g.Writes() {
		return nil, nil, rec, "", moduleapi.ErrViewOnly
	}
	if p.h.router == nil || rec.Vessel == "" {
		return nil, nil, rec, "", fmt.Errorf("%w: the chat has no session to continue", moduleapi.ErrNeedsDashboard)
	}
	var v poseidonv1alpha1.Vessel
	if err := p.h.k8s.Get(ctx, client.ObjectKey{Namespace: p.h.namespace, Name: rec.Vessel}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, nil, rec, "", fmt.Errorf("%w: the session expired; restore it in the dashboard", moduleapi.ErrNeedsDashboard)
		}
		return nil, nil, rec, "", err
	}
	if vesselspec.NeedsOwnerCredential(&v) {
		return nil, nil, rec, "", fmt.Errorf("%w: the session waits on its new owner's credentials", moduleapi.ErrNeedsDashboard)
	}
	if vesselspec.CredentialStale(&v) {
		return nil, nil, rec, "", errors.New("the session is restarting to apply new credentials; try again in a minute")
	}
	c, ok := v.Chat(rec.ID)
	if !ok {
		return nil, nil, rec, "", fmt.Errorf("%w: the session no longer runs this chat; restore it in the dashboard",
			moduleapi.ErrNeedsDashboard)
	}
	switch c.WaitingKind {
	case poseidonv1alpha1.WaitKindPlan, poseidonv1alpha1.WaitKindDialog:
		return nil, nil, rec, "", fmt.Errorf("%w: the agent waits on a %s only the person approves", moduleapi.ErrNeedsDashboard, c.WaitingKind)
	}
	return user, &v, rec, c.Session, nil
}

// Prompt implements moduleapi.PersonPoint.
func (p CorePerson) Prompt(ctx context.Context, userID, chatID, text, via string) error {
	if text = strings.TrimSpace(text); text == "" {
		return errors.New("an empty prompt")
	}
	user, v, rec, pane, err := p.turnTarget(ctx, userID, chatID)
	if err != nil {
		return err
	}
	err = p.h.promptChat(ctx, v, rec.ID, pane, text, nil,
		chatTurnBy{user: user, origin: chatstore.OriginMCP, sender: via, source: "mcp"})
	return personError(err)
}

// Answer implements moduleapi.PersonPoint; a relayed dialog stays the dashboard's.
func (p CorePerson) Answer(ctx context.Context, userID, chatID, questionID string, responses []moduleapi.QuestionResponse, via string) error {
	user, v, rec, pane, err := p.turnTarget(ctx, userID, chatID)
	if err != nil {
		return err
	}
	var pq *poseidonv1alpha1.VesselPendingQuestion
	for _, q := range attention.OpenQuestions(v, v.Annotations[vessel.QuestionDismissAnnotation]) {
		if q.ID == questionID && q.SessionKey == pane {
			pq = &q
			break
		}
	}
	if pq == nil {
		return moduleapi.ErrQuestionGone
	}
	if pq.Dialog {
		return fmt.Errorf("%w: a tool permission or plan is answered in the dashboard", moduleapi.ErrNeedsDashboard)
	}
	if len(responses) != len(pq.Questions) {
		return fmt.Errorf("%w: it has %d parts", moduleapi.ErrInvalidAnswer, len(pq.Questions))
	}
	answers := make([]answerResponse, len(responses))
	for i, r := range responses {
		picked := slices.ContainsFunc(r.Selected, func(s string) bool { return strings.TrimSpace(s) != "" })
		if !picked && strings.TrimSpace(r.Other) == "" {
			return fmt.Errorf("%w: part %d has no choice or text", moduleapi.ErrInvalidAnswer, i+1)
		}
		answers[i] = answerResponse{Selected: r.Selected, Other: r.Other}
	}
	source, chatKey, err := p.h.acceptsDashboardTurn(ctx, v, pane)
	if err != nil {
		return personError(err)
	}
	delivered := formatAnswer(pq, answers)
	if err := p.h.router.EnqueueAnswer(ctx, v.Name, rec.ID, questionID, delivered); err != nil {
		return personError(err)
	}
	p.h.recordChatPromptAs(ctx, chatTurnBy{user: user, origin: chatstore.OriginMCP, sender: via}, source, chatKey, v.Name, delivered, nil)
	return nil
}

// Interrupt implements moduleapi.PersonPoint for exactly chatID, never the vessel's primary chat.
func (p CorePerson) Interrupt(ctx context.Context, userID, chatID string) error {
	_, rec, g, err := p.chat(ctx, userID, chatID)
	if err != nil {
		return err
	}
	if !g.Writes() {
		return moduleapi.ErrViewOnly
	}
	if p.h.router == nil || rec.Vessel == "" {
		return fmt.Errorf("%w: the chat has no session", moduleapi.ErrNeedsDashboard)
	}
	return personError(p.h.router.InterruptChat(ctx, rec.Vessel, rec.ID))
}

// MarkDone implements moduleapi.PersonPoint: the chat's author alone marks it done.
func (p CorePerson) MarkDone(ctx context.Context, userID, chatID string, done bool) error {
	if _, err := p.person(ctx, userID); err != nil {
		return err
	}
	ok, err := p.h.chatStore.SetChatCompletedForOwner(ctx, strings.TrimSpace(chatID), userID, done)
	if err != nil {
		return err
	}
	if !ok {
		return moduleapi.ErrNoAccess
	}
	return nil
}

// personError maps a delivery refusal to the PersonPoint error a module branches on.
func personError(err error) error {
	var refused *channelRefusal
	switch {
	case err == nil:
		return nil
	case errors.Is(err, vessel.ErrQuestionGone):
		return moduleapi.ErrQuestionGone
	case errors.Is(err, vessel.ErrNoChat):
		return fmt.Errorf("%w: the session no longer runs this chat; restore it in the dashboard", moduleapi.ErrNeedsDashboard)
	case kerrors.IsNotFound(err):
		return fmt.Errorf("%w: the session expired; restore it in the dashboard", moduleapi.ErrNeedsDashboard)
	case errors.Is(err, vessel.ErrCredentialsRequired):
		return fmt.Errorf("%w: %s", moduleapi.ErrNeedsDashboard, err)
	case errors.As(err, &refused):
		return fmt.Errorf("%w: %s", moduleapi.ErrNeedsDashboard, refused.message)
	}
	return err
}

func personChat(c chatResponse) moduleapi.PersonChat {
	out := moduleapi.PersonChat{ID: c.ID, Title: cmp.Or(c.Title, c.Preview), ParentChatID: c.ParentChatID,
		State: c.State, Reason: c.StateReason, Mine: c.OwnerEmail == "", CanSend: !c.ViewOnly,
		Completed: c.Completed, Archived: c.Archived, CreatedAt: parseStamp(c.CreatedAt), LastActive: parseStamp(c.LastActive)}
	if c.WaitingOn != nil {
		out.WaitingOn, out.WaitingFor = c.WaitingOn.Who, c.WaitingOn.What
	}
	for _, pr := range c.PRs {
		out.PRs = append(out.PRs, moduleapi.PR{Repo: pr.Repo, Number: pr.Number, State: pr.State, URL: pr.URL})
	}
	return out
}

func openQuestion(q poseidonv1alpha1.VesselPendingQuestion) moduleapi.OpenQuestion {
	out := moduleapi.OpenQuestion{ID: q.ID, Dialog: q.Dialog, AskedAt: q.AskedAt.Time}
	for _, part := range q.Questions {
		qp := moduleapi.QuestionPart{Question: part.Question, Header: part.Header, MultiSelect: part.MultiSelect}
		for _, o := range part.Options {
			qp.Options = append(qp.Options, moduleapi.QuestionOption{Label: o.Label, Description: o.Description, Preview: o.Preview})
		}
		out.Questions = append(out.Questions, qp)
	}
	return out
}

func parseStamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
