package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func doSessions(t *testing.T, h *Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	h.HandleSessions(rr, signedRequest(method, path, strings.NewReader("{}")))
	return rr
}

// The action fallback answers every method and verb the way the mux did when each verb
// was its own route: a wrong method is a 405 naming the right one, an unknown verb a 404.
func TestSessionActionRouting(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-r"))
	if err := h.SessionPoints().Declare("ideas", []string{"idea"}); err != nil {
		t.Fatal(err)
	}
	if err := h.SessionPoints().Register("broken", extpoints.Contribution{
		Declared: []string{"wobble"}, Actions: map[string]moduleapi.SessionAction{"wobble": action404},
	}); err != nil {
		t.Fatal(err)
	}
	h.SessionPoints().SetState(func(m string) string {
		return map[string]string{"ideas": extpoints.CodeDisabled, "broken": extpoints.CodeUnavailable}[m]
	})
	cases := []struct {
		method, verb string
		status       int
		allow, body  string
	}{
		{http.MethodGet, "reassign", http.StatusMethodNotAllowed, "POST", "Method Not Allowed\n"},
		{http.MethodGet, "tags", http.StatusMethodNotAllowed, "POST", "Method Not Allowed\n"},
		{http.MethodGet, "frobnicate", http.StatusNotFound, "", "404 page not found\n"},
		{http.MethodPost, "frobnicate", http.StatusNotFound, "", "404 page not found\n"},
		{http.MethodPost, "idea", http.StatusNotFound, "", `{"error":"module_disabled","module":"ideas"}` + "\n"},
		{http.MethodPost, "wobble", http.StatusServiceUnavailable, "", `{"error":"module_unavailable","module":"broken"}` + "\n"},
	}
	for _, tc := range cases {
		rr := doSessions(t, h, tc.method, "/api/sessions/session-r/"+tc.verb)
		if rr.Code != tc.status || rr.Header().Get("Allow") != tc.allow || rr.Body.String() != tc.body {
			t.Errorf("%s %s = %d allow=%q %q, want %d allow=%q %q", tc.method, tc.verb,
				rr.Code, rr.Header().Get("Allow"), rr.Body, tc.status, tc.allow, tc.body)
		}
	}
	if rr := doSessions(t, h, http.MethodPost, "/api/sessions/session-r/tags"); rr.Code != http.StatusOK {
		t.Fatalf("the board's tags action through the registry: %d %s", rr.Code, rr.Body)
	}
}

func action404(w http.ResponseWriter, r *http.Request, _ string) { http.NotFound(w, r) }

// An action sees the caller as its Viewer.
func TestSessionActionSeesTheViewer(t *testing.T) {
	h := newTestHandler(t, taggedVessel("session-v"))
	var got moduleapi.Viewer
	var gotID string
	if err := h.SessionPoints().Register("probe", extpoints.Contribution{
		Declared: []string{"probe"},
		Actions: map[string]moduleapi.SessionAction{"probe": func(w http.ResponseWriter, r *http.Request, id string) {
			got, _ = moduleapi.ViewerFromContext(r.Context())
			gotID = id
			w.WriteHeader(http.StatusNoContent)
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if rr := doSessions(t, h, http.MethodPost, "/api/sessions/session-v/probe"); rr.Code != http.StatusNoContent {
		t.Fatalf("probe = %d", rr.Code)
	}
	if got.Surface != moduleapi.SurfaceDashboard || gotID != "session-v" {
		t.Fatalf("viewer %+v id %q", got, gotID)
	}
}

type scriptedLister struct {
	refs   []moduleapi.CardRef
	ok     bool
	panics bool
	got    []moduleapi.SessionQuery
	ctxV   []moduleapi.Viewer
}

func (l *scriptedLister) List(ctx context.Context, q moduleapi.SessionQuery) ([]moduleapi.CardRef, bool) {
	l.got = append(l.got, q)
	v, _ := moduleapi.ViewerFromContext(ctx)
	l.ctxV = append(l.ctxV, v)
	if l.panics {
		panic("lister panicked")
	}
	return l.refs, l.ok
}

type feedFixture struct {
	h      *Handler
	store  *productitems.Store
	oldest string
}

func liveVessel(name, owner string, created time.Time, conversation bool) *poseidonv1alpha1.Vessel {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon", CreationTimestamp: metav1.NewTime(created)},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: testUserID(owner), OwnerEmail: owner},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning},
	}
	if conversation {
		v.Annotations = map[string]string{chatsession.ChatSpaceAnnotation: chatsession.DashboardChatSpace}
	}
	return v
}

// newFeedFixture is 55 unlinked vessels, an older featured conversation with a chat and
// a work record, and an unlinked conversation; the session point has no lister.
func newFeedFixture(t *testing.T) feedFixture {
	t.Helper()
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	owner := "feed@example.com"
	objs := []client.Object{}
	for i := range 55 {
		objs = append(objs, liveVessel(fmt.Sprintf("session-feed-%02d", i), owner, base.Add(time.Duration(i+10)*time.Minute), false))
	}
	oldest := "session-feed-oldest"
	objs = append(objs, liveVessel(oldest, owner, base, true),
		liveVessel("session-feed-chat", owner, base.Add(time.Minute), true))
	h, _ := newWebTest(t, withoutCoreSeams(), withObjects(objs...))
	store := productitems.New(database)
	chats := chatstore.New(database)
	h.items = store
	withChatStore(h, chats)

	if _, err := store.Track(ctx, productitems.TrackInput{VesselName: oldest, Owner: moduleapi.Person{ID: testUserID(owner), Email: owner}, Title: "oldest"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWorkState(ctx, oldest, "review"); err != nil {
		t.Fatal(err)
	}
	author, err := chats.EnsureUser(ctx, owner, "Feed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chats.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, oldest, "oldest chat"); err != nil {
		t.Fatal(err)
	}
	return feedFixture{h: h, store: store, oldest: oldest}
}

func feedItems(t *testing.T, h *Handler, path string) []map[string]any {
	t.Helper()
	rr := doSessions(t, h, http.MethodGet, path)
	var out struct {
		Items    []map[string]any `json:"items"`
		Continue string           `json:"continue"`
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &out) != nil {
		t.Fatalf("GET %s: %d %s", path, rr.Code, rr.Body)
	}
	if out.Continue != "" {
		t.Fatalf("the core feed is unpaged, got continue=%q", out.Continue)
	}
	return out.Items
}

// With no lister, core serves its own feed: unpaged, so a featured vessel older than
// the 50th is there with its work record and chat; an unlinked conversation is not.
func TestCoreFeedWithoutAListerIntegration(t *testing.T) {
	f := newFeedFixture(t)
	items := feedItems(t, f.h, "/api/sessions")
	if len(items) != 56 {
		t.Fatalf("core feed has %d cards, want 55 unlinked + the featured conversation", len(items))
	}
	last := items[len(items)-1]
	if last["name"] != f.oldest || last["workState"] != "review" || last["hasChat"] != true {
		t.Fatalf("oldest card = %v, want the featured conversation with its work record and chat", last)
	}
	for _, it := range items {
		if it["name"] == "session-feed-chat" {
			t.Fatal("an unlinked conversation reached the core feed")
		}
	}
	if got := feedItems(t, f.h, "/api/sessions?assignee=someone@else"); len(got) != 0 {
		t.Fatalf("?assignee= kept %d cards", len(got))
	}
}

// GET /api/chats carries each chat's vessel, a sleeping plain chat included, and marks a
// chat whose vessel is gone instead of leaving it without state.
func TestChatsCarryTheirLiveStateIntegration(t *testing.T) {
	f := newFeedFixture(t)
	ctx := context.Background()
	asleep := liveVessel("session-feed-asleep", "feed@example.com", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true)
	asleep.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
	if err := f.h.k8s.Create(ctx, asleep); err != nil {
		t.Fatal(err)
	}
	author, err := f.h.chatStore.EnsureUser(ctx, "feed@example.com", "Feed")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{asleep.Name, "session-feed-reaped"} {
		if _, err := f.h.chatStore.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, v, v); err != nil {
			t.Fatal(err)
		}
	}

	var crs poseidonv1alpha1.VesselList
	if err := f.h.k8s.List(ctx, &crs); err != nil {
		t.Fatal(err)
	}
	present := make([]string, 0, len(crs.Items))
	for _, v := range crs.Items {
		present = append(present, v.Name)
	}
	if _, err := f.h.items.SweepGoneVessels(ctx, present); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, c := range listedRows[chatResponse](t, f.h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "feed-sub", "feed@example.com")) {
		switch {
		case c.Live != nil:
			got[c.Vessel] = c.Live.Phase
		case c.HostGone:
			got[c.Vessel] = "gone"
		}
	}
	want := map[string]string{f.oldest: "Running", asleep.Name: "Sleeping", "session-feed-reaped": "gone"}
	if !maps.Equal(got, want) {
		t.Fatalf("chat live state = %v, want %v", got, want)
	}
}

// A lister that declines or panics falls back to the core feed; one that answers is
// asked with the viewer and the live vessels, annotations narrowed to its own keys.
func TestListerFallsBackToTheCoreFeedIntegration(t *testing.T) {
	for _, l := range []*scriptedLister{{ok: false}, {panics: true}} {
		f := newFeedFixture(t)
		if err := f.h.SessionPoints().Register("lister", extpoints.Contribution{Lister: l}); err != nil {
			t.Fatal(err)
		}
		if got := feedItems(t, f.h, "/api/sessions"); len(got) != 56 {
			t.Fatalf("lister ok=%v panics=%v: %d cards, want the core feed", l.ok, l.panics, len(got))
		}
	}

	f := newFeedFixture(t)
	var oldestCR poseidonv1alpha1.Vessel
	if err := f.h.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: f.oldest}, &oldestCR); err != nil {
		t.Fatal(err)
	}
	if oldestCR.Annotations == nil {
		oldestCR.Annotations = map[string]string{}
	}
	const listerAnnotation = "poseidon.codes/lister-tag"
	oldestCR.Annotations[listerAnnotation] = "featured"
	if err := f.h.k8s.Update(context.Background(), &oldestCR); err != nil {
		t.Fatal(err)
	}
	l := &scriptedLister{ok: true, refs: []moduleapi.CardRef{
		{Vessel: f.oldest}, {Vessel: "session-not-live"},
		{Record: &moduleapi.RecordCard{ItemID: "i-1", Title: "a record", Status: "todo",
			CreatedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Extra: map[string]any{"rank": 2, "stolen": true}}},
	}}
	if err := f.h.SessionPoints().Register("lister", extpoints.Contribution{
		Lister: l, Annotations: []string{listerAnnotation},
		Overlays: []moduleapi.SessionOverlay{{Keys: []string{"rank"}, Read: func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			return make([]map[string]any, len(rows)), nil
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	items := feedItems(t, f.h, "/api/sessions?assignee=feed@example.com")
	if len(items) != 2 || items[0]["itemId"] != "i-1" || items[0]["draft"] != true || items[0]["rank"] != float64(2) {
		t.Fatalf("lister cards = %v", items)
	}
	if _, ok := items[0]["stolen"]; ok {
		t.Fatal("a record key the lister's module does not own was kept")
	}
	if items[1]["name"] != f.oldest || items[1]["hasChat"] != true {
		t.Fatalf("live card = %v", items[1])
	}
	q := l.got[0]
	if q.Assignee != "feed@example.com" || l.ctxV[0].Surface != moduleapi.SurfaceDashboard || len(q.Live) != 57 {
		t.Fatalf("query = assignee %q, %d live, ctx viewer %+v", q.Assignee, len(q.Live), l.ctxV[0])
	}
	for _, lv := range q.Live {
		if lv.Name == f.oldest && (!lv.Tracked || !lv.Conversation || lv.Annotations[listerAnnotation] != "featured") {
			t.Fatalf("the featured conversation as the lister sees it: %+v", lv)
		}
	}
}
