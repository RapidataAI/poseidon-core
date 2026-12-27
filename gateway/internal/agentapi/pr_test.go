package agentapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// uniqueVesselName derives an RFC-1123 vessel name from the test name: tests share one
// database, and the product item is keyed by vessel name.
func uniqueVesselName(t *testing.T) string {
	t.Helper()
	s := strings.ToLower(t.Name())
	s = strings.NewReplacer("/", "-", "_", "-").Replace(s)
	return "cli-" + s
}

// setupPR mints a uniquely-named, mirrored vessel with the given seed work-state and
// tracked PRs; its auth secret carries "good-token" so servePR authenticates.
func setupPR(t *testing.T, ws moduleapi.WorkState, prs []productitems.PR) (*testHarness, string) {
	t.Helper()
	name := uniqueVesselName(t)
	v := vesWork(name, name+"-auth")
	v.Annotations = map[string]string{vessel.ChatSessionAnnotationPrefix + "chat-fork": chatsession.DashboardChatSpace + "|chat-fork"}
	v.Spec.OwnerID = userRow(t, v.Spec.OwnerEmail)
	h := newHarnessWithDB(t, v, sec(name+"-auth", "good-token"))
	if _, err := h.store.Track(context.Background(), productitems.TrackInput{
		VesselName: name, Owner: moduleapi.Person{ID: v.Spec.OwnerID, Email: v.Spec.OwnerEmail, Name: v.Spec.OwnerName},
	}); err != nil {
		t.Fatalf("mirror %s: %v", name, err)
	}
	// The item outlives the run in the shared DB: reset its PRs, or a prior run's
	// merged PR leaks into this run's derivation.
	if prs == nil {
		prs = []productitems.PR{}
	}
	if err := h.store.SetPRsByVessel(context.Background(), name, prs); err != nil {
		t.Fatalf("seed PRs %s: %v", name, err)
	}
	h.router.SetWorkState(context.Background(), name, ws)
	return h, name
}

// userRow is email's users.id in the test database.
func userRow(t *testing.T, email string) string {
	t.Helper()
	id, err := chatstore.New(dbtest.OpenDB(t)).EnsureUser(context.Background(), email, email)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// vesWork builds a vessel with an owner, without which MirrorVessel no-ops.
func vesWork(name, secretName string) *poseidonv1alpha1.Vessel {
	v := vesNoChat(name, secretName)
	v.Spec.OwnerID, v.Spec.OwnerEmail = name+"@example.com", name+"@example.com"
	v.Spec.OwnerName = "PR Tester"
	return v
}

// readStatus fetches a vessel's work-state + its first PR from the store.
func readStatus(t *testing.T, h *testHarness, name string) (moduleapi.WorkState, *productitems.PR) {
	t.Helper()
	ws, err := h.store.WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("work-state %s: %v", name, err)
	}
	prs := readPRs(t, h, name)
	if len(prs) == 0 {
		return moduleapi.WorkState(ws), nil
	}
	return moduleapi.WorkState(ws), &prs[0]
}

// readPRs fetches a vessel's full PR set from the store.
func readPRs(t *testing.T, h *testHarness, name string) []productitems.PR {
	t.Helper()
	prs, err := h.store.PRsByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("read PRs %s: %v", name, err)
	}
	return prs
}

func servePR(t *testing.T, h *testHarness, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	return servePRWith(t, h, &PRHandler{Router: h.router, Opener: &fakePROpener{info: moduleapi.VCSProviderInfo{ID: "github"}}}, vesselName, body)
}

func servePRWith(t *testing.T, h *testHarness, handler *PRHandler, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandlePR))

	r := httptest.NewRequest(http.MethodPost, "/agent/pr", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, vesselName)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestPR_LinksAndFlipsToReview(t *testing.T) {
	h, name := setupPR(t, moduleapi.WorkBuilding, nil)

	w := servePR(t, h, name, `{"repo":"example-org/poseidon","branch":"fix/x","number":42,"url":"https://github.com/example-org/poseidon/pull/42","sessionKey":"chat-fork"}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", w.Code, w.Body.String())
	}

	state, pr := readStatus(t, h, name)
	if state != moduleapi.WorkReview {
		t.Fatalf("workState = %q, want review", state)
	}
	if pr == nil || pr.Provider != "github" || pr.Repo != "example-org/poseidon" || pr.Number != 42 || pr.Branch != "fix/x" || pr.State != "open" || pr.SessionKey != "chat-fork" || pr.Verified {
		t.Fatalf("pr = %+v, want unverified github repo/poseidon #42 branch fix/x open in chat-fork", pr)
	}
	other := vesWork(name+"-b", name+"-b-auth")
	for _, obj := range []client.Object{other, sec(name+"-b-auth", "good-token")} {
		if err := h.client.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	if w := servePR(t, h, other.Name, `{"repo":"example-org/poseidon","number":42}`); w.Code != http.StatusConflict {
		t.Fatalf("another vessel claiming the PR = %d, want 409", w.Code)
	}
}

func TestPR_RejectsBadBody(t *testing.T) {
	name := uniqueVesselName(t)
	h := newHarness(t, vesWork(name, name+"-auth"), sec(name+"-auth", "good-token"))

	for _, body := range []string{`{"number":1}`, `{"repo":"a/b","number":0}`, `{"repo":"onlyone","number":1}`, `{"repo":"org/..","number":1}`, `not json`,
		`{"repo":"a/b","number":1,"sessionKey":"chat-elsewhere"}`, `{"repo":"a/b","number":1,"url":"javascript:alert(1)"}`,
		`{"repo":"a/b","number":1,"url":"https://evil.example/a/b/pull/1"}`} {
		if w := servePR(t, h, name, body); w.Code != http.StatusBadRequest {
			t.Fatalf("body %q returned %d, want 400", body, w.Code)
		}
	}
}

func TestPR_DoesNotRegressDone(t *testing.T) {
	// A late hook re-fire must not pull a done (all-merged) vessel back to review.
	h, name := setupPR(t, moduleapi.WorkDone, []productitems.PR{
		{Provider: "github", Repo: "a/b", Number: 7, State: "merged"},
	})

	w := servePR(t, h, name, `{"repo":"a/b","number":7,"url":"https://github.com/a/b/pull/7"}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if state, _ := readStatus(t, h, name); state != moduleapi.WorkDone {
		t.Fatalf("workState = %q, want done (no regression)", state)
	}
}

type fakePRChats map[string]chatstore.ChatRecord

func (f fakePRChats) ChatBySourceKey(_ context.Context, source, key string) (chatstore.ChatRecord, bool, error) {
	for _, c := range f {
		if c.Source == source && c.ExternalKey == key {
			return c, true, nil
		}
	}
	return chatstore.ChatRecord{}, false, nil
}

func (f fakePRChats) ChatByRouteID(_ context.Context, id string) (chatstore.ChatRecord, bool, error) {
	c, ok := f[id]
	return c, ok, nil
}

func TestPR_Takeover(t *testing.T) {
	for i, tc := range []struct {
		name      string
		sameOwner bool
		pol       *sharedpolicy.Policy
		want      int
	}{
		{name: "unshared same-owner vessel takes over", sameOwner: true, pol: sharedpolicy.Private(), want: http.StatusNoContent},
		{name: "shared without other-sessions refused takeover", sameOwner: true, pol: sharedpolicy.ForTestShared(), want: http.StatusForbidden},
		{name: "shared with other-sessions takes over", sameOwner: true, pol: sharedpolicy.ForTestShared(sharedpolicy.CapOtherSessions), want: http.StatusNoContent},
		{name: "other owner vessel refused", sameOwner: false, pol: sharedpolicy.Private(), want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prNum := 420 + i
			h, holder := setupPR(t, moduleapi.WorkReview, []productitems.PR{
				{Provider: "github", Repo: "example-org/poseidon", Number: prNum, State: "open"},
			})
			pol := tc.pol
			h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return pol, nil }
			var hv poseidonv1alpha1.Vessel
			if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: holder}, &hv); err != nil {
				t.Fatal(err)
			}
			caller := vesWork(holder+"-caller", holder+"-caller-auth")
			if tc.sameOwner {
				caller.Spec.OwnerID = hv.Spec.OwnerID
				caller.Spec.OwnerEmail = hv.Spec.OwnerEmail
			}
			for _, obj := range []client.Object{caller, sec(holder+"-caller-auth", "good-token")} {
				if err := h.client.Create(context.Background(), obj); err != nil {
					t.Fatal(err)
				}
			}
			handler := &PRHandler{
				Router: h.router,
				Chats:  fakePRChats{},
				Opener: &fakePROpener{info: moduleapi.VCSProviderInfo{ID: "github"}},
			}
			w := servePRWith(t, h, handler, caller.Name, fmt.Sprintf(`{"repo":"example-org/poseidon","number":%d}`, prNum))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestPR_Unlink(t *testing.T) {
	bogus := []productitems.PR{{Provider: "github", Repo: "owner/repo", Number: 123, State: "open"}, {Repo: "a/b", Number: 9, State: "merged"}}
	for _, tc := range []struct {
		name, chat, body string
		want             int
		wantLeft         int
		wantState        moduleapi.WorkState
	}{
		{name: "own", body: `{"repo":"owner/repo","number":123}`, want: http.StatusNoContent, wantLeft: 1, wantState: moduleapi.WorkDone},
		{name: "not linked", body: `{"repo":"owner/repo","number":124}`, want: http.StatusNotFound, wantLeft: 2, wantState: moduleapi.WorkReview},
		{name: "descendant", chat: "cht_grandchild", want: http.StatusNoContent, wantLeft: 1, wantState: moduleapi.WorkDone},
		{name: "sibling", chat: "cht_sibling", want: http.StatusForbidden, wantLeft: 2, wantState: moduleapi.WorkReview},
		{name: "bad body", body: `{"repo":"owner/repo"}`, want: http.StatusBadRequest, wantLeft: 2, wantState: moduleapi.WorkReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			caller := ves(name, name+"-auth")
			caller.Spec.OwnerEmail, caller.Spec.OwnerName = name+"@example.com", "PR Tester"
			caller.Spec.OwnerID = userRow(t, caller.Spec.OwnerEmail)
			h := newHarnessWithDB(t, caller, sec(name+"-auth", "good-token"))
			target := name
			if tc.chat != "" {
				target = name + "-child"
			}
			for _, n := range []string{name, target} {
				if _, err := h.store.Track(context.Background(), productitems.TrackInput{VesselName: n,
					Owner: moduleapi.Person{ID: caller.Spec.OwnerID, Email: caller.Spec.OwnerEmail}}); err != nil {
					t.Fatalf("mirror %s: %v", n, err)
				}
				if err := h.store.SetPRsByVessel(context.Background(), n, bogus); err != nil {
					t.Fatalf("seed PRs %s: %v", n, err)
				}
				h.router.SetWorkState(context.Background(), n, moduleapi.WorkReview)
			}
			author := caller.Spec.OwnerID
			chats := fakePRChats{
				"cht_caller":     {ID: "cht_caller", AuthorID: author, Source: chatsession.UnlabeledSource, ExternalKey: "spaces/ROOM|threads/T", Vessel: name, ParentChatID: "cht_root"},
				"cht_root":       {ID: "cht_root", AuthorID: author, Source: chatstore.SourceDashboard, ExternalKey: "ves-root"},
				"cht_child":      {ID: "cht_child", AuthorID: author, Source: chatstore.SourceDashboard, ExternalKey: "ves-mid", ParentChatID: "cht_caller"},
				"cht_grandchild": {ID: "cht_grandchild", AuthorID: author, Source: chatstore.SourceDashboard, ExternalKey: target, Vessel: target, ParentChatID: "cht_child"},
				"cht_sibling":    {ID: "cht_sibling", AuthorID: author, Source: chatstore.SourceDashboard, ExternalKey: target, Vessel: target, ParentChatID: "cht_root"},
			}
			body := tc.body
			if body == "" {
				body = `{"repo":"owner/repo","number":123,"chat":"` + tc.chat + `"}`
			}
			mux := h.auth.Middleware(http.HandlerFunc((&PRHandler{Router: h.router, Chats: chats}).HandlePR))
			r := httptest.NewRequest(http.MethodDelete, "/agent/pr", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer good-token")
			r.Header.Set(VesselHeader, name)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)

			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.want, w.Body.String())
			}
			if left := readPRs(t, h, target); len(left) != tc.wantLeft {
				t.Fatalf("%s keeps %d PRs, want %d: %+v", target, len(left), tc.wantLeft, left)
			}
			if state, _ := readStatus(t, h, target); state != tc.wantState {
				t.Fatalf("workState = %q, want %q", state, tc.wantState)
			}
		})
	}
}

func TestPR_Watch(t *testing.T) {
	h, owner := setupPR(t, moduleapi.WorkReview, []productitems.PR{
		{Provider: "github", Repo: "example-org/poseidon", Number: 6218, State: "open", URL: "https://github.com/example-org/poseidon/pull/6218", Verified: true},
	})
	ctx := context.Background()
	watcher := vesWork(owner+"-w", owner+"-w-auth")
	watcher.Spec.OwnerID = userRow(t, watcher.Spec.OwnerEmail)
	for _, obj := range []client.Object{watcher, sec(owner+"-w-auth", "good-token")} {
		if err := h.client.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	handler := &PRHandler{Router: h.router, Opener: &fakePROpener{info: moduleapi.VCSProviderInfo{ID: "github"}}}
	serveWatch := func(method, vesselName, body string) *httptest.ResponseRecorder {
		mux := h.auth.Middleware(http.HandlerFunc(handler.HandleWatch))
		r := httptest.NewRequest(method, "/agent/pr/watch", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer good-token")
		r.Header.Set(VesselHeader, vesselName)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	// Owner watching its own PR is an idempotent no-op with alreadyOwner=true.
	if w := serveWatch(http.MethodPost, owner, `{"repo":"example-org/poseidon","number":6218}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"alreadyOwner":true`) {
		t.Fatalf("owner watch = %d %s", w.Code, w.Body.String())
	}
	// Another person's conversation vessel can watch any PR without becoming tracked work.
	if w := serveWatch(http.MethodPost, watcher.Name, `{"repo":"example-org/poseidon","number":6218}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"watching":true`) {
		t.Fatalf("watcher subscribe = %d %s", w.Code, w.Body.String())
	}
	if ws, err := h.store.WorkStateByVessel(ctx, watcher.Name); err != nil || ws != "" {
		t.Fatalf("watching must not turn a conversation into tracked work: state=%q err=%v", ws, err)
	}
	// Watching keeps PVC retention active via VesselsWithOpenPRs.
	openVessels, err := h.store.VesselsWithOpenPRs(ctx)
	if err != nil || !strings.Contains(strings.Join(openVessels, ","), watcher.Name) {
		t.Fatalf("VesselsWithOpenPRs = %v (err=%v), want %s included", openVessels, err, watcher.Name)
	}
	// Bad bodies rejected.
	for _, bad := range []string{`{"repo":"onlyone","number":1}`, `{"repo":"a/b","number":0}`, `{"repo":"a/b","number":1,"url":"https://evil.example/a/b/pull/1"}`} {
		if w := serveWatch(http.MethodPost, watcher.Name, bad); w.Code != http.StatusBadRequest {
			t.Fatalf("bad body %q = %d, want 400", bad, w.Code)
		}
	}
	// DELETE unsubscribes, second DELETE returns 404.
	if w := serveWatch(http.MethodDelete, watcher.Name, `{"repo":"example-org/poseidon","number":6218}`); w.Code != http.StatusNoContent {
		t.Fatalf("unwatch = %d %s, want 204", w.Code, w.Body.String())
	}
	if w := serveWatch(http.MethodDelete, watcher.Name, `{"repo":"example-org/poseidon","number":6218}`); w.Code != http.StatusNotFound {
		t.Fatalf("second unwatch = %d, want 404", w.Code)
	}
}
