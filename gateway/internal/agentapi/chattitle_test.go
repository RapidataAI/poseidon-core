package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// fakeChatTitler records SetTitle calls and resolves a single known session key,
// so the handler's resolve→set path can be exercised without a database.
type fakeChatTitler struct {
	knownKey string // ChatIDBySourceKey returns chatID for this external key, else ""
	chatID   string
	gotID    string
	gotTitle string
	calls    int
	replaced []string // ReplaceTitle calls, as "chatID=title"
	unset    []string // SetTitleIfUnset calls, as "source|externalKey=title"
}

func (f *fakeChatTitler) ChatIDBySourceKey(_ context.Context, _, externalKey string) (string, error) {
	if externalKey == f.knownKey {
		return f.chatID, nil
	}
	return "", nil
}

func (f *fakeChatTitler) SetTitle(_ context.Context, chatID, title string) error {
	f.calls++
	f.gotID, f.gotTitle = chatID, title
	return nil
}

func (f *fakeChatTitler) ReplaceTitle(_ context.Context, chatID, title string) error {
	f.replaced = append(f.replaced, chatID+"="+title)
	return nil
}

func (f *fakeChatTitler) SetTitleIfUnset(_ context.Context, source, externalKey, title string) (bool, error) {
	f.unset = append(f.unset, source+"|"+externalKey+"="+title)
	return true, nil
}

func serveTitle(t *testing.T, h *testHarness, handler *ChatTitleHandler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.auth.Middleware(http.HandlerFunc(handler.HandleSetTitle)).ServeHTTP(w, r)
	return w
}

func titleReq(t *testing.T, body any) *http.Request {
	t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/agent/chat/title", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, "host-x")
	return r
}

// A title that cannot land still acks 204, so the pod's fire-and-forget caller never retries: no
// store or router (DB or vessel branch off), an unknown chat, a title blank after sanitizing. A GET is a 405.
func TestChatTitle_AcksWithoutWriting(t *testing.T) {
	get := titleReq(t, nil)
	get.Method = http.MethodGet
	for _, tc := range []struct {
		name  string
		store *fakeChatTitler
		req   *http.Request
		want  int
	}{
		{"store and router off", nil, titleReq(t, ChatTitleRequest{SessionKey: "chat-abc", Title: "Fix the budget cap"}), http.StatusNoContent},
		{"no router, no key", nil, titleReq(t, ChatTitleRequest{Title: "Anything"}), http.StatusNoContent},
		{"unknown chat", &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"},
			titleReq(t, ChatTitleRequest{SessionKey: "chat-missing", Title: "Something"}), http.StatusNoContent},
		{"another vessel's chat", &fakeChatTitler{knownKey: "chat-foreign", chatID: "uuid-2"},
			titleReq(t, ChatTitleRequest{SessionKey: "chat-foreign", Title: "Not yours"}), http.StatusNoContent},
		{"blank title", &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"},
			titleReq(t, ChatTitleRequest{SessionKey: "chat-known", Title: `  "."  `}), http.StatusNoContent},
		{"GET", nil, get, http.StatusMethodNotAllowed},
	} {
		h := newHarness(t, ves("host-x", "host-x-auth"), sec("host-x-auth", "good-token"))
		handler := &ChatTitleHandler{}
		if tc.store != nil {
			handler.ChatStore = tc.store
		}
		if w := serveTitle(t, h, handler, tc.req); w.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d", tc.name, w.Code, tc.want)
		}
		if tc.store != nil && (tc.store.calls != 0 || len(tc.store.unset) != 0 || len(tc.store.replaced) != 0) {
			t.Fatalf("%s: wrote %+v", tc.name, tc.store)
		}
	}
}

func TestChatTitle_PersistsNormalizedTitle(t *testing.T) {
	v := ves("host-x", "host-x-auth")
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-known"] = chatsession.DashboardChatSpace + "|chat-known"
	h := newHarness(t, v, sec("host-x-auth", "good-token"))
	store := &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"}
	handler := &ChatTitleHandler{ChatStore: store}
	// Title arrives with the exact noise the sanitizer should strip.
	r := titleReq(t, ChatTitleRequest{SessionKey: "chat-known", Title: `  "Bump checkout budget cap."  `})
	if w := serveTitle(t, h, handler, r); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if store.calls != 1 {
		t.Fatalf("SetTitle calls = %d, want 1", store.calls)
	}
	if store.gotID != "uuid-1" {
		t.Fatalf("chatID = %q, want uuid-1", store.gotID)
	}
	if store.gotTitle != "Bump checkout budget cap" {
		t.Fatalf("title = %q, want %q", store.gotTitle, "Bump checkout budget cap")
	}
}

// No session key means the pod's default session: the title lands on status.summary (first write
// wins, so a replayed pass keeps the label humans read) and on the vessel's own chat row, never a keyed one.
func TestChatTitle_NoSessionKeyTitlesTheVessel(t *testing.T) {
	dashboard := ves("host-x", "host-x-auth")
	dashboard.Annotations["poseidon.codes/chat-space"] = chatsession.DashboardChatSpace
	titled := ves("host-x", "host-x-auth")
	titled.Status.Summary = "Original title"
	for _, tc := range []struct {
		name, title string
		v           *poseidonv1alpha1.Vessel
		wantSummary string
		wantUnset   []string
	}{
		{"external chat thread", `  "Bump checkout budget cap."  `, ves("host-x", "host-x-auth"), "Bump checkout budget cap",
			[]string{chatsession.UnlabeledSource + "|spaces/ROOM|threads/T=Bump checkout budget cap"}},
		{"dashboard chat keyed by the vessel", "Fix the budget cap", dashboard, "Fix the budget cap", []string{"dashboard|host-x=Fix the budget cap"}},
		{"first write wins", "A second guess", titled, "Original title", []string{chatsession.UnlabeledSource + "|spaces/ROOM|threads/T=Original title"}},
	} {
		h := newHarness(t, tc.v, sec("host-x-auth", "good-token"))
		store := &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"}
		if w := serveTitle(t, h, &ChatTitleHandler{ChatStore: store, Router: h.router}, titleReq(t, ChatTitleRequest{Title: tc.title})); w.Code != http.StatusNoContent {
			t.Fatalf("%s: status = %d, want 204", tc.name, w.Code)
		}
		var got poseidonv1alpha1.Vessel
		if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "host-x"}, &got); err != nil {
			t.Fatalf("get vessel: %v", err)
		}
		if got.Status.Summary != tc.wantSummary || store.calls != 0 || !slices.Equal(store.unset, tc.wantUnset) {
			t.Fatalf("%s: summary %q, SetTitle calls %d, SetTitleIfUnset %v; want %q, 0, %v",
				tc.name, got.Status.Summary, store.calls, store.unset, tc.wantSummary, tc.wantUnset)
		}
	}
}

// A requested retitle overwrites the label of a chat this pod hosts, without the
// touch that would reorder the sidebar.
func TestChatTitle_ReplaceOverwritesOwnChat(t *testing.T) {
	v := ves("host-x", "host-x-auth")
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-known"] = chatsession.DashboardChatSpace + "|chat-known"
	h := newHarness(t, v, sec("host-x-auth", "good-token"))
	store := &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"}
	handler := &ChatTitleHandler{ChatStore: store}
	r := titleReq(t, ChatTitleRequest{SessionKey: "chat-known", Title: "Budget cap rollout", Replace: true})
	if w := serveTitle(t, h, handler, r); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if store.calls != 0 {
		t.Fatalf("SetTitle calls = %d, want 0", store.calls)
	}
	if want := []string{"uuid-1=Budget cap rollout"}; !slices.Equal(store.replaced, want) {
		t.Fatalf("ReplaceTitle calls = %v, want %v", store.replaced, want)
	}
}

// A replace names a session key, so it must be one of the calling pod's own
// dashboard chats — never another pod's.
func TestChatTitle_ReplaceIgnoresForeignChat(t *testing.T) {
	h := newHarness(t, ves("host-x", "host-x-auth"), sec("host-x-auth", "good-token"))
	store := &fakeChatTitler{knownKey: "chat-known", chatID: "uuid-1"}
	handler := &ChatTitleHandler{ChatStore: store}
	r := titleReq(t, ChatTitleRequest{SessionKey: "chat-known", Title: "Not yours", Replace: true})
	if w := serveTitle(t, h, handler, r); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if store.calls != 0 || len(store.replaced) != 0 {
		t.Fatalf("SetTitle calls = %d, ReplaceTitle calls = %v, want none", store.calls, store.replaced)
	}
}

// First write wins only for the opening-prompt pass: a requested retitle of the
// default session replaces the summary and the chat row keyed by the vessel.
func TestChatTitle_ReplaceOverwritesVesselSummary(t *testing.T) {
	v := ves("host-x", "host-x-auth")
	v.Status.Summary = "Original title"
	h := newHarness(t, v, sec("host-x-auth", "good-token"))
	store := &fakeChatTitler{knownKey: "host-x", chatID: "uuid-9"}
	handler := &ChatTitleHandler{ChatStore: store, Router: h.router}
	r := titleReq(t, ChatTitleRequest{Title: "Budget cap rollout", Replace: true})
	if w := serveTitle(t, h, handler, r); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	var got poseidonv1alpha1.Vessel
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "host-x"}, &got); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	if got.Status.Summary != "Budget cap rollout" {
		t.Fatalf("status.summary = %q, want the retitle", got.Status.Summary)
	}
	if want := []string{"uuid-9=Budget cap rollout"}; !slices.Equal(store.replaced, want) {
		t.Fatalf("ReplaceTitle calls = %v, want %v", store.replaced, want)
	}
}

// The title is echoed into gateway logs and the Vessel status, so a credential the agent printed is
// redacted while the host a reader needs stays.
func TestNormalizeChatTitle(t *testing.T) {
	long := make([]byte, 120)
	for i := range long {
		long[i] = 'a'
	}
	cases := []struct{ in, want string }{
		{"  Bump checkout budget cap  ", "Bump checkout budget cap"},
		{`"Quoted title"`, "Quoted title"},
		{"'Single quoted'", "Single quoted"},
		{"Trailing punctuation!!!", "Trailing punctuation"},
		{`Title:`, "Title"},
		{string(long), string(long[:maxChatTitle])},
		{"", ""},
		{`"."`, ""},
	}
	for _, c := range cases {
		if got := normalizeChatTitle(c.in); got != c.want {
			t.Errorf("normalizeChatTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	scrubbed := normalizeChatTitle(`"Fix mongodb+srv://poseidon:hunter2Swordfish@prod-0.mongodb.net/admin"`)
	if strings.Contains(scrubbed, "hunter2Swordfish") || !strings.Contains(scrubbed, "prod-0.mongodb.net") {
		t.Errorf("normalizeChatTitle kept the password or dropped the host: %q", scrubbed)
	}
}
