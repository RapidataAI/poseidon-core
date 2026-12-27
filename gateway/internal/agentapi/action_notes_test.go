package agentapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

func serveNoted(t *testing.T, n *ActionNotes, route string, h http.HandlerFunc, method, target, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, vesForked("ves-notes", "secret", "chat-notes")))
	w := httptest.NewRecorder()
	n.Wrap(route, h).ServeHTTP(w, r)
	return w
}

func TestActionNotes_PostsOnlyAfterASuccessfulWrite(t *testing.T) {
	rec := &fakeActions{}
	n := &ActionNotes{Chats: rec}
	resize := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if status != http.StatusOK {
				http.Error(w, "nope", status)
				return
			}
			writeJSON(w, http.StatusOK, ResizeResponse{OldSizeGi: 5, NewSizeGi: 10, MaxSizeGi: 50})
		}
	}
	session := map[string]string{SessionHeader: "chat-notes"}

	serveNoted(t, n, "/agent/resize", resize(http.StatusBadRequest), http.MethodPost, "/agent/resize", `{"size_gi":10}`, session)
	serveNoted(t, n, "/agent/resize", resize(http.StatusOK), http.MethodGet, "/agent/resize", "", session)
	if len(rec.got) != 0 {
		t.Fatalf("a failed write or a read posted %+v", rec.got)
	}
	w := serveNoted(t, n, "/agent/resize", resize(http.StatusOK), http.MethodPost, "/agent/resize", `{"size_gi":10}`, session)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"new_size_gi":10`) {
		t.Fatalf("the response must reach the agent unchanged: %d %s", w.Code, w.Body)
	}
	if len(rec.got) != 1 || rec.got[0].key != chatstore.SourceDashboard+"|chat-notes" ||
		rec.got[0].text != "Grew this session's disk from 5 Gi to 10 Gi (cap 50 Gi)." {
		t.Fatalf("got %+v", rec.got)
	}
}

func TestActionNotes_HandlerReadsTheWholeBody(t *testing.T) {
	n := &ActionNotes{Chats: &fakeActions{}}
	big := strings.Repeat("x", 3*actionCaptureBytes)
	var got int
	serveNoted(t, n, "/agent/resize", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = len(b)
		w.WriteHeader(http.StatusCreated)
	}, http.MethodPost, "/agent/resize", big, nil)
	if got != len(big) {
		t.Fatalf("handler read %d of %d bytes", got, len(big))
	}
}

func TestActionNotes_RepeatsStayQuietInsideTheWindow(t *testing.T) {
	rec := &fakeActions{}
	now := time.Unix(0, 0)
	n := &ActionNotes{Chats: rec, now: func() time.Time { return now }}
	describe := func(c ActionCall) (string, chatstore.MsgAction, bool) {
		name := c.Query.Get("name")
		return "Recomposed " + name, chatstore.MsgAction{Kind: "mod.recompose", Ref: name}, true
	}
	recompose := n.WrapDescriber(describe, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	call := func(name string) {
		r := httptest.NewRequest(http.MethodPost, "/agent/mod?name="+name, nil)
		r.Header.Set(SessionHeader, "chat-notes")
		r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, vesForked("ves-notes", "secret", "chat-notes")))
		recompose.ServeHTTP(httptest.NewRecorder(), r)
	}
	for _, name := range []string{"env1", "env1", "env2"} {
		call(name)
	}
	now = now.Add(actionRepeatWindow)
	call("env1")
	if len(rec.got) != 3 {
		t.Fatalf("want env1, env2, then env1 again after the window; got %+v", rec.got)
	}
}

func TestActionNotes_SessionKeyFallsBackToTheBody(t *testing.T) {
	rec := &fakeActions{}
	n := &ActionNotes{Chats: rec}
	describe := func(ActionCall) (string, chatstore.MsgAction, bool) {
		return "Created a doc.", chatstore.MsgAction{Kind: "doc.create", URL: "/docs/r1"}, true
	}
	r := httptest.NewRequest(http.MethodPost, "/agent/doc", strings.NewReader(`{"title":"Agent action notes","sessionKey":"chat-notes"}`))
	r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, vesForked("ves-notes", "secret", "chat-notes")))
	n.WrapDescriber(describe, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if len(rec.got) != 1 || rec.got[0].key != chatstore.SourceDashboard+"|chat-notes" ||
		rec.got[0].action.URL != "/docs/r1" {
		t.Fatalf("got %+v", rec.got)
	}
}

func TestActionNotes_ModuleDescriberAndInHandlerPost(t *testing.T) {
	rec := &fakeActions{}
	n := &ActionNotes{Chats: rec}
	describe := func(c ActionCall) (string, chatstore.MsgAction, bool) {
		id := c.Query.Get("id")
		return "Edited " + id, chatstore.MsgAction{Kind: "mod.edit", Ref: id}, id != ""
	}
	r := httptest.NewRequest(http.MethodPost, "/agent/mod?id=m1", strings.NewReader(`{}`))
	r.Header.Set(SessionHeader, "chat-notes")
	v := vesForked("ves-notes", "secret", "chat-notes")
	v.Annotations[vessel.ChatSessionAnnotationPrefix+"chat-named"] = chatsession.DashboardChatSpace + "|chat-named"
	r = r.WithContext(context.WithValue(r.Context(), vesselContextKey{}, v))
	n.WrapDescriber(describe, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Post(r, "", "Posted by the handler", chatstore.MsgAction{Kind: "mod.own"})
		n.Post(r, "chat-named", "Posted to the chat the body named", chatstore.MsgAction{Kind: "mod.own"})
	})).ServeHTTP(httptest.NewRecorder(), r)
	if len(rec.got) != 3 || rec.got[0].text != "Posted by the handler" || rec.got[0].key != chatstore.SourceDashboard+"|chat-notes" ||
		rec.got[1].key != chatstore.SourceDashboard+"|chat-named" ||
		rec.got[2].text != "Edited m1" || rec.got[2].key != chatstore.SourceDashboard+"|chat-notes" {
		t.Fatalf("got %+v", rec.got)
	}
}

func TestWrap_PanicsOnAnUndescribedRoute(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic for a route without a describer")
		}
	}()
	(&ActionNotes{}).Wrap("/agent/nope", http.NotFoundHandler())
}

func TestDescribers(t *testing.T) {
	for _, tc := range []struct {
		route, method, path, body, resp string
		want                            string
		wantNone                        bool
	}{
		{route: "/agent/resize", resp: `{"old_size_gi":10,"new_size_gi":10,"max_size_gi":50}`, wantNone: true},
		{route: "/agent/secrets/", method: http.MethodPut, path: "/agent/secrets/FAL_KEY", body: `{"value":"sk-very-secret"}`,
			resp: `{"hint":"sk-…ret","layer":"user","actingAs":"riley@example.com"}`, want: "Set secret `FAL_KEY` on the user layer for riley@example.com."},
		{route: "/agent/pr/open", body: `{"repo":"example-org/poseidon","title":"feat(chat): notes"}`,
			resp: `{"url":"https://github.com/example-org/poseidon/pull/7","number":7,"draft":true}`,
			want: "Opened draft PR [example-org/poseidon#7](https://github.com/example-org/poseidon/pull/7): feat(chat): notes"},
		{route: "/agent/pr/watch", body: `{"repo":"example-org/poseidon","number":7}`,
			resp: `{"repo":"example-org/poseidon","number":7,"url":"https://github.com/example-org/poseidon/pull/7","watching":true}`,
			want: "Watching [example-org/poseidon#7](https://github.com/example-org/poseidon/pull/7) for updates."},
		{route: "/agent/pr/watch", body: `{"repo":"example-org/poseidon","number":7}`,
			resp: `{"repo":"example-org/poseidon","number":7,"watching":false,"alreadyOwner":true}`, wantNone: true},
		{route: "/agent/pr/watch", method: http.MethodDelete, body: `{"repo":"example-org/poseidon","number":7}`,
			want: "Stopped watching example-org/poseidon#7."},
		{route: "/agent/sidebar/rules", method: http.MethodPut, resp: `{"warnings":[]}`, want: "Saved your sidebar rules."},
		{route: "/agent/sidebar/rules", method: http.MethodPut, resp: `{"warnings":["me: line 2: no section x (skipped)"]}`,
			want: "Saved your sidebar rules, with 1 warning(s): lines with a warning do not apply."},
		{route: "/agent/sidebar/rules", method: http.MethodPut, path: "/agent/sidebar/rules?dry=1", wantNone: true},
		{route: "/agent/sidebar/rules", method: http.MethodGet, wantNone: true},
	} {
		if tc.method == "" {
			tc.method = http.MethodPost
		}
		if tc.path == "" {
			tc.path = tc.route
		}
		r := httptest.NewRequest(tc.method, tc.path, nil)
		note, action, ok := NotedRoutes[tc.route](ActionCall{Method: tc.method, Path: r.URL.Path, Query: r.URL.Query(), Body: []byte(tc.body), Resp: []byte(tc.resp)})
		switch {
		case tc.wantNone && ok:
			t.Errorf("%s %s: want no note, got %q", tc.method, tc.path, note)
		case !tc.wantNone && (!ok || note != tc.want):
			t.Errorf("%s %s: note = %q (ok=%v), want %q", tc.method, tc.path, note, ok, tc.want)
		}
		if tc.route == "/agent/pr/open" && action.Label != "Open pull request" {
			t.Errorf("%s: action.Label = %q, want Open pull request", tc.route, action.Label)
		}
		if strings.Contains(note, "sk-very-secret") || strings.Contains(note, "sk-…ret") {
			t.Errorf("%s: a note must never carry a secret's value or hint: %q", tc.route, note)
		}
	}
}
