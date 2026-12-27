package agentapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func TestVesselsListsOnlyTheOwnersVessels(t *testing.T) {
	day := time.Date(2026, 4, 21, 0, 0, 0, 0, time.UTC)
	parents := map[string]moduleapi.Lineage{}
	mk := func(name, owner, parent string, created time.Time) *poseidonv1alpha1.Vessel {
		v := ves(name, name+"-auth")
		v.Spec.OwnerID, v.Spec.OwnerEmail = strings.ToLower(owner), owner
		if parent != "" {
			parents[name] = moduleapi.Lineage{Parent: parent, Feature: parent}
		}
		v.Spec.Prompt = strings.Repeat("p", 250) + "\nsecond line"
		v.CreationTimestamp = metav1.NewTime(created)
		return v
	}
	self := mk("self", "Ada@example.com", "", day.Add(time.Hour))
	self.Spec.Chat = "cht_new"
	self.OpenChat("cht_old", "pane-2")
	// No owner id: never anyone's.
	noEmail := mk("no-email", "", "", day.Add(time.Hour))
	// Re-created CR: its creationTimestamp is new, its name still holds when it was minted.
	recreated := ids.NewVessel(day.Add(-2 * time.Hour))
	h := newHarness(t, self, noEmail,
		mk(recreated, "ada@example.com", "", day.Add(time.Hour)),
		mk("old", "ada@example.com", "", day.Add(-time.Hour)),
		mk("child", "ada@example.com", "self", day.Add(2*time.Hour)),
		mk("bobs", "bob@example.com", "self", day.Add(time.Hour)),
		sec("self-auth", "good-token"))
	h.router.Items = productitems.New(&db.DB{})
	h.router.Items.WorkHooks().AddLineages("splits", func(context.Context, []string) (map[string]moduleapi.Lineage, error) {
		return parents, nil
	})
	lister := &fakeOwnerChats{rows: []chatstore.ChatSummary{{ID: "cht_new", Vessel: "gone", Status: chatstore.StatusArchived}, {ID: "cht_old", Vessel: "self"}}}
	pol := sharedpolicy.Private()
	h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return pol, nil }
	served := h.auth.Middleware(http.HandlerFunc((&VesselsHandler{Router: h.router, Chats: lister}).HandleList))

	for _, tc := range []struct {
		query string
		want  []string
		code  int
		pol   *sharedpolicy.Policy
	}{
		{"", []string{recreated, "old", "self", "child"}, http.StatusOK, sharedpolicy.Private()},
		{"?since=2026-04-21T00:00:00Z&until=2026-04-21T02:00:00Z", []string{"self"}, http.StatusOK, sharedpolicy.Private()},
		{"?parent=self", []string{"child"}, http.StatusOK, sharedpolicy.Private()},
		{"?self=1", []string{"self"}, http.StatusOK, sharedpolicy.Private()},
		{"?parent=bobs", nil, http.StatusBadRequest, sharedpolicy.Private()},
		{"?since=yesterday", nil, http.StatusBadRequest, sharedpolicy.Private()},
		{"", nil, http.StatusForbidden, sharedpolicy.ForTestShared()},
		{"", []string{recreated, "old", "self", "child"}, http.StatusOK, sharedpolicy.ForTestShared(sharedpolicy.CapOtherSessions)},
		{"?self=1", []string{"self"}, http.StatusOK, sharedpolicy.ForTestShared()},
		{"?parent=self", []string{"child"}, http.StatusOK, sharedpolicy.ForTestShared()},
		{"?chats=1&active=1&since=2026-04-21T00:00:00Z&limit=2&offset=3", []string{"cht_new/archived", "cht_old/"}, http.StatusOK, sharedpolicy.Private()},
		{"?chats=1", nil, http.StatusForbidden, sharedpolicy.ForTestShared()},
		{"?chats=1&self=1", nil, http.StatusBadRequest, sharedpolicy.Private()},
		{"?chats=1&limit=1001", nil, http.StatusBadRequest, sharedpolicy.Private()},
		{"?active=1", nil, http.StatusBadRequest, sharedpolicy.Private()},
	} {
		pol = tc.pol
		r := httptest.NewRequest(http.MethodGet, "/agent/vessels"+tc.query, nil)
		r.Header.Set("Authorization", "Bearer good-token")
		r.Header.Set(VesselHeader, "self")
		r.Header.Set(SessionHeader, "pane-2")
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%q = %d; want %d: %s", tc.query, w.Code, tc.code, w.Body.String())
		}
		if tc.code != http.StatusOK {
			continue
		}
		if strings.Contains(tc.query, "chats=1") {
			var rows []ChatRow
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, row := range rows {
				got = append(got, row.ID+"/"+row.Status)
				if row.Current != (row.ID == "cht_old") {
					t.Errorf("%q: %s current = %v; only cht_old, the chat on the calling pane, is current", tc.query, row.ID, row.Current)
				}
			}
			if !slices.Equal(got, tc.want) || lister.owner != "ada@example.com" || !lister.since.Equal(day) ||
				!lister.byActivity || lister.limit != 2 || lister.offset != 3 {
				t.Errorf("%q = %v for %+v; want %v for ada active since %v, limit 2 offset 3", tc.query, got, lister, tc.want, day)
			}
			continue
		}
		var rows []VesselRow
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, row.Name)
			if row.Parent != parents[row.Name].Parent {
				t.Errorf("%q: %s parent = %q; want %q", tc.query, row.Name, row.Parent, parents[row.Name].Parent)
			}
			if len(row.Prompt) != 200 {
				t.Errorf("%q: %s prompt is %d chars; want its first line cut to 200", tc.query, row.Name, len(row.Prompt))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q = %v; want %v", tc.query, got, tc.want)
		}
	}
}

type fakeOwnerChats struct {
	rows          []chatstore.ChatSummary
	owner         string
	since, until  time.Time
	byActivity    bool
	limit, offset int32
}

func (f *fakeOwnerChats) OwnChatsBetween(_ context.Context, userID string, since, until time.Time, byActivity bool,
	limit, offset int32) ([]chatstore.ChatSummary, error) {
	f.owner, f.since, f.until, f.byActivity, f.limit, f.offset = userID, since, until, byActivity, limit, offset
	return f.rows, nil
}
