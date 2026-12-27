package sidebarrules

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// FactType is the type a fact registers with.
type FactType int

const (
	_ FactType = iota
	TBool
	TText
	TTextSet
	TTime
	TInt
	TTextLike // a use that takes text or a text set (contains, group)
	TSortable // a use that takes time or a number (sort)
)

// Facts maps each registered fact name to its type.
type Facts map[string]FactType

// Chat is one top-level chat with its facts.
type Chat struct {
	ID, Title string
	Facts     map[string]any
	Children  int
	Home      string // in an also section: the section that holds the chat itself
}

// Placed is one section with the chats it claimed, already sorted, grouped and paged.
type Placed struct {
	Section *Section
	Groups  []Group
	Total   int
	More    bool
	// TakenBy counts chats this section's condition matches that an earlier section claimed first.
	TakenBy map[string]int
}

// Group is a week bucket (or the one unnamed group). Key is the week's local Monday, stable
// across pages and polls; Label is what the reader sees.
type Group struct {
	Key, Label string
	Chats      []Chat
}

// Evaluate places every chat in the first section that matches it, then sorts, groups and returns
// the first rows of each section: rows[id] if the client holds that many (show more raises it),
// else the section's page. Every poll recomputes the same prefix, so nothing goes stale or skips.
//
//nolint:gocyclo // one pass: claim, sort, page and group each section
func Evaluate(st Stack, chats []Chat, now time.Time, loc *time.Location, rows map[string]int) []Placed {
	if loc == nil {
		loc = time.UTC
	}
	claimed := map[*Section][]Chat{}
	takenBy := map[*Section]map[string]int{}
	pick := func(order []*Section) {
		for _, c := range chats {
			owner := holder(order, c.Facts, now, loc, func(s, owner *Section) {
				if takenBy[s] == nil {
					takenBy[s] = map[string]int{}
				}
				takenBy[s][owner.ID]++
			})
			if owner != nil {
				claimed[owner] = append(claimed[owner], c)
			}
		}
	}
	main := ClaimOrder(st.Sections)
	pick(main)
	for _, s := range Sections(st.Sections) {
		if s.Also {
			pick([]*Section{s})
		}
	}
	home := map[string]string{}
	for _, s := range main {
		for _, c := range claimed[s] {
			home[c.ID] = s.ID
		}
	}
	out := make([]Placed, 0, len(st.Sections))
	for _, s := range DisplayOrder(st.Sections) {
		cs := claimed[s]
		if s.Also {
			cs = slices.Clone(cs)
			for i := range cs {
				cs[i].Home = home[cs[i].ID]
			}
		}
		taken := takenBy[s]
		sortFact, asc := cmp.Or(s.SortFact, "touched"), s.SortAsc
		slices.SortStableFunc(cs, func(a, b Chat) int {
			x, y := a.Facts[sortFact], b.Facts[sortFact]
			if (x == nil) != (y == nil) {
				return compare(x, y) // nulls last, whatever the direction
			}
			r := compare(x, y)
			if !asc {
				r = -r
			}
			return cmp.Or(r, cmp.Compare(b.ID, a.ID))
		})
		p := Placed{Section: s, Total: len(cs), TakenBy: taken}
		n := cmp.Or(s.Page, MaxPage)
		if r := rows[s.ID]; r > n && s.ID != NeedsYou {
			n = min(r, MaxRows)
		}
		if len(cs) > n {
			cs, p.More = cs[:n], true
		}
		if s.GroupBy == "" {
			p.Groups = []Group{{Chats: cs}}
		} else {
			at := map[string]int{}
			add := func(k, l string, c Chat) {
				i, ok := at[k]
				if !ok {
					i = len(p.Groups)
					at[k] = i
					p.Groups = append(p.Groups, Group{Key: k, Label: l})
				}
				p.Groups[i].Chats = append(p.Groups[i].Chats, c)
			}
			for _, c := range cs {
				switch v := c.Facts[s.GroupBy].(type) {
				case time.Time:
					k, l := bucket(s.GroupUnit, v, now, loc)
					add(k, l, c)
				case string:
					add(v, cmp.Or(v, "(none)"), c)
				case []string:
					if len(v) == 0 {
						add("", "(none)", c)
					}
					for _, e := range v { // a chat with several values shows under each
						add(e, e, c)
					}
				default:
					if s.GroupUnit != "" {
						add("undated", "Undated", c)
					} else {
						add("", "(none)", c)
					}
				}
			}
		}
		out = append(out, p)
	}
	return out
}

//nolint:gocyclo // one case per kind of condition
func match(e Expr, f map[string]any, now time.Time, loc *time.Location) bool {
	switch x := e.(type) {
	case And:
		return match(x.L, f, now, loc) && match(x.R, f, now, loc)
	case Or:
		return match(x.L, f, now, loc) || match(x.R, f, now, loc)
	case Not:
		return !match(x.X, f, now, loc)
	case Ref:
		return match(x.Let.X, f, now, loc)
	case Bool: // a text or set fact used bare means "has a value"
		switch v := f[x.Fact].(type) {
		case bool:
			return v
		case string:
			return v != ""
		case []string:
			return len(v) > 0
		}
		return false
	case Since:
		t, ok := f[x.Fact].(time.Time)
		if !ok || t.IsZero() {
			return false
		}
		n := now.In(loc)
		day := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
		var from time.Time
		switch x.Anchor {
		case "today":
			from = day
		case "yesterday":
			from = day.AddDate(0, 0, -1)
		case "monday":
			from = day.AddDate(0, 0, -((int(n.Weekday()) + 6) % 7))
		case unitMonth:
			from = time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, loc)
		}
		return !t.Before(from)
	case Eq:
		s, ok := f[x.Fact].(string)
		return ok && (s == x.Val) != x.Neg
	case In:
		set, _ := f[x.Fact].([]string)
		return slices.ContainsFunc(set, func(v string) bool { return strings.EqualFold(v, x.Val) })
	case Contains:
		want := strings.ToLower(x.Val)
		switch v := f[x.Fact].(type) {
		case string:
			return strings.Contains(strings.ToLower(v), want)
		case []string:
			return slices.ContainsFunc(v, func(e string) bool { return strings.Contains(strings.ToLower(e), want) })
		}
		return false
	case Cmp:
		n, ok := f[x.Fact].(int)
		if !ok {
			return false
		}
		switch x.Op {
		case ">":
			return n > x.N
		case "<":
			return n < x.N
		case ">=":
			return n >= x.N
		}
		return n <= x.N
	case Within:
		t, ok := f[x.Fact].(time.Time)
		if !ok || t.IsZero() {
			return false
		}
		recent := now.Sub(t) <= x.D
		return recent != x.Older
	}
	return false
}

func compare(a, b any) int {
	if a == nil || b == nil {
		switch {
		case a == nil && b == nil:
			return 0
		case a == nil:
			return 1
		}
		return -1
	}
	switch x := a.(type) {
	case time.Time:
		y, _ := b.(time.Time)
		return x.Compare(y)
	case int:
		y, _ := b.(int)
		return cmp.Compare(x, y)
	case string:
		y, _ := b.(string)
		return cmp.Compare(x, y)
	}
	return 0
}

// bucket names t's day, week or month in loc.
func bucket(unit string, t, now time.Time, loc *time.Location) (key, label string) {
	if t.IsZero() {
		return "undated", "Undated"
	}
	switch unit {
	case "day":
		d, n := t.In(loc), now.In(loc)
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
		today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
		key = day.Format("2006-01-02")
		switch {
		case day.Equal(today):
			return key, "Today"
		case day.AddDate(0, 0, 1).Equal(today):
			return key, "Yesterday"
		case today.Sub(day) < 7*24*time.Hour:
			return key, day.Format("Monday")
		}
		return key, day.Format("Jan 2")
	case unitMonth:
		m, n := t.In(loc), now.In(loc)
		key = m.Format("2006-01")
		if m.Year() == n.Year() && m.Month() == n.Month() {
			return key, "This month"
		}
		if m.Year() != n.Year() {
			return key, m.Format("January 2006")
		}
		return key, m.Format("January")
	}
	return week(t, now, loc)
}

// week returns t's Monday-start week in loc as a stable key (the Monday's date) and a label.
// Calendar dates, not elapsed hours, so DST weeks don't drift.
func week(t, now time.Time, loc *time.Location) (key, label string) {
	monday := func(x time.Time) time.Time {
		x = x.In(loc)
		return time.Date(x.Year(), x.Month(), x.Day()-(int(x.Weekday())+6)%7, 0, 0, 0, 0, loc)
	}
	if t.IsZero() {
		return "undated", "Undated"
	}
	w, n := monday(t), monday(now)
	key = w.Format("2006-01-02")
	switch {
	case !w.Before(n):
		return key, "This week"
	case w.AddDate(0, 0, 7).Equal(n):
		return key, "Last week"
	}
	label = w.Format("Jan 2") + " – " + w.AddDate(0, 0, 6).Format("Jan 2")
	if w.Year() != n.Year() {
		label += w.AddDate(0, 0, 6).Format(", 2006")
	}
	return key, label
}

// HoldingSections is the section that holds each chat (by its facts) as a root, in claim order:
// a tab counts the chats a drawn section holds, and its asks are the ones Needs you holds.
func HoldingSections(st Stack, facts []map[string]any, now time.Time, loc *time.Location) []*Section {
	if loc == nil {
		loc = time.UTC
	}
	order := ClaimOrder(st.Sections)
	out := make([]*Section, len(facts))
	for i, f := range facts {
		out[i] = holder(order, f, now, loc, nil)
	}
	return out
}

// holder is the first section in order that picks a chat with facts f; taken, when set, hears every
// later non-else section that matches it too, with the holder that took the chat first.
func holder(order []*Section, f map[string]any, now time.Time, loc *time.Location,
	taken func(s, owner *Section)) *Section {
	var owner *Section
	for _, s := range order {
		if !s.Else && !match(s.When, f, now, loc) {
			continue
		}
		if owner == nil {
			owner = s
			if taken == nil {
				break
			}
		} else if !s.Else {
			taken(s, owner)
		}
	}
	return owner
}

// Matches reports whether a chat with facts f is one s picks; a section or tab without a when
// picks every chat.
func (s *Section) Matches(f map[string]any, now time.Time, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	return s.When == nil || match(s.When, f, now, loc)
}
