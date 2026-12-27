package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sidebarrules"
)

// maxNestedPerRoot is how many sub-chats a root carries in a response unless the client expands it.
const maxNestedPerRoot = 50

type sidebarResponse struct {
	Tab      string           `json:"tab"`
	Tabs     []sidebarTab     `json:"tabs"`
	Sections []sidebarSection `json:"sections"`
	// Nested are the sub-chats of the roots in Sections, newest first per parent.
	Nested []sidebarChat `json:"nested"`
	// NestedMore counts, per root, the sub-chats left out; expand=<root> returns them all.
	NestedMore map[string]int  `json:"nestedMore,omitempty"`
	Located    *sidebarLocated `json:"located,omitempty"`
	Warnings   []string        `json:"warnings"`
}

type sidebarTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Count is the tab's top-level chats a drawn section holds; Asks how many of them Needs you holds.
	Count int `json:"count"`
	Asks  int `json:"asks"`
}

type sidebarSection struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Total     int    `json:"total"`
	More      bool   `json:"more,omitempty"`
	Page      int    `json:"page"`
	Fold      bool   `json:"fold,omitempty"`
	ShowEmpty bool   `json:"showEmpty,omitempty"`
	// Copies: the section shows chats that live in another section; each row's home names it.
	Copies  bool           `json:"copies,omitempty"`
	Render  string         `json:"render,omitempty"`
	TakenBy map[string]int `json:"takenBy,omitempty"`
	Groups  []sidebarGroup `json:"groups"`
	Layout  *sidebarLayout `json:"layout,omitempty"`
}

type sidebarGroup struct {
	Key   string `json:"key,omitempty"`
	Label string `json:"label,omitempty"`
	// Total is the group's rows on this page; a closed group ships it and no chats.
	Total int           `json:"total"`
	Chats []sidebarChat `json:"chats"`
}

// sidebarLayout is every eligible chat a renderer lays out (its fact holds), however the section
// pages or narrows: a writer that rebuilds the whole layout (SetPins) must start from all of it.
// Available is false when the module's read failed; the client must not write the layout then.
type sidebarLayout struct {
	Available bool          `json:"available"`
	Chats     []sidebarChat `json:"chats"`
}

type sidebarLocated struct {
	ChatID  string `json:"chatId"`
	RootID  string `json:"rootId"`
	Section string `json:"section,omitempty"`
	// Ancestors run from the root down to the chat's parent.
	Ancestors []string `json:"ancestors,omitempty"`
}

// sidebarChat writes a chat row with its overlay keys, as GET /api/chats does.
type sidebarChat struct{ c *chatResponse }

func (s sidebarChat) MarshalJSON() ([]byte, error) {
	e := newJSONObjectEncoder()
	if err := e.writeObject(s.c, s.c.extra); err != nil {
		return nil, err
	}
	return e.buf.Bytes(), nil
}

// sidebarQuery is what GET /api/sidebar is asked for.
type sidebarQuery struct {
	tab    string
	rows   map[string]int
	loc    *time.Location
	locate string
	expand map[string]bool
	// open names the sections folded by default the reader has open, shut those open by default
	// the reader closed; "*" in open opens every one (a search). A closed section ships no rows.
	open, shut map[string]bool
	// gopen and gshut do the same for a section's groups, by "<section>:<group key>": the first
	// group of a section is open by default, every later one closed.
	gopen, gshut map[string]bool
}

// parseSidebarQuery reads tab, rows (section:count,…), tz (a bad zone is UTC), locate, expand,
// open and shut.
func parseSidebarQuery(q url.Values) sidebarQuery {
	out := sidebarQuery{tab: q.Get("tab"), rows: map[string]int{}, loc: time.UTC, locate: q.Get("locate"),
		expand: idSet(q.Get("expand")), open: idSet(q.Get("open")), shut: idSet(q.Get("shut")),
		gopen: idSet(q.Get("gopen")), gshut: idSet(q.Get("gshut"))}
	for part := range strings.SplitSeq(q.Get("rows"), ",") {
		id, n, ok := strings.Cut(part, ":")
		if v, err := strconv.Atoi(n); ok && err == nil && v > 0 {
			out.rows[id] = min(v, sidebarrules.MaxRows)
		}
	}
	if tz := q.Get("tz"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			out.loc = loc
		}
	}
	return out
}

// idSet is a comma-separated list of ids as a set.
func idSet(list string) map[string]bool {
	out := map[string]bool{}
	for id := range strings.SplitSeq(list, ",") {
		if id != "" {
			out[id] = true
		}
	}
	return out
}

// groupOpen reports whether a section's at'th group, key, goes out with its rows.
func (q sidebarQuery) groupOpen(section, key string, at int) bool {
	k := section + ":" + key
	return q.open["*"] || q.gopen[k] || at == 0 && !q.gshut[k]
}

// shipsRows reports whether s goes out with its rows: open in the reader's sidebar, or holding the
// chat being located. A closed one ships its header and total only.
func (q sidebarQuery) shipsRows(s *sidebarrules.Section, located *sidebarLocated) bool {
	if located != nil && located.Section == s.ID {
		return true
	}
	if s.Fold {
		return q.open["*"] || q.open[s.ID]
	}
	return q.open["*"] || !q.shut[s.ID]
}

// serveSidebar serves GET /api/sidebar.
func (h *sessionsHandler) serveSidebar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	user := auth.UserFromContext(ctx)
	if user == nil || strings.TrimSpace(user.ID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// The person's rules are read beside their chats, not before them.
	var personal string
	var rulesErr error
	read := make(chan struct{})
	go func() {
		defer close(read)
		personal, rulesErr = h.chatStore.SidebarRules(ctx, user.ID)
	}()
	resp, err := h.sidebar(ctx, viewerFrom(ctx), func() (string, error) { <-read; return personal, rulesErr }, parseSidebarQuery(r.URL.Query()), time.Now())
	if err != nil {
		slog.ErrorContext(ctx, "sidebar: place chats failed", "error", err)
		http.Error(w, "failed to list chats", http.StatusInternalServerError)
		return
	}
	writeSidebar(w, r, resp)
}

// writeSidebar writes resp with an ETag of its bytes: a poll that changed nothing is a 304, and
// the browser's cache hands the dashboard the body it already holds.
func writeSidebar(w http.ResponseWriter, r *http.Request, resp sidebarResponse) {
	body, err := json.Marshal(resp)
	if err != nil {
		slog.ErrorContext(r.Context(), "sidebar: encode failed", "error", err)
		http.Error(w, "failed to list chats", http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(body, '\n'))
}

// sidebar places every chat viewer's list holds with the platform, org and personal layers;
// personal is the person's own layer, asked for once their chats are loaded.
func (h *sessionsHandler) sidebar(ctx context.Context, viewer moduleapi.Viewer, personal func() (string, error), q sidebarQuery,
	now time.Time) (sidebarResponse, error) {
	list, err := h.loadChatList(ctx, viewer, math.MaxInt32, now, h.access)
	if err != nil {
		return sidebarResponse{}, err
	}
	reads := list.reads
	src, err := personal()
	if err != nil {
		return sidebarResponse{}, fmt.Errorf("read rules: %w", err)
	}
	st, err := h.sidebarStack(src)
	if err != nil {
		return sidebarResponse{}, err
	}
	return placeSidebar(ctx, list, reads, st, q, now), nil
}

// sidebarStack resolves the platform, modules', org and personal layers against the running
// modules' facts.
func (h *sessionsHandler) sidebarStack(personal string) (sidebarrules.Stack, error) {
	layers := []sidebarrules.Layer{sidebarrules.PlatformLayer()}
	layers = append(layers, h.chatExt.SidebarLayers()...)
	if h.sidebarOrgRules != "" {
		layers = append(layers, sidebarrules.Layer{Name: "org", Src: h.sidebarOrgRules})
	}
	if personal != "" {
		layers = append(layers, sidebarrules.Layer{Name: "yours", Src: personal})
	}
	return sidebarrules.Resolve(layers, h.chatExt.Facts(), sidebarrules.CoreValues(h.channels.Sources()...))
}

// chatFacts are each chat's rule facts: core's from its row and state, then each module's.
func chatFacts(list chatList, reads []chatOverlayRead, now time.Time) []map[string]any {
	children := map[string]int{}
	for _, c := range list.items {
		if c.ParentChatID != "" {
			children[c.ParentChatID]++
		}
	}
	out := make([]map[string]any, len(list.items))
	for i := range list.items {
		c, s, in := &list.items[i], list.summary[i], list.states[i]
		touched := s.LastMessageAt
		if touched.IsZero() {
			touched = s.CreatedAt
		}
		f := map[string]any{
			"state": c.State, "done": c.Completed, "title": c.Title, "source": c.Source,
			"shared": c.OwnerEmail != "", "children": children[c.ID], "taint": s.Taint,
		}
		var repos []string
		open, merged := false, false
		for _, pr := range in.PRs {
			if !slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, pr.Repo) }) {
				repos = append(repos, pr.Repo)
			}
			open = open || !pr.Draft && (pr.State == "" || pr.State == "open")
			merged = merged || pr.State == "merged"
		}
		f["pr.open"], f["pr.merged"] = open, merged
		if len(repos) > 0 {
			f["pr.repo"] = repos
		}
		for _, rd := range reads {
			if rd.Failed {
				continue
			}
			row := rd.Rows[i]
			for _, fact := range rd.Overlay.Facts {
				if v := factValue(fact.From, row, now); v != nil {
					f[fact.Name] = v
				}
			}
			if rd.Overlay.Touched != nil {
				if t := touchedValue(rd.Overlay.Touched, row); t.After(touched) {
					touched = t
				}
			}
		}
		f["touched"] = touched
		out[i] = f
	}
	return out
}

// factValue is a module fact's value; a From that panics gives none.
func factValue(from func(map[string]any, time.Time) any, row map[string]any, now time.Time) (v any) {
	defer func() {
		if recover() != nil {
			v = nil
		}
	}()
	switch x := from(row, now).(type) {
	case bool, string, []string, int:
		return x
	case time.Time:
		if x.IsZero() {
			return nil
		}
		return x
	}
	return nil
}

func touchedValue(fn func(map[string]any) time.Time, row map[string]any) (t time.Time) {
	defer func() {
		if recover() != nil {
			t = time.Time{}
		}
	}()
	return fn(row)
}

// placeSidebar places list with st for one tab and returns the rows the client asked for.
func placeSidebar(ctx context.Context, list chatList, reads []chatOverlayRead, st sidebarrules.Stack, q sidebarQuery, now time.Time) sidebarResponse {
	facts := chatFacts(list, reads, now)
	index := make(map[string]int, len(list.items))
	for i := range list.items {
		index[list.items[i].ID] = i
	}
	sections := sidebarrules.Sections(st.Sections)
	var renders []string
	for _, s := range sections {
		if s.Render != "" {
			renders = append(renders, s.Render)
		}
	}
	home := sidebarrules.HoldingSections(st, facts, now, q.loc)
	// A chat a renderer lays out (a pin) is a root even under a listed parent: pinning beats nesting. So is
	// one whose top-level parent a hidden section holds (a background run's split), or it would show nowhere.
	promoted := func(i int) bool {
		if p, ok := index[list.items[i].ParentChatID]; ok && home[p] != nil && home[p].Hide {
			if _, nested := index[list.items[p].ParentChatID]; !nested {
				return true
			}
		}
		return slices.ContainsFunc(renders, func(f string) bool { b, _ := facts[i][f].(bool); return b })
	}
	rootsOf := func(in []bool) []int {
		var out []int
		for i := range list.items {
			if !in[i] {
				continue
			}
			p, ok := index[list.items[i].ParentChatID]
			if !ok || !in[p] || promoted(i) {
				out = append(out, i)
			}
		}
		return out
	}
	tabSet := func(t *sidebarrules.Section) []bool {
		in := make([]bool, len(list.items))
		for i := range in {
			in[i] = t == nil || t.Matches(facts[i], now, q.loc)
		}
		return in
	}

	resp := sidebarResponse{Warnings: nonNil(st.Warnings), Nested: []sidebarChat{}, Sections: []sidebarSection{}, Tabs: []sidebarTab{}}
	var shown *sidebarrules.Section
	var shownSet []bool
	for _, t := range sidebarrules.Tabs(st.Sections) {
		in := tabSet(t)
		roots := rootsOf(in)
		resp.Tabs = append(resp.Tabs, countTab(t, roots, home))
		if shown == nil || t.ID == q.tab {
			shown, shownSet = t, in
		}
	}
	if shown == nil {
		shownSet = tabSet(nil)
	} else {
		resp.Tab = shown.ID
	}
	roots := rootsOf(shownSet)
	isRoot := make([]bool, len(list.items))
	chats := make([]sidebarrules.Chat, len(roots))
	for j, i := range roots {
		isRoot[i] = true
		chats[j] = sidebarrules.Chat{ID: list.items[i].ID, Title: list.items[i].Title, Facts: facts[i]}
	}
	evalStack := sidebarrules.Stack{Sections: st.Sections}

	// Sub-chats come from the same set, never a raw parent walk, newest first per parent.
	kids := map[string][]int{}
	for i := range list.items {
		if shownSet[i] && !isRoot[i] {
			kids[list.items[i].ParentChatID] = append(kids[list.items[i].ParentChatID], i)
		}
	}
	for _, k := range kids {
		slices.SortStableFunc(k, func(a, b int) int {
			return facts[b]["touched"].(time.Time).Compare(facts[a]["touched"].(time.Time))
		})
	}

	rows := q.rows
	if q.locate != "" {
		rows, resp.Located = locateChat(evalStack, chats, list, index, isRoot, kids, q, now)
	}
	placed := sidebarrules.Evaluate(evalStack, chats, now, q.loc, rows)

	// Rows go out with their overlay keys; only the rows returned are encoded.
	var picked []int
	pick := func(i int) *chatResponse {
		picked = append(picked, i)
		c := list.items[i]
		c.Live = rowLive(c.Live, c.ID)
		return &c
	}
	for _, p := range placed {
		if p.Section.Hide {
			continue
		}
		s := sidebarSection{
			ID: p.Section.ID, Title: p.Section.Title, Total: p.Total, More: p.More,
			Page: cmp.Or(p.Section.Page, sidebarrules.MaxPage), Fold: p.Section.Fold, ShowEmpty: p.Section.ShowEmpty,
			Copies: p.Section.Also, Render: p.Section.Render, TakenBy: p.TakenBy, Groups: []sidebarGroup{},
		}
		if q.shipsRows(p.Section, resp.Located) {
			s.Groups = q.shipGroups(p, resp.Located, func(c sidebarrules.Chat) *chatResponse {
				row := pick(index[c.ID])
				row.Home = c.Home
				return row
			})
		}
		if p.Section.Render != "" {
			s.Layout = renderLayout(p.Section.Render, list, facts, reads, pick)
		}
		resp.Sections = append(resp.Sections, s)
	}
	resp.Nested, resp.NestedMore = nestRows(resp.Sections, kids, list.items, q.expand, pick)
	encodeRows(ctx, reads, picked, resp)
	return resp
}

// shipGroups is placed's groups as they go out: an open one with its rows, a closed one with its
// label and count only. The located chat's group always opens.
func (q sidebarQuery) shipGroups(placed sidebarrules.Placed, located *sidebarLocated, row func(sidebarrules.Chat) *chatResponse) []sidebarGroup {
	out := make([]sidebarGroup, 0, len(placed.Groups))
	for at, g := range placed.Groups {
		sg := sidebarGroup{Key: g.Key, Label: g.Label, Total: len(g.Chats), Chats: make([]sidebarChat, 0, len(g.Chats))}
		holdsLocated := located != nil && slices.ContainsFunc(g.Chats, func(c sidebarrules.Chat) bool { return c.ID == located.RootID })
		if g.Label == "" || holdsLocated || q.groupOpen(placed.Section.ID, g.Key, at) {
			for _, c := range g.Chats {
				sg.Chats = append(sg.Chats, sidebarChat{row(c)})
			}
		}
		out = append(out, sg)
	}
	return out
}

// rowLive is what a sidebar row draws of its vessel: phase, harness, summary and its own chat's
// turn. The rest (prompt, caps, questions, module keys) is the single-chat and session reads'.
func rowLive(l *sessionResponse, chatID string) *sessionResponse {
	if l == nil {
		return nil
	}
	out := &sessionResponse{Name: l.Name, Phase: l.Phase, Ready: l.Ready, Mode: l.Mode, CreatedAt: l.CreatedAt,
		Summary: l.Summary, Harness: l.Harness, Chat: l.Chat}
	if a, ok := l.Chats[chatID]; ok {
		out.Chats = map[string]chatStateResponse{chatID: a}
	}
	return out
}

// nestRows walks each returned root's sub-chats in kids (child indices by parent id), at most
// maxNestedPerRoot per root unless expand names it, and counts what it leaves out.
func nestRows(sections []sidebarSection, kids map[string][]int, items []chatResponse, expand map[string]bool,
	pick func(int) *chatResponse) (nested []sidebarChat, more map[string]int) {
	nested = []sidebarChat{}
	seen := map[string]bool{}
	for _, s := range sections {
		for _, g := range s.Groups {
			for _, c := range g.Chats {
				if seen[c.c.ID] {
					continue
				}
				seen[c.c.ID] = true
				root, budget := c.c.ID, maxNestedPerRoot
				if expand[root] {
					budget = math.MaxInt
				}
				var walk func(parent string)
				walk = func(parent string) {
					for _, k := range kids[parent] {
						if budget == 0 {
							more = addCount(more, root, 1+countDescendants(kids, items, items[k].ID))
							continue
						}
						budget--
						nested = append(nested, sidebarChat{pick(k)})
						walk(items[k].ID)
					}
				}
				walk(root)
			}
		}
	}
	return nested, more
}

// countTab counts the roots of tab t a drawn section holds, and the asks among them: those Needs you holds.
func countTab(t *sidebarrules.Section, roots []int, home []*sidebarrules.Section) sidebarTab {
	tab := sidebarTab{ID: t.ID, Title: t.Title}
	for _, i := range roots {
		if h := home[i]; h != nil && !h.Hide {
			tab.Count++
			if h.ID == sidebarrules.NeedsYou {
				tab.Asks++
			}
		}
	}
	return tab
}

// encodeRows adds the overlay keys to every row resp returns; picked are their list indices, in
// the order the rows were taken.
func encodeRows(ctx context.Context, reads []chatOverlayRead, picked []int, resp sidebarResponse) {
	var rows []*chatResponse
	for _, s := range resp.Sections {
		for _, g := range s.Groups {
			for _, c := range g.Chats {
				rows = append(rows, c.c)
			}
		}
		if s.Layout != nil {
			for _, c := range s.Layout.Chats {
				rows = append(rows, c.c)
			}
		}
	}
	for _, c := range resp.Nested {
		rows = append(rows, c.c)
	}
	items := make([]chatResponse, len(rows))
	for j, r := range rows {
		items[j] = *r
	}
	applyChatOverlays(ctx, reads, items, picked)
	for j, r := range rows {
		r.extra = items[j].extra
	}
}

func addCount(m map[string]int, k string, n int) map[string]int {
	if m == nil {
		m = map[string]int{}
	}
	m[k] += n
	return m
}

// countDescendants counts the sub-chats below id in kids (child indices by parent id).
func countDescendants(kids map[string][]int, items []chatResponse, id string) int {
	n := 0
	for _, k := range kids[id] {
		n += 1 + countDescendants(kids, items, items[k].ID)
	}
	return n
}

// renderLayout lists every eligible chat whose yes/no fact named render holds, in every tab; it is
// unavailable when the module registering that fact failed its read, and nil for any other fact.
func renderLayout(render string, list chatList, facts []map[string]any, reads []chatOverlayRead, pick func(int) *chatResponse) *sidebarLayout {
	owner := slices.IndexFunc(reads, func(rd chatOverlayRead) bool {
		return slices.ContainsFunc(rd.Overlay.Facts, func(f moduleapi.ChatFact) bool { return f.Name == render && f.Type == moduleapi.FactBool })
	})
	if owner < 0 {
		return nil
	}
	out := &sidebarLayout{Available: !reads[owner].Failed, Chats: []sidebarChat{}}
	if reads[owner].Failed {
		return out
	}
	for i := range list.items {
		if b, _ := facts[i][render].(bool); b {
			out.Chats = append(out.Chats, sidebarChat{pick(i)})
		}
	}
	return out
}

// locateChat finds the chat q.locate names among the placed roots and their sub-chats, and
// returns rows raised so its root's section reaches it. Unknown and unauthorized chats answer
// the same: nothing located.
func locateChat(st sidebarrules.Stack, chats []sidebarrules.Chat, list chatList, index map[string]int,
	isRoot []bool, kids map[string][]int, q sidebarQuery, now time.Time) (map[string]int, *sidebarLocated) {
	i, ok := index[q.locate]
	if !ok {
		// The dashboard routes a chat by its session key or vessel when it has one.
		i = slices.IndexFunc(list.items, func(c chatResponse) bool { return cmp.Or(c.SessionKey, c.Vessel, c.ID) == q.locate })
		if i < 0 {
			return q.rows, nil
		}
	}
	var ancestors []string
	for r := i; !isRoot[r]; {
		p, ok := index[list.items[r].ParentChatID]
		if !ok || !slices.Contains(kids[list.items[p].ID], r) {
			return q.rows, nil // outside the tab's set
		}
		ancestors = append([]string{list.items[p].ID}, ancestors...)
		r = p
	}
	root := list.items[i].ID
	if len(ancestors) > 0 {
		root = ancestors[0]
		q.expand[root] = true
	}
	loc := &sidebarLocated{ChatID: list.items[i].ID, RootID: root, Ancestors: ancestors}
	all := map[string]int{}
	for _, s := range sidebarrules.Sections(st.Sections) {
		all[s.ID] = sidebarrules.MaxRows
	}
	rows := maps.Clone(q.rows)
	for _, p := range sidebarrules.Evaluate(st, chats, now, q.loc, all) {
		if p.Section.Also || p.Section.Hide {
			continue
		}
		n := 0
		for _, g := range p.Groups {
			for _, c := range g.Chats {
				n++
				if c.ID == root {
					loc.Section = p.Section.ID
					page := cmp.Or(p.Section.Page, sidebarrules.MaxPage)
					rows[p.Section.ID] = max(rows[p.Section.ID], (n+page-1)/page*page)
					return rows, loc
				}
			}
		}
	}
	return rows, loc
}

type sidebarRulesResponse struct {
	Src      string           `json:"src"`
	Platform string           `json:"platform"`
	Org      string           `json:"org"`
	Warnings []string         `json:"warnings"`
	Stack    []sidebarRuleRow `json:"stack"`
	// Preview is the sidebar these rules draw, for a dry run.
	Preview *sidebarResponse `json:"preview,omitempty"`
}

// sidebarRuleRow is one resolved section or tab, top to bottom as drawn.
type sidebarRuleRow struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Tab      bool   `json:"tab,omitempty"`
	When     string `json:"when,omitempty"`
	Else     bool   `json:"else,omitempty"`
	Hide     bool   `json:"hide,omitempty"`
	Platform bool   `json:"platform,omitempty"`
}

// serveSidebarRules serves GET and PUT /api/sidebar/rules: the viewer's own layer, its warnings and
// the stack it resolves to. PUT ?dry=1 checks and previews without saving.
func (h *sessionsHandler) serveSidebarRules(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || strings.TrimSpace(user.ID) == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	h.serveSidebarRulesFor(w, r, user.ID)
}

// viewerFor is userID as the dashboard shows them to modules: the signed-in caller when it is them,
// else (the agent route acting for its owner) read from the store, so per-person overlays still match.
func (h *sessionsHandler) viewerFor(ctx context.Context, userID string) moduleapi.Viewer {
	if v := viewerFrom(ctx); v.UserID == userID {
		return v
	}
	v := moduleapi.Viewer{UserID: userID, Surface: moduleapi.SurfaceDashboard}
	if p, ok, err := h.chatStore.UserByID(ctx, userID); err != nil {
		slog.WarnContext(ctx, "sidebar: read owner failed", "user", userID, "error", err)
	} else if ok {
		v.Email, v.Name = p.Email, p.Name
	}
	return v
}

func (h *sessionsHandler) serveSidebarRulesFor(w http.ResponseWriter, r *http.Request, userID string) {
	ctx := r.Context()
	var src string
	switch r.Method {
	case http.MethodGet:
		var err error
		if src, err = h.chatStore.SidebarRules(ctx, userID); err != nil {
			slog.ErrorContext(ctx, "sidebar: read rules failed", "error", err)
			http.Error(w, "failed to read sidebar rules", http.StatusInternalServerError)
			return
		}
	case http.MethodPut:
		var body struct {
			Src string `json:"src"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4*sidebarrules.MaxLayerBytes)).Decode(&body); err != nil {
			http.Error(w, "want {\"src\": \"…\"}", http.StatusBadRequest)
			return
		}
		if len(body.Src) > sidebarrules.MaxLayerBytes {
			http.Error(w, "rules larger than "+strconv.Itoa(sidebarrules.MaxLayerBytes)+" bytes", http.StatusRequestEntityTooLarge)
			return
		}
		src = body.Src
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	st, err := h.sidebarStack(src)
	if err != nil {
		slog.ErrorContext(ctx, "sidebar: resolve rules failed", "error", err)
		http.Error(w, "failed to resolve sidebar rules", http.StatusInternalServerError)
		return
	}
	var platform strings.Builder
	platform.WriteString(sidebarrules.Platform())
	for _, l := range h.chatExt.SidebarLayers() {
		platform.WriteString("\n# " + l.Name + "\n" + l.Src)
	}
	resp := sidebarRulesResponse{Src: src, Platform: platform.String(), Org: h.sidebarOrgRules, Warnings: nonNil(st.Warnings)}
	for _, s := range st.Sections {
		row := sidebarRuleRow{ID: s.ID, Title: s.Title, Tab: s.Tab, Else: s.Else, Hide: s.Hide, Platform: s.Platform}
		if s.When != nil {
			row.When = s.When.String()
		}
		resp.Stack = append(resp.Stack, row)
	}
	if r.Method == http.MethodPut {
		if r.URL.Query().Get("dry") != "" {
			q := parseSidebarQuery(r.URL.Query())
			preview, err := h.sidebar(ctx, h.viewerFor(ctx, userID), func() (string, error) { return src, nil }, q, time.Now())
			if err != nil {
				slog.ErrorContext(ctx, "sidebar: preview failed", "error", err)
				http.Error(w, "failed to preview", http.StatusInternalServerError)
				return
			}
			resp.Preview = &preview
		} else if err := h.chatStore.SetSidebarRules(ctx, userID, src); err != nil {
			slog.ErrorContext(ctx, "sidebar: save rules failed", "error", err)
			http.Error(w, "failed to save sidebar rules", http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, resp)
}
