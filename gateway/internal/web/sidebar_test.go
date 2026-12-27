package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// GET /api/sidebar places every chat the reader's list holds by the platform, org and personal
// layers; PUT /api/sidebar/rules stores the personal one.
func TestSidebarIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	store := chatstore.New(database)
	run := strings.ToLower(ids.NewChat(time.Now()))
	me, mona := "sidebar-me-"+run+"@example.com", "sidebar-mona-"+run+"@example.com"
	meID, err := store.EnsureUser(ctx, me, "Me")
	if err != nil {
		t.Fatal(err)
	}
	monaID, err := store.EnsureUser(ctx, mona, "Mona")
	if err != nil {
		t.Fatal(err)
	}
	newChat := func(author, title string, age time.Duration) string {
		id, err := store.EnsureChatBySourceKey(ctx, author, chatstore.SourceDashboard, ids.NewChat(time.Now()), title)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `UPDATE chats SET title = $2, last_message_at = now() - $3::interval WHERE id = $1`,
			id, title, age.String()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	fresh := newChat(meID, "fresh", time.Hour)
	newChat(meID, "stale", 10*24*time.Hour)
	finished := newChat(meID, "finished", time.Hour)
	if _, err := store.SetChatCompletedForOwner(ctx, finished, meID, true); err != nil {
		t.Fatal(err)
	}
	oldFinished := newChat(meID, "old finished", 15*24*time.Hour)
	if _, err := store.SetChatCompletedForOwner(ctx, oldFinished, meID, true); err != nil {
		t.Fatal(err)
	}
	kid := newChat(meID, "kid", 2*time.Hour)
	if err := store.SetChatParent(ctx, kid, fresh); err != nil {
		t.Fatal(err)
	}
	pinnedKid := newChat(meID, "pinned kid", 3*time.Hour)
	if err := store.SetChatParent(ctx, pinnedKid, fresh); err != nil {
		t.Fatal(err)
	}
	quiet := newChat(meID, "quiet run", 20*time.Minute)
	if _, err := database.Pool.Exec(ctx, `UPDATE chats SET taint = 'background' WHERE id = $1`, quiet); err != nil {
		t.Fatal(err)
	}
	quietKid := newChat(meID, "quiet kid", 25*time.Minute)
	if err := store.SetChatParent(ctx, quietKid, quiet); err != nil {
		t.Fatal(err)
	}
	theirs := newChat(monaID, "theirs", 30*time.Minute)
	if ok, err := store.ShareChatWith(ctx, theirs, monaID, meID, chatstore.ShareViewer); err != nil || !ok {
		t.Fatalf("share: %v %v", ok, err)
	}

	// Like a module's chat placement, the pin is the viewer's own: an anonymous read finds none.
	pinRead := func(_ context.Context, v moduleapi.Viewer, rows []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
		out := make([]map[string]any, len(rows))
		for i, r := range rows {
			if r.ID == pinnedKid && v.UserID == meID {
				out[i] = map[string]any{"pinRank": 0}
			}
		}
		return out, nil
	}
	pins := moduleapi.SidebarRules{Behind: []string{"pinned"}, Src: "section pinned \"Pinned\"\n  when pinned\n  sort pin.rank asc\n  render pinned\n  place after stale-asks\n"}
	pinned := moduleapi.ChatFact{Name: "pinned", Type: moduleapi.FactBool, From: func(row map[string]any, _ time.Time) any { return row["pinRank"] != nil }}
	rank := moduleapi.ChatFact{Name: "pin.rank", Type: moduleapi.FactInt, From: func(row map[string]any, _ time.Time) any { return row["pinRank"] }}

	for _, tc := range []struct {
		name     string
		org      string
		personal string
		failPins bool
		agent    bool // previewed through the agent route, which resolves the owner without a session
		query    string
		want     string // section:chat rows, top to bottom, then the nested ones as >kid
		warn     string
		totals   map[string]int
		all      int // the All tab's count, when set; its asks are then asks
		asks     int
	}{
		{name: "platform", want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid", all: 7},
		{name: "a later layer shows the background the platform hides", org: "section background \"Background\"\n  show\n",
			want: "pinned:pinned-kid open:theirs open:fresh earlier:stale done:finished background:quiet-run >kid >quiet-kid", all: 7},
		{name: "a personal layer hides the background its org shows", org: "section background \"Background\"\n  show\n",
			personal: "section background \"Background\"\n  hide\n",
			want:     "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid", all: 7},
		{name: "Background takes tainted chats ahead of Needs you", org: "section background \"Background\"\n  show\n",
			personal: "let needs_you = needs_you or taint or title = \"fresh\"\n", all: 7, asks: 1,
			want: "needs-you:fresh pinned:pinned-kid open:theirs earlier:stale done:finished background:quiet-run >kid >quiet-kid"},
		{name: "a tab filters before roots are picked", query: "tab=shared", want: "open:theirs"},
		{name: "org then personal layers", org: "section team \"Team\"\n  when shared\n", personal: "drop team\nsection open \"Open\"\n  when not done\n",
			want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh open:stale done:finished >kid"},
		{name: "a bad personal line warns and the rest applies", personal: "section x \"X\"\n  when nope\n", warn: "unknown facts [nope]",
			want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid"},
		{name: "a failed pin read leaves the layout unavailable", failPins: true, want: "open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid >pinned-kid"},
		{name: "rows raise a section's page", personal: "section open \"Open\"\n  when not done\n  page 1\n", query: "rows=open:2",
			want: "pinned:pinned-kid open:quiet-kid open:theirs done:finished"},
		{name: "a closed section ships no rows", query: "open=done", want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh done:finished >kid",
			totals: map[string]int{"earlier": 1}},
		{name: "a section open by default can be closed", query: "open=earlier,done&shut=open",
			want: "pinned:pinned-kid earlier:stale done:finished"},
		{name: "a later group starts closed and ships its count", want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid",
			totals: map[string]int{"done": 2}},
		{name: "a search opens every section and group", query: "open=*",
			want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished done:old-finished >kid"},
		{name: "the agent route previews the owner's own pins", agent: true,
			want: "pinned:pinned-kid open:quiet-kid open:theirs open:fresh earlier:stale done:finished >kid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newWebTest(t, withoutCoreSeams(), withConfig(func(c *Config) { c.SidebarOrgRules = tc.org }))
			withChatStore(h, store)
			read := pinRead
			if tc.failPins {
				read = func(context.Context, moduleapi.Viewer, []moduleapi.ChatOverlayRow) ([]map[string]any, error) {
					return nil, errors.New("down")
				}
			}
			if err := h.ChatPoints().Register("alpha", extpoints.ChatContribution{
				Overlays: []moduleapi.ChatOverlay{{Keys: []string{"pinRank"}, Read: read, Facts: []moduleapi.ChatFact{pinned, rank}, Sidebar: pins}},
			}); err != nil {
				t.Fatal(err)
			}
			do := func(method, target, body string) *httptest.ResponseRecorder {
				rr := httptest.NewRecorder()
				r := authed(httptest.NewRequest(method, target, strings.NewReader(body)), "sidebar-sub", me)
				if strings.HasPrefix(target, "/api/sidebar/rules") {
					h.HandleSidebarRules(rr, r)
				} else {
					h.HandleSidebar(rr, r)
				}
				return rr
			}
			b, _ := json.Marshal(map[string]string{"src": tc.personal})
			if rr := do(http.MethodPut, "/api/sidebar/rules", string(b)); rr.Code != http.StatusOK {
				t.Fatalf("PUT rules: %d %s", rr.Code, rr.Body)
			}
			query := tc.query
			if !strings.Contains(query, "open=") {
				query += "&open=earlier,done" // the sections the platform folds, open
			}
			var got sidebarWire
			if tc.agent {
				rr := httptest.NewRecorder()
				h.ServeSidebarRulesFor(rr, httptest.NewRequest(http.MethodPut, "/agent/sidebar/rules?dry=1&tz=Europe/Zurich&"+query,
					strings.NewReader(string(b))), meID)
				var body struct{ Preview sidebarWire }
				if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &body) != nil {
					t.Fatalf("PUT dry: %d %s", rr.Code, rr.Body)
				}
				got = body.Preview
			} else if rr := do(http.MethodGet, "/api/sidebar?tz=Europe/Zurich&"+query, ""); rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil {
				t.Fatalf("GET: %d %s", rr.Code, rr.Body)
			}
			var rows []string
			for _, s := range got.Sections {
				if want, ok := tc.totals[s.ID]; ok && s.Total != want {
					t.Errorf("%s total %d, want %d", s.ID, s.Total, want)
				}
				for _, g := range s.Groups {
					for _, c := range g.Chats {
						rows = append(rows, s.ID+":"+strings.ReplaceAll(c.Title, " ", "-"))
						if c.ID == theirs && !c.ViewOnly {
							t.Errorf("a viewer share row is not view-only")
						}
					}
				}
				if s.ID == "pinned" && (s.Layout == nil || s.Layout.Available == tc.failPins || !tc.failPins && len(s.Layout.Chats) != 1) {
					t.Errorf("pinned layout %+v, want the one pin, or unavailable", s.Layout)
				}
			}
			for _, c := range got.Nested {
				rows = append(rows, ">"+strings.ReplaceAll(c.Title, " ", "-"))
			}
			if tc.all > 0 && (len(got.Tabs) == 0 || got.Tabs[0].Count != tc.all || got.Tabs[0].Asks != tc.asks) {
				t.Errorf("tabs %+v, want All to count %d with %d asks", got.Tabs, tc.all, tc.asks)
			}
			if g := strings.Join(rows, " "); g != tc.want {
				t.Errorf("rows\n got %s\nwant %s", g, tc.want)
			}
			if w := strings.Join(got.Warnings, "|"); tc.warn == "" && w != "" || !strings.Contains(w, tc.warn) {
				t.Errorf("warnings %q, want %q", w, tc.warn)
			}
		})
	}

	t.Run("a chat lists its vessel's other chats the reader may open", func(t *testing.T) {
		h, _ := newWebTest(t, withoutCoreSeams())
		withChatStore(h, store)
		vessel := "ves-sib-" + run
		on := func(author, key, title string) string {
			id, err := store.EnsureChatOnVessel(ctx, author, chatstore.SourceDashboard, key, vessel, title)
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		own := on(meID, vessel, "own")
		on(meID, "k-mine-"+run, "my other session")
		on(monaID, "k-mona-"+run, "mona's session")
		rr := httptest.NewRecorder()
		h.HandleChats(rr, authed(httptest.NewRequest(http.MethodGet, "/api/chats/"+own, nil), "sidebar-sub", me))
		var got struct{ Siblings []chatSibling }
		if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil {
			t.Fatalf("GET chat: %d %s", rr.Code, rr.Body)
		}
		if len(got.Siblings) != 1 || got.Siblings[0].Title != "my other session" {
			t.Fatalf("siblings %+v, want only the reader's other session", got.Siblings)
		}
	})

	t.Run("an unchanged sidebar answers 304", func(t *testing.T) {
		h, _ := newWebTest(t, withoutCoreSeams())
		withChatStore(h, store)
		get := func(etag string) *httptest.ResponseRecorder {
			r := authed(httptest.NewRequest(http.MethodGet, "/api/sidebar?tz=UTC", nil), "sidebar-sub", me)
			if etag != "" {
				r.Header.Set("If-None-Match", etag)
			}
			rr := httptest.NewRecorder()
			h.HandleSidebar(rr, r)
			return rr
		}
		first := get("")
		if again := get(first.Header().Get("ETag")); first.Code != http.StatusOK || again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Fatalf("first %d, again %d %q", first.Code, again.Code, again.Body)
		}
	})

	t.Run("rules over the size cap are refused", func(t *testing.T) {
		h, _ := newWebTest(t, withoutCoreSeams())
		withChatStore(h, store)
		b, _ := json.Marshal(map[string]string{"src": strings.Repeat("#", 17<<10)})
		rr := httptest.NewRecorder()
		h.HandleSidebarRules(rr, authed(httptest.NewRequest(http.MethodPut, "/api/sidebar/rules", strings.NewReader(string(b))), "sidebar-sub", me))
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d, want 413", rr.Code)
		}
	})
}

type sidebarWire struct {
	Tabs []struct {
		ID          string
		Count, Asks int
	}
	Sections []struct {
		ID     string
		Total  int
		Groups []struct{ Chats []chatWire }
		Layout *struct {
			Available bool
			Chats     []chatWire
		}
	}
	Nested   []chatWire
	Warnings []string
}

type chatWire struct {
	ID, Title string
	ViewOnly  bool
}

// listedRows GETs /api/sidebar as r's user and returns every row it lists, nested ones included,
// decoded as T.
func listedRows[T any](t testing.TB, h *Handler, r *http.Request) []T {
	t.Helper()
	rr := httptest.NewRecorder()
	h.HandleSidebar(rr, r)
	var body struct {
		Sections []struct{ Groups []struct{ Chats []T } }
		Nested   []T
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &body) != nil {
		t.Fatalf("GET /api/sidebar: %d %s", rr.Code, rr.Body)
	}
	var out []T
	for _, s := range body.Sections {
		for _, g := range s.Groups {
			out = append(out, g.Chats...)
		}
	}
	return append(out, body.Nested...)
}
