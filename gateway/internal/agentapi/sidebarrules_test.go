package agentapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

func TestSidebarRulesHandler(t *testing.T) {
	const owner, other = "owner-id", "other-id"
	v := vesForked("ves-sidebar", "secret", "chat-own")
	v.Spec.OwnerID = owner
	v.Annotations[chatRouterAnnotationSpace] = chatsession.DashboardChatSpace
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-other"] = chatsession.DashboardChatSpace + "|chat-other"
	v.OpenChat("chat-other", "chat-other")
	chats := &fakeChatAuthors{authors: map[string]string{
		chatstore.SourceDashboard + "|chat-own": owner, chatstore.SourceDashboard + "|chat-other": other,
	}}
	var servedFor string
	h := &SidebarRulesHandler{Chats: chats, Serve: func(w http.ResponseWriter, _ *http.Request, userID string) {
		servedFor = userID
		w.WriteHeader(http.StatusOK)
	}}
	for _, tc := range []struct {
		name, method, session string
		want                  int
		wantFor               string
	}{
		{"owner's chat saves for the owner", http.MethodPut, "chat-own", http.StatusOK, owner},
		{"owner's chat reads", http.MethodGet, "chat-own", http.StatusOK, owner},
		{"another person's chat is refused", http.MethodPut, "chat-other", http.StatusForbidden, ""},
		{"POST is not a method", http.MethodPost, "chat-own", http.StatusMethodNotAllowed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servedFor = ""
			r := httptest.NewRequest(tc.method, "/agent/sidebar/rules", nil)
			r.Header.Set(SessionHeader, tc.session)
			r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, v))
			w := httptest.NewRecorder()
			h.Handle(w, r)
			if w.Code != tc.want || servedFor != tc.wantFor {
				t.Fatalf("%s = %d for %q, want %d for %q (%s)", tc.method, w.Code, servedFor, tc.want, tc.wantFor, w.Body)
			}
		})
	}
}
