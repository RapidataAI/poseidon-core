package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/testdb"
)

// The vessel card goes only to an author who is the host vessel's live owner (the CR's, else the
// row's once the CR is gone); hostOwner is the CR's owner only, as access grants it, never also an item.
func TestShareVesselOnlyForLiveOwner(t *testing.T) {
	ctx := context.Background()
	owner, friend, editor := testUserID("sv-owner@example.com"), testUserID("sv-friend@example.com"), testUserID("sv-editor@example.com")
	cr := func(name, ownerID string) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
			Spec: poseidonv1alpha1.VesselSpec{OwnerID: ownerID}}
	}
	h, _ := newWebTest(t, withVessels(cr("ves-sv-live", owner), cr("ves-sv-other", friend)))
	pool, err := testdb.SharedPool(os.Getenv("POSEIDON_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO vessels (name, owner_id) VALUES ('ves-sv-gone', $1), ('ves-sv-gone-friend', $2)`, owner, friend); err != nil {
		t.Fatal(err)
	}
	chatOn := func(t *testing.T, source, key, vessel string) string {
		t.Helper()
		id, err := h.chatStore.EnsureChatOnVessel(ctx, owner, source, key, vessel, key)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	live := chatOn(t, chatstore.SourceDashboard, "ves-sv-live", "ves-sv-live")
	if ok, err := h.chatStore.ShareChatWith(ctx, live, owner, friend, chatstore.ShareCollaborator); err != nil || !ok {
		t.Fatalf("share: %v %v", ok, err)
	}
	if _, err := h.chatStore.AppendText(ctx, chatOn(t, "channel", "sv-thread", "ves-sv-live"), chatstore.RoleUser, editor, "hi"); err != nil {
		t.Fatal(err)
	}
	child := chatOn(t, chatstore.SourceDashboard, "ves-sv-child", "ves-sv-child")
	archived := chatOn(t, chatstore.SourceDashboard, "ves-sv-archived", "ves-sv-archived")
	for _, c := range []string{child, archived} {
		if err := h.chatStore.SetChatParent(ctx, c, live); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE chats SET status = 'archived' WHERE id = $1`, archived); err != nil {
		t.Fatal(err)
	}
	other := chatOn(t, chatstore.SourceDashboard, "ves-sv-other", "ves-sv-other")
	goneFriend := chatOn(t, chatstore.SourceDashboard, "ves-sv-gone-friend", "ves-sv-gone-friend")
	for _, c := range []string{other, goneFriend} {
		if ok, err := h.chatStore.ShareChatWith(ctx, c, owner, friend, chatstore.ShareViewer); err != nil || !ok {
			t.Fatalf("share: %v %v", ok, err)
		}
	}
	for _, tc := range []struct {
		name, caller, chat string
		want               *shareVesselState
		people             int
		hostOwner          string
		items              []string
	}{
		{"the live owner", owner, live, &shareVesselState{Name: "ves-sv-live", Shared: true, ChildVessels: 2}, 1, "", []string{friend}},
		{"a collaborator", friend, live, nil, 0, "", []string{friend}},
		{"the CR's owner with a share lists once, as hostOwner", owner, other, nil, 0, friend, nil},
		{"a non-author gets no hostOwner", friend, other, nil, 0, "", []string{friend}},
		{"the row's owner once the CR is gone", owner, chatOn(t, chatstore.SourceDashboard, "ves-sv-gone", "ves-sv-gone"),
			&shareVesselState{Name: "ves-sv-gone"}, 0, "", nil},
		{"a gone CR's row owner is no hostOwner, only their share", owner, goneFriend, nil, 0, "", []string{friend}},
		{"nobody when neither CR nor row exists", owner, chatOn(t, chatstore.SourceDashboard, "ves-sv-none", "ves-sv-none"), nil, 0, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := getShares(t, h, tc.caller, tc.chat)
			if (got.Vessel == nil) != (tc.want == nil) || (got.Vessel != nil && *got.Vessel != *tc.want) || len(got.VesselPeople) != tc.people {
				t.Fatalf("vessel = %+v people = %+v, want %+v and %d people", got.Vessel, got.VesselPeople, tc.want, tc.people)
			}
			var host string
			if got.HostOwner != nil {
				host = got.HostOwner.ID
			}
			if host != tc.hostOwner {
				t.Fatalf("hostOwner = %+v, want %q", got.HostOwner, tc.hostOwner)
			}
			var items []string
			for _, it := range got.Items {
				items = append(items, it.ID)
			}
			if !slices.Equal(items, tc.items) || got.VesselUnknown {
				t.Fatalf("items = %v vesselUnknown = %v, want %v", items, got.VesselUnknown, tc.items)
			}
		})
	}
	t.Run("a failed vessel-state read marks the vessel unknown", func(t *testing.T) {
		inner := h.sessions.sharedStore
		h.sessions.sharedStore = failingSharedState{inner}
		t.Cleanup(func() { h.sessions.sharedStore = inner })
		got := getShares(t, h, owner, live)
		if got.Vessel != nil || !got.VesselUnknown {
			t.Fatalf("vessel = %+v vesselUnknown = %v, want nil and true", got.Vessel, got.VesselUnknown)
		}
	})
}

type failingSharedState struct{ sharedPolicyStore }

func (failingSharedState) VesselSharedPolicyState(context.Context, string, string) (chatstore.SharedPolicyState, error) {
	return chatstore.SharedPolicyState{}, errors.New("boom")
}

func getShares(t *testing.T, h *Handler, caller, chat string) shareRecipientsResponse {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/chats/"+chat+"/shares", nil)
	r = r.WithContext(auth.WithUser(r.Context(), &auth.User{ID: caller}))
	w := httptest.NewRecorder()
	h.sessions.listChatShares(w, r, chat)
	var got shareRecipientsResponse
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode %d: %v", w.Code, err)
	}
	return got
}

func makeTreeChat(t *testing.T, h *Handler, by, key, parent string, unlisted bool) string {
	t.Helper()
	ctx := context.Background()
	pool, err := testdb.SharedPool(os.Getenv("POSEIDON_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := h.chatStore.EnsureChatOnVessel(ctx, by, chatstore.SourceDashboard, key, key, key)
	if err != nil {
		t.Fatal(err)
	}
	if parent != "" {
		if err := h.chatStore.SetChatParent(ctx, id, parent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE chats SET unlisted = $2 WHERE id = $1`, id, unlisted); err != nil {
		t.Fatal(err)
	}
	return id
}

// An unlisted chat names the listed same-author ancestor whose shares it inherits.
func TestShareInheritsFromListedAncestor(t *testing.T) {
	author, other := testUserID("inh-author@example.com"), testUserID("inh-other@example.com")
	h, _ := newWebTest(t)
	chat := func(t *testing.T, by, key, parent string, unlisted bool) string {
		return makeTreeChat(t, h, by, key, parent, unlisted)
	}
	root := chat(t, author, "inh-root", "", false)
	mid := chat(t, author, "inh-mid", root, true)
	leaf := chat(t, author, "inh-leaf", mid, true)
	foreign := chat(t, author, "inh-foreign", chat(t, other, "inh-other-root", "", false), true)
	for _, tc := range []struct {
		name, chat, want string
	}{
		{"an unlisted grandchild names the listed root", leaf, root},
		{"a listed chat names nothing", root, ""},
		{"a parent by someone else names nothing", foreign, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var id string
			if got := getShares(t, h, author, tc.chat); got.InheritsFrom != nil {
				id = got.InheritsFrom.ID
			}
			if id != tc.want {
				t.Fatalf("inheritsFrom = %q, want %q", id, tc.want)
			}
		})
	}
}

// Share writes on an unlisted chat land on the listed ancestor whose dialog manages it, and that dialog
// lists and removes rows already held below it.
func TestShareWritesOnUnlistedLandOnAncestor(t *testing.T) {
	ctx := context.Background()
	author, bob, carol := testUserID("anc-author@example.com"), testUserID("anc-bob@example.com"), testUserID("anc-carol@example.com")
	h, _ := newWebTest(t)
	root := makeTreeChat(t, h, author, "anc-root", "", false)
	fork := makeTreeChat(t, h, author, "anc-fork", root, true)
	asAuthor := func(r *http.Request) *http.Request {
		return r.WithContext(auth.WithUser(r.Context(), &auth.User{ID: author}))
	}
	listed := func(chat string) []string {
		var ids []string
		for _, it := range getShares(t, h, author, chat).Items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	unshare := func(t *testing.T, user string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.sessions.unshareChat(w, asAuthor(httptest.NewRequest(http.MethodDelete, "/api/chats/"+root+"/shares/"+user, nil)), root, user)
		if w.Code != http.StatusOK {
			t.Fatalf("unshare = %d %s", w.Code, w.Body)
		}
		if role, err := h.chatStore.UserChatRole(ctx, fork, user); err != nil || role != "" {
			t.Fatalf("role on fork after unshare = %q err=%v, want none", role, err)
		}
	}

	t.Run("granting a request on the fork lists the person on the ancestor", func(t *testing.T) {
		w := httptest.NewRecorder()
		body := strings.NewReader(`{"userId":"` + bob + `"}`)
		h.sessions.shareChat(w, asAuthor(httptest.NewRequest(http.MethodPost, "/api/chats/"+fork+"/shares", body)), fork)
		if w.Code != http.StatusOK {
			t.Fatalf("share = %d %s", w.Code, w.Body)
		}
		if role, err := h.chatStore.UserChatRole(ctx, root, bob); err != nil || role != chatstore.ShareViewer {
			t.Fatalf("role on root = %q err=%v, want viewer", role, err)
		}
		if got := listed(root); !slices.Equal(got, []string{bob}) {
			t.Fatalf("root lists %v, want [bob]", got)
		}
		unshare(t, bob)
	})
	t.Run("a row held only on the fork is listed and removed on the ancestor", func(t *testing.T) {
		pool, err := testdb.SharedPool(os.Getenv("POSEIDON_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
			VALUES ($1, $2, 'collaborator', $3, now())`, fork, carol, author); err != nil {
			t.Fatal(err)
		}
		if got := getShares(t, h, author, root).Items; len(got) != 1 || got[0].ID != carol || got[0].Role != chatstore.ShareCollaborator {
			t.Fatalf("root lists %+v, want carol as collaborator", got)
		}
		unshare(t, carol)
	})
	t.Run("visibility set on the fork lands on the ancestor", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := asAuthor(httptest.NewRequest(http.MethodPut, "/api/chats/"+fork+"/visibility", strings.NewReader(`{"visibility":"org"}`)))
		r = r.WithContext(context.WithValue(r.Context(), grantKey{}, access.Owner))
		h.sessions.setChatVisibility(w, r, fork)
		if w.Code != http.StatusNoContent {
			t.Fatalf("visibility = %d %s", w.Code, w.Body)
		}
		if got := getShares(t, h, author, root).Visibility; got != chatstore.VisibilityOrg {
			t.Fatalf("root visibility = %q, want org", got)
		}
	})
}
