package sidebarrules

import (
	"maps"
	"strings"
	"testing"
	"time"
)

// facts are core's plus what a pinning module and a scheduling module register.
var facts = func() Facts {
	f := Facts{"pinned": TBool, "pin.rank": TInt, "snoozed": TBool, "snooze.until": TTime, "routine": TText}
	maps.Copy(f, coreFacts)
	return f
}()

var facts2 = facts

// pins is a module layer adding pinned, folders and snoozed sections.
var pins = Layer{Name: "pins", Module: true, Ahead: []string{"snoozed"}, Behind: []string{"pinned"}, Src: `
section pinned "Pinned"
  when pinned
  sort pin.rank asc
  render pinned
  place after stale-asks
section folders "Folders"
  when folders
  render folders
section snoozed "Snoozed"
  when snoozed
  sort snooze.until asc
  fold
  place after done
`}

func withPins(personal Layer) []Layer {
	return []Layer{PlatformLayer(), pins, personal}
}

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		name, layer string
		warn        string // substring of the only warning, "" for none
		order       string // resolved list, top to bottom; a hidden section is -<id>
	}{
		{"platform alone", "", "", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a new section goes under the top ones", "section own \"Own\"\n  when shared\n", "", "needs-you stale-asks pinned own waiting working open earlier done snoozed -background"},
		{"place", "section own \"Own\"\n  when shared\n  place before done\n", "", "needs-you stale-asks pinned waiting working open earlier own done snoozed -background"},
		{"replace keeps position", "section open \"Open\"\n  when not done\n", "", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a replacement needs a when", "section working \"Working\"\n  fold\n", "needs a when or else", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a bad anchor keeps the section it would replace", "section working \"Working\"\n  when state = \"working\"\n  place after nowhere\n", "no such section", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a self anchor keeps the section", "section working \"Working\"\n  when state = \"working\"\n  place after working\n", "placed after itself", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a move after itself keeps the section", "move working after working\n", "move after itself", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"move", "move done after open\n", "", "needs-you stale-asks pinned waiting working open done earlier snoozed -background"},
		{"protected can't be replaced", "section needs-you \"Asks\"\n  when shared\n", "picks what Poseidon says", ""},
		{"needs-you's let can be widened", "let needs_you = needs_you or \"o/core\" in pr.repo\n", "", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a let can't be redefined", "let needs_you = shared\n", "only needs_you takes additions", ""},
		{"a widening with an unknown fact is undone", "let needs_you = needs_you or pr.signoff_stuck\n", "unknown facts [pr.signoff_stuck]", ""},
		{"protected can't be dropped", "drop snoozed\n", "is Poseidon's", ""},
		{"needs-you can't move", "move needs-you last\n", "is Poseidon's", ""},
		{"pinned can move", "move pinned last\n", "", "needs-you stale-asks waiting working open earlier done snoozed -background pinned"},
		{"fallback must stay", "drop earlier\n", "replace it instead", ""},
		{"typo in an anchor", "section x \"X\"\n  when shared\n  place after needs_you\n", "did you mean needs-you", ""},
		{"unquoted literal", "section x \"X\"\n  when state = you\n", "quoted value", ""},
		{"unknown fact skips section", "section x \"X\"\n  when github.ci_red\n", "unknown facts", ""},
		{"bad sort", "section x \"X\"\n  when shared\n  sort state asc\n", "sort takes a time or number", ""},
		{"truncated statements", "move\n", "want: move", ""},
		{"wrong type is an error", "section x \"X\"\n  when pr.repo = \"o/r\"\n", "test membership: \"value\" in pr.repo", ""},
		{"group needs a time fact", "section x \"X\"\n  when shared\n  group week(pin.rank)\n", "pin.rank can't be used that way; compare it", ""},
		{"only platform picks renderers", "section x \"X\"\n  when shared\n  render pinned\n", "renderers", ""},
		{"every use is type-checked", "section x \"X\"\n  when not touched\n  sort touched desc\n", "touched can't be used", ""},
		{"quoted operator word is a value", "section x \"X\"\n  when \"o/not\" in pr.repo\n", "", "needs-you stale-asks pinned x waiting working open earlier done snoozed -background"},
		{"huge duration", "section x \"X\"\n  when touched within 99999999999w\n", "10 years", ""},
		{"one bad section keeps the rest", "section x \"X\"\n  when shared\n  group nonsense(touched)\nsection y \"Y\"\n  when shared\n", "section x skipped", "needs-you stale-asks pinned y waiting working open earlier done snoozed -background"},
		{"look-only tuning of a protected section", "section needs-you \"Asks for me\"\n  show-empty\nsection pinned \"Pinned\"\n  fold\n", "", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"needs-you can't fold", "section needs-you \"N\"\n  fold\n", "can't fold", ""},
		{"pinned can be narrowed", "section pinned \"Pinned\"\n  when pinned and not done\n", "", "needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"pinned can't be widened", "section pinned \"Pinned\"\n  when shared\n", "can only be narrowed", ""},
		{"stale-asks can be narrowed", "section stale-asks \"Old asks\"\n  when needs_you and not shared\n", "", ""},
		{"needs-you can't be narrowed", "section needs-you \"N\"\n  when needs_you and touched within 14d and shared\n", "picks what Poseidon says", ""},
		{"let names a condition", "let mine = not shared\nsection x \"X\"\n  when mine and touched since monday\n", "", "needs-you stale-asks pinned x waiting working open earlier done snoozed -background"},
		{"enum typo is flagged", "section x \"X\"\n  when state = \"Working\"\n", "never \"Working\"", ""},
		{"a source no channel claims is flagged", "section x \"X\"\n  when source = \"gchat\"\n", "never \"gchat\"", ""},
		{"short repo name is flagged", "section x \"X\"\n  when \"acme-backend\" in pr.repo\n", "owner/repo", ""},
		{"only needs_you takes additions", "let mine = not shared\nlet mine = mine or shared\n", "only needs_you", ""},
		{"duplicate in one layer", "section x \"X\"\n  when shared\nsection x \"Y\"\n  when shared\n", "twice", "needs-you stale-asks pinned x waiting working open earlier done snoozed -background"},
		{"when and else", "section x \"X\"\n  when shared\n  else\n", "replaces when", ""},
		{"background can be shown and folded", "section background \"Quiet runs\"\n  show\n  fold\n", "", "needs-you stale-asks pinned waiting working open earlier done snoozed background"},
		{"a tuning with an unknown fact keeps the protected section", "section background \"B\"\n  show\n  sort nope asc\n", "unknown facts [nope]",
			"needs-you stale-asks pinned waiting working open earlier done snoozed -background"},
		{"a protected section can't be hidden", "section pinned \"Pinned\"\n  hide\n", "can't be hidden or shown", ""},
		{"hide and show clash", "section x \"X\"\n  when shared\n  hide\n  show\n", "not both", ""},
		{"hash inside a title", "section x \"PR #1\" # note\n  when shared\n", "", "needs-you stale-asks pinned x waiting working open earlier done snoozed -background"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := Resolve(withPins(Layer{Name: "me", Src: tc.layer}), facts, CoreValues("google_chat"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.warn == "" && len(st.Warnings) > 0 || tc.warn != "" && (len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], tc.warn)) {
				t.Fatalf("warnings %v, want %q", st.Warnings, tc.warn)
			}
			var ids []string
			for _, s := range Sections(st.Sections) {
				ids = append(ids, map[bool]string{true: "-"}[s.Hide]+s.ID)
			}
			if want := tc.order; want != "" && strings.Join(ids, " ") != want {
				t.Fatalf("order %v, want %s", ids, want)
			}
		})
	}
}

func TestResolveWithoutModules(t *testing.T) {
	st, err := Resolve([]Layer{PlatformLayer()}, coreFacts, CoreValues("google_chat"))
	if err != nil || len(st.Warnings) > 0 {
		t.Fatalf("platform alone on core facts: %v %v", err, st.Warnings)
	}
	var ids []string
	for _, s := range Sections(st.Sections) {
		ids = append(ids, s.ID)
	}
	if got := strings.Join(ids, " "); got != "needs-you stale-asks waiting working open earlier done background" {
		t.Fatalf("order %s", got)
	}
}

func TestResolveLayersNamingAbsentSections(t *testing.T) {
	mine := Layer{Name: "me", Src: "section pinned \"P\"\n  fold\nmove snoozed last\nsection x \"X\"\n  when shared\n  place after pinned\n"}
	st, err := Resolve([]Layer{PlatformLayer(), mine}, coreFacts, CoreValues("google_chat"))
	if err != nil || len(st.Warnings) != 3 {
		t.Fatalf("a personal layer naming a module's sections with the module off: %v %v", err, st.Warnings)
	}
	rogue := Layer{Name: "m", Module: true, Src: "section open \"Mine\"\n  when shared\ndrop done\n"}
	st, err = Resolve([]Layer{PlatformLayer(), rogue}, coreFacts, CoreValues("google_chat"))
	if err != nil || len(st.Warnings) != 2 || !strings.Contains(st.Warnings[0], "only add new sections") {
		t.Fatalf("a module replacing or dropping core's sections: %v %v", err, st.Warnings)
	}
}

func TestEvaluate(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ago := func(d int) time.Time { return now.Add(-time.Duration(d) * 24 * time.Hour) }
	chat := func(id string, f map[string]any) Chat { return Chat{ID: id, Title: id, Facts: f} }
	chats := []Chat{
		chat("pinned-ask", map[string]any{"state": "you", "pinned": true, "pin.rank": 0, "touched": ago(1)}),
		chat("snoozed-ask", map[string]any{"state": "you", "snoozed": true, "snooze.until": now.Add(time.Hour), "touched": ago(1)}),
		chat("ask", map[string]any{"state": "you", "touched": ago(30)}),
		chat("asked-review", map[string]any{"state": "you", "touched": ago(4)}),
		chat("review", map[string]any{"state": "waiting", "touched": ago(2), "pr.repo": []string{"o/core"}}),
		chat("fresh", map[string]any{"state": "open", "touched": ago(3)}),
		chat("stale", map[string]any{"state": "open", "touched": ago(9)}),
		chat("finished", map[string]any{"state": "done", "done": true, "touched": ago(0)}),
		chat("background-ask", map[string]any{"state": "you", "taint": "background", "touched": ago(1)}),
	}
	mine := "section core \"Core PRs\"\n  when \"O/Core\" in pr.repo\n"
	for _, tc := range []struct {
		name, layer, want string
	}{
		{"platform default: asks beat pins, old asks fold, snoozes hide asks", "", "needs-you:pinned-ask needs-you:asked-review stale-asks:ask waiting:review open:fresh earlier:stale done:finished snoozed:snoozed-ask background:background-ask"},
		{"a widened let reaches needs-you and stale-asks", "let needs_you = needs_you or state = \"waiting\" or done\n", "needs-you:finished needs-you:pinned-ask needs-you:review needs-you:asked-review stale-asks:ask open:fresh earlier:stale snoozed:snoozed-ask background:background-ask"},
		{"a personal section sits and picks right under the top ones", mine, "needs-you:pinned-ask needs-you:asked-review stale-asks:ask core:review open:fresh earlier:stale done:finished snoozed:snoozed-ask background:background-ask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := Resolve(withPins(Layer{Name: "me", Src: tc.layer}), facts, CoreValues("google_chat"))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range Evaluate(st, chats, now, time.UTC, nil) {
				for _, g := range p.Groups {
					for _, c := range g.Chats {
						got = append(got, p.Section.ID+":"+c.ID)
					}
				}
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), tc.want)
			}
		})
	}
	t.Run("an also section shows chats without taking them", func(t *testing.T) {
		st, _ := Resolve(withPins(Layer{Name: "me", Src: "section asks \"Asks\"\n  when state = \"you\"\n  also\n"}), facts, CoreValues("google_chat"))
		var got []string
		for _, p := range Evaluate(st, chats, now, time.UTC, nil) {
			for _, c := range p.Groups[0].Chats {
				if p.Section.ID == "asks" || c.ID == "ask" {
					got = append(got, p.Section.ID+":"+c.ID+"@"+c.Home)
				}
			}
		}
		if want := "stale-asks:ask@ asks:snoozed-ask@snoozed asks:pinned-ask@needs-you asks:background-ask@background asks:asked-review@needs-you asks:ask@stale-asks"; strings.Join(got, " ") != want {
			t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
		}
	})
	t.Run("contains, numbers and grouping by a set fact", func(t *testing.T) {
		cs := []Chat{
			{ID: "a", Title: "a", Facts: map[string]any{"state": "open", "touched": ago(1), "title": "Daily Trace run", "children": 3, "pr.repo": []string{"o/x", "o/y"}}},
			{ID: "b", Title: "b", Facts: map[string]any{"state": "open", "touched": ago(2), "title": "other", "children": 0, "pr.repo": []string{"o/y"}}},
		}
		src := "section r \"R\"\n  when title contains \"trace\" and children > 0\nsection g \"G\"\n  when pr.repo contains \"o/\"\n  also\n  group pr.repo\n"
		st, _ := Resolve(withPins(Layer{Name: "me", Src: src}), facts2, CoreValues("google_chat"))
		got := map[string]string{}
		for _, p := range Evaluate(st, cs, now, time.UTC, nil) {
			for _, g := range p.Groups {
				for _, c := range g.Chats {
					got[p.Section.ID+"/"+g.Label] += c.ID
				}
			}
		}
		if got["r/"] != "a" || got["g/o/x"] != "a" || got["g/o/y"] != "ab" {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("presence and hide", func(t *testing.T) {
		cs := []Chat{
			{ID: "r1", Facts: map[string]any{"state": "open", "touched": ago(1), "routine": "Daily"}},
			{ID: "r2", Facts: map[string]any{"state": "open", "touched": ago(2), "routine": "Daily"}},
			{ID: "n", Facts: map[string]any{"state": "open", "touched": ago(1)}},
		}
		src := "section runs \"Runs\"\n  when routine\n  group routine\nsection gone \"Gone\"\n  when not routine\n  hide\n"
		st, _ := Resolve(withPins(Layer{Name: "me", Src: src}), facts2, CoreValues("google_chat"))
		for _, p := range Evaluate(st, cs, now, time.UTC, nil) {
			switch p.Section.ID {
			case "runs":
				if p.Total != 2 || len(p.Groups) != 1 || p.Groups[0].Label != "Daily" {
					t.Fatalf("runs: total %d, shown %d, more %v", p.Total, len(p.Groups[0].Chats), p.More)
				}
			case "gone":
				if p.Total != 1 || !p.Section.Hide {
					t.Fatalf("gone: %d", p.Total)
				}
			}
		}
	})
	t.Run("a section whose chats were taken says by whom", func(t *testing.T) {
		st, _ := Resolve(withPins(Layer{Name: "me", Src: "section core \"Core\"\n  when \"o/core\" in pr.repo\n  place before done\n"}), facts, CoreValues("google_chat"))
		for _, p := range Evaluate(st, chats, now, time.UTC, nil) {
			if p.Section.ID == "core" && (p.Total != 0 || p.TakenBy["waiting"] != 1) {
				t.Fatalf("core: total %d, taken by %v", p.Total, p.TakenBy)
			}
		}
	})
}

func TestRowsPerSection(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var chats []Chat
	for i := range 5 {
		f := map[string]any{"state": "open", "touched": now.Add(-time.Hour)} // all tie on touched
		if i == 4 {
			delete(f, "touched") // a null sorts last
		}
		chats = append(chats, Chat{ID: string(rune('a' + i)), Facts: f})
	}
	st, err := Resolve([]Layer{{Name: "p", Src: "section needs-you \"N\"\n  when state = \"you\"\nsection all \"All\"\n  else\n  page 2\n", Platform: true}}, facts, CoreValues("google_chat"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rows int
		want string
		more bool
	}{{0, "dc", true}, {4, "dcba", true}, {9, "dcbae", false}} {
		p := Evaluate(st, chats, now, time.UTC, map[string]int{"all": tc.rows})[1]
		var got string
		for _, c := range p.Groups[0].Chats {
			got += c.ID
		}
		if got != tc.want || p.More != tc.more {
			t.Fatalf("rows %d: got %s more=%v, want %s more=%v", tc.rows, got, p.More, tc.want, tc.more)
		}
	}
}

func TestWeekLabelAcrossDST(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2027, 4, 1, 12, 0, 0, 0, loc) // Thursday after the 2027-03-28 switch
	if _, got := week(time.Date(2027, 3, 22, 9, 0, 0, 0, loc), now, loc); got != "Last week" {
		t.Fatalf("got %q", got)
	}
}
