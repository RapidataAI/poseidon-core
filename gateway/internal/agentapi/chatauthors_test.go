package agentapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type authorChats struct {
	author     string
	chatID     string
	idErr      error
	pageErr    error
	msgs       []chatstore.Msg
	keys       []string
	gotLimit   int32
	records    map[string]chatstore.ChatRecord
	grantees   []string
	relayed    bool
	sharedEver bool
	people     map[string]string
}

func (c *authorChats) ChatAuthorBySourceKey(_ context.Context, source, key string) (string, bool, error) {
	c.keys = append(c.keys, source+"|"+key)
	return c.author, c.author != "", nil
}
func (c *authorChats) ChatIDBySourceKey(context.Context, string, string) (string, error) {
	return c.chatID, c.idErr
}
func (c *authorChats) MessagePage(_ context.Context, _ string, _ int64, limit int32) ([]chatstore.Msg, bool, error) {
	c.gotLimit = limit
	return c.msgs, false, c.pageErr
}

func (c *authorChats) MessagesAfter(_ context.Context, _ string, after int64, limit int32) ([]chatstore.Msg, error) {
	c.gotLimit = limit
	var out []chatstore.Msg
	for _, m := range c.msgs {
		if m.Seq > after {
			out = append(out, m)
		}
	}
	return out, c.pageErr
}

func (c *authorChats) ChatIDsOnVessel(context.Context, string) ([]string, error) { return nil, nil }
func (c *authorChats) VesselGranteeIDs(context.Context, string) ([]string, error) {
	return c.grantees, nil
}
func (c *authorChats) VesselHasRelayedTurns(context.Context, string, string) (bool, error) {
	return c.relayed, nil
}
func (c *authorChats) VesselSharedPolicyState(_ context.Context, _ string, ownerID string) (chatstore.SharedPolicyState, error) {
	other := false
	for _, g := range c.grantees {
		if g != ownerID {
			other = true
		}
	}
	return chatstore.SharedPolicyState{Shared: c.sharedEver || c.relayed || other}, nil
}
func (c *authorChats) ChatReachesOnly(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (c *authorChats) UserByID(_ context.Context, id string) (moduleapi.Person, bool, error) {
	name, ok := c.people[id]
	return moduleapi.Person{ID: id, Name: name}, ok, nil
}
func (c *authorChats) ChatByRouteID(_ context.Context, id string) (chatstore.ChatRecord, bool, error) {
	rec, ok := c.records[id]
	return rec, ok, nil
}

func dashboardVessel(name string, sessionKeys ...string) *poseidonv1alpha1.Vessel {
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{
		chatRouterAnnotationSpace: chatsession.DashboardChatSpace,
	}}}
	for _, k := range sessionKeys {
		v.Annotations[vessel.ChatSessionAnnotationPrefix+k] = chatsession.DashboardChatSpace + "|" + k
	}
	return v
}

// The request's own vessel answers without a lookup; any other is looked up.
func TestVesselOfReusesTheAuthenticatedVessel(t *testing.T) {
	var looked []string
	lookup := VesselOf(func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		looked = append(looked, name)
		return dashboardVessel(name), nil
	})
	ctx := WithVessel(context.Background(), dashboardVessel("session-a"))
	if v, _ := lookup(ctx, "session-a"); v == nil || len(looked) != 0 {
		t.Fatalf("own vessel looked up: %v", looked)
	}
	if v, _ := lookup(ctx, "session-b"); v == nil || v.Name != "session-b" || len(looked) != 1 {
		t.Fatalf("other vessel = %v, looked %v", v, looked)
	}
	if v, err := VesselOf(nil)(context.Background(), "session-b"); v != nil || err != nil {
		t.Fatalf("no lookup = %v %v", v, err)
	}
}

func TestChatAuthorsAuthor(t *testing.T) {
	ctx := WithVessel(context.Background(), dashboardVessel("session-a", "chat-2"))
	chats := &authorChats{author: "ana@example.com"}
	a := ChatAuthors{Chats: chats}
	if email, ok, err := a.Author(ctx, "session-a", "chat-2"); email != "ana@example.com" || !ok || err != nil ||
		chats.keys[0] != chatstore.SourceDashboard+"|chat-2" {
		t.Fatalf("Author = %q %v %v (keys %v)", email, ok, err, chats.keys)
	}
	plain := WithVessel(context.Background(), &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "cli-x"}})
	if _, ok, err := a.Author(plain, "cli-x", ""); ok || err != nil {
		t.Fatalf("a vessel hosting no chat = %v %v", ok, err)
	}
	if _, ok, err := a.Author(ctx, "session-gone", ""); ok || err != nil {
		t.Fatalf("an unknown vessel = %v %v", ok, err)
	}
}

func TestChatAuthorsRecent(t *testing.T) {
	ctx := WithVessel(context.Background(), dashboardVessel("session-a"))
	msgs := []chatstore.Msg{{Seq: 1, Role: chatstore.RoleUser, AuthorEmail: "ana@example.com", Text: "hi"},
		{Seq: 2, Role: "assistant", Text: "hello"}, {Seq: 3, Role: chatstore.RoleUser, Origin: chatstore.OriginTerminal, Text: "x"}}
	chats := &authorChats{chatID: "c1", msgs: msgs}
	turns, err := ChatAuthors{Chats: chats}.Recent(ctx, "session-a", "", 1000)
	if err != nil || len(turns) != 3 || chats.gotLimit != maxRecentTurns ||
		turns[0] != (moduleapi.ChatTurn{Seq: 1, Role: "user", AuthorEmail: "ana@example.com", Text: "hi"}) ||
		turns[2].Origin != chatstore.OriginTerminal {
		t.Fatalf("Recent = %+v %v (limit %d)", turns, err, chats.gotLimit)
	}
	plain := WithVessel(context.Background(), &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "cli-x"}})
	idBoom := errors.New("db")
	for name, tc := range map[string]struct {
		ctx    context.Context
		vessel string
		chats  *authorChats
		want   error
	}{
		"no chat hosted":  {plain, "cli-x", &authorChats{chatID: "c1"}, moduleapi.ErrNoChat},
		"no chat row":     {ctx, "session-a", &authorChats{}, moduleapi.ErrNoChat},
		"chat id failure": {ctx, "session-a", &authorChats{idErr: idBoom}, idBoom},
	} {
		if _, err := (ChatAuthors{Chats: tc.chats}).Recent(tc.ctx, tc.vessel, "", 20); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	boom := errors.New("page")
	if _, err := (ChatAuthors{Chats: &authorChats{chatID: "c1", pageErr: boom}}).Recent(ctx, "session-a", "", 20); !errors.Is(err, boom) {
		t.Fatalf("an unreadable chat = %v", err)
	}
	if after, err := (ChatAuthors{Chats: chats}).Messages(context.Background(), "c1", 1, 1000); err != nil || len(after) != 2 ||
		after[0].Seq != 2 || chats.gotLimit != maxRecentTurns {
		t.Fatalf("Messages after 1 = %+v %v (limit %d)", after, err, chats.gotLimit)
	}
}

func TestChatAuthorsChatID(t *testing.T) {
	ctx := WithVessel(context.Background(), dashboardVessel("session-a", "chat-2"))
	if id, err := (ChatAuthors{Chats: &authorChats{chatID: "c1"}}).ChatID(ctx, "session-a", "chat-2"); id != "c1" || err != nil {
		t.Fatalf("ChatID = %q %v", id, err)
	}
	plain := WithVessel(context.Background(), &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "cli-x"}})
	boom := errors.New("db")
	for name, tc := range map[string]struct {
		ctx    context.Context
		vessel string
		chats  *authorChats
		want   error
	}{
		"no chat hosted": {plain, "cli-x", &authorChats{chatID: "c1"}, moduleapi.ErrNoChat},
		"no chat row":    {ctx, "session-a", &authorChats{}, moduleapi.ErrNoChat},
		"lookup failure": {ctx, "session-a", &authorChats{idErr: boom}, boom},
	} {
		if _, err := (ChatAuthors{Chats: tc.chats}).ChatID(tc.ctx, tc.vessel, ""); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestChatAuthorsCanOpen(t *testing.T) {
	chats := &authorChats{records: map[string]chatstore.ChatRecord{"c1": {ID: "c1", AuthorEmail: "ana@example.com"}}}
	grant := func(_ context.Context, email string, rec chatstore.ChatRecord) (bool, error) {
		return email == rec.AuthorEmail, nil
	}
	a := ChatAuthors{Chats: chats, Grant: grant}
	ctx := context.Background()
	for name, tc := range map[string]struct {
		a      ChatAuthors
		email  string
		chatID string
		want   bool
	}{
		"author":   {a, "ana@example.com", "c1", true},
		"stranger": {a, "bo@example.com", "c1", false},
		"no chat":  {a, "ana@example.com", "c2", false},
		"no grant": {ChatAuthors{Chats: chats}, "ana@example.com", "c1", false},
	} {
		if got, err := tc.a.CanOpen(ctx, tc.email, tc.chatID); got != tc.want || err != nil {
			t.Errorf("%s: CanOpen = %v %v, want %v", name, got, err, tc.want)
		}
	}
}

// A chat resolves to the session that hosted it, which needs no live vessel.
func TestChatAuthorsChat(t *testing.T) {
	chats := &authorChats{records: map[string]chatstore.ChatRecord{
		"dedicated": {ID: "c1", AuthorEmail: "ana@example.com", Source: chatstore.SourceDashboard,
			ExternalKey: "session-a", Preview: "fix it"},
		"lounge": {ID: "c2", Source: chatstore.SourceDashboard, ExternalKey: "cht_aaaaaaaaaaaaaa", Vessel: "session-b", Title: "T"},
		"thread": {ID: "c3", Source: "chat_app", ExternalKey: "spaces/S|spaces/S/threads/T", Vessel: "t-0123456789abcd"},
	}}
	a := ChatAuthors{Chats: chats}
	ctx := context.Background()
	for id, want := range map[string]moduleapi.ChatInfo{
		"dedicated": {ID: "c1", Vessel: "session-a", Title: "fix it"},
		"lounge":    {ID: "c2", Vessel: "session-b", SessionKey: "cht_aaaaaaaaaaaaaa", Title: "T"},
		"thread":    {ID: "c3", Vessel: "t-0123456789abcd"},
	} {
		if got, err := a.Chat(ctx, id); got != want || err != nil {
			t.Errorf("%s: Chat = %+v %v, want %+v", id, got, err, want)
		}
	}
	if _, err := a.Chat(ctx, "missing"); !errors.Is(err, moduleapi.ErrNoChat) {
		t.Errorf("missing: err = %v", err)
	}
}

// A session key resolves only to a chat the calling vessel hosts; any other degrades to no chat.
func TestChatSourceKeyOnlyResolvesHostedChats(t *testing.T) {
	external := func(ann map[string]string) *poseidonv1alpha1.Vessel {
		ann[chatRouterAnnotationSpace], ann[chatRouterAnnotationThread] = "spaces/S", "threads/T"
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-gc", Annotations: ann}}
	}
	for name, tc := range map[string]struct {
		v                   *poseidonv1alpha1.Vessel
		key                 string
		wantSource, wantKey string
		wantOK              bool
	}{
		"primary session":            {dashboardVessel("ves-ada"), "", "dashboard", "ves-ada", true},
		"primary by vessel name":     {dashboardVessel("ves-ada"), "ves-ada", "dashboard", "ves-ada", true},
		"registered chat":            {dashboardVessel("ves-ada", "cht_mine"), "cht_mine", "dashboard", "cht_mine", true},
		"another vessel's name":      {dashboardVessel("ves-ada"), "ves-carol", "", "", false},
		"another vessel's chat id":   {dashboardVessel("ves-ada", "cht_mine"), "cht_carol", "", "", false},
		"unlabelled external thread": {external(map[string]string{}), "", "google_chat", "spaces/S|threads/T", true},
		"forged key on external":     {external(map[string]string{}), "ves-carol", "", "", false},
		"labelled external thread":   {external(map[string]string{chatsession.SourceAnnotation: "slack"}), "", "slack", "spaces/S|threads/T", true},
		"keyed external chat":        {external(map[string]string{chatsession.SourceAnnotation: "slack", chatsession.KeyAnnotation: "C123"}), "", "slack", "C123", true},
		"no chat":                    {&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "cli-x"}}, "ves-carol", "", "", false},
	} {
		source, key, ok := chatSourceKey(tc.v, tc.key)
		if source != tc.wantSource || key != tc.wantKey || ok != tc.wantOK {
			t.Errorf("%s: = %q %q %v, want %q %q %v", name, source, key, ok, tc.wantSource, tc.wantKey, tc.wantOK)
		}
		ctx := WithVessel(context.Background(), tc.v)
		chats := &authorChats{author: "carol@example.com", chatID: "chat-1"}
		if _, found, _ := (ChatAuthors{Chats: chats}).Author(ctx, tc.v.Name, tc.key); found != tc.wantOK {
			t.Errorf("%s: Author found = %v, want %v", name, found, tc.wantOK)
		}
		_, recentErr := (ChatAuthors{Chats: chats}).Recent(ctx, tc.v.Name, tc.key, 10)
		if tc.wantOK && recentErr != nil {
			t.Errorf("%s: Recent err = %v, want nil", name, recentErr)
		}
		if !tc.wantOK && !errors.Is(recentErr, moduleapi.ErrNoChat) {
			t.Errorf("%s: Recent err = %v, want ErrNoChat", name, recentErr)
		}
	}
}

func TestChatAuthorsNameSharers(t *testing.T) {
	cases := []struct {
		name  string
		owner string
		chats authorChats
		want  string
	}{
		{name: "only the owner names nobody", owner: "o", chats: authorChats{grantees: []string{"o"}}},
		{name: "a collaborator or past author is named, the owner is not", owner: "o",
			chats: authorChats{grantees: []string{"o", "b", "a"}, people: map[string]string{"a": "Ada", "b": "Bo"}}, want: "Ada|Bo"},
		{name: "an unknown user falls back to the id", owner: "o", chats: authorChats{grantees: []string{"x"}}, want: "user x"},
		{name: "a relayed sender is named generically", owner: "o", chats: authorChats{relayed: true},
			want: "a sender relayed in from outside the dashboard"},
		{name: "previously shared vessel falls back to sticky label", owner: "o", chats: authorChats{sharedEver: true},
			want: "a previous collaborator or owner"},
		{name: "no owner names everyone", chats: authorChats{}, want: "anyone (the vessel has no recorded owner)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ChatAuthors{Chats: &tc.chats}.NameSharers(context.Background(), "v", tc.owner)
			if err != nil || strings.Join(got, "|") != tc.want {
				t.Fatalf("NameSharers = %q (%v), want %q", got, err, tc.want)
			}
			shared, err := ChatAuthors{Chats: &tc.chats}.SharedBeyondOwner(context.Background(), "v", tc.owner)
			if err != nil || shared != (tc.want != "") {
				t.Fatalf("SharedBeyondOwner = %v (%v) disagrees with NameSharers %q", shared, err, got)
			}
		})
	}
}
