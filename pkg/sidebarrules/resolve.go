package sidebarrules

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// Stack is the resolved list of sections, top to bottom as drawn.
type Stack struct {
	Sections []*Section // sections and tabs, in list order
	Warnings []string
}

// staleAsks is core's other protected section: like needs-you, only the platform layer defines it.
const staleAsks = "stale-asks"

// Claim is when a module's protected section picks: before needs-you (a chat it holds is no
// ask), or right after the asks.
type Claim int

const (
	ClaimNone Claim = iota
	ClaimAhead
	ClaimBehind
)

// Layer is one rule file; Platform marks the trusted base layer, which alone may define
// protected sections and renderers.
type Layer struct {
	Name, Src string
	Platform  bool
	// Module marks a module's rules, trusted like the platform's but only adding sections. In either
	// trusted layer, the ids in Ahead and Behind become protected sections that pick with that Claim.
	Module        bool
	Ahead, Behind []string
}

// protected reports whether later layers may only tune and move s.
func (s *Section) protected() bool {
	return s.ID == NeedsYou || s.ID == staleAsks || s.Claim != ClaimNone
}

// Resolve applies layers in order. The first must be the platform layer and must resolve on its
// own; any later layer that fails to parse, apply or validate is skipped with a warning.
func Resolve(layers []Layer, known Facts, values Values) (st Stack, err error) {
	if len(layers) == 0 || !layers[0].Platform {
		return st, fmt.Errorf("the first layer must be the platform layer")
	}
	for _, l := range layers[1:] {
		if l.Platform {
			return st, fmt.Errorf("only the first layer can be the platform layer")
		}
	}
	lets := Lets{} // a let is visible to its own layer and every later one
	for _, l := range layers {
		next, warns, lerr := applyLayer(st.Sections, l, known, values, lets)
		for _, w := range warns {
			st.Warnings = append(st.Warnings, l.Name+": "+w)
		}
		if lerr != nil {
			if l.Platform {
				return Stack{}, fmt.Errorf("platform layer %s: %w", l.Name, lerr)
			}
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: %v (layer ignored)", l.Name, lerr))
			continue
		}
		st.Sections = next
	}
	st.Sections = present(st.Sections, known, &st.Warnings)
	return st, nil
}

// applyLayer never panics into the caller: a malformed layer becomes an error.
func applyLayer(cur []*Section, l Layer, known Facts, values Values, lets Lets,
) (next []*Section, warns []string, err error) {
	saved := lets.snapshot()
	defer func() {
		if err != nil {
			lets.restore(saved)
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("sidebar rules: layer panicked", "layer", l.Name, "panic", r)
			next, err = nil, fmt.Errorf("internal error")
		}
	}()
	ops, warns, err := Parse(l.Src, lets)
	if err != nil {
		return nil, warns, err
	}
	var good []Op
	for _, op := range ops {
		if op.Kind == "let" {
			// A let that names a fact no module registers, or uses one wrongly, would skip every
			// section using it, Needs you included: the let goes back to what it was instead.
			probe := &Section{When: lets[op.ID].X}
			if missing := unknownFacts(probe, known); len(missing) > 0 {
				warns = append(warns, fmt.Sprintf("line %d: let %s uses unknown facts %v (skipped)", op.Line, op.ID, missing))
				undoLet(lets, saved, op.ID)
			} else if terr := typeCheck(probe, known); terr != nil {
				warns = append(warns, fmt.Sprintf("line %d: %v (let %s skipped)", op.Line, terr, op.ID))
				undoLet(lets, saved, op.ID)
			}
			continue
		}
		if op.Kind == opSection {
			if terr := typeCheck(op.Section, known); terr != nil {
				warns = append(warns, fmt.Sprintf("line %d: %v (section %s skipped)", op.Line, terr, op.ID))
				continue
			}
			// Tuned with a fact no module registers, a protected section would drop out whole, and with
			// it what it keeps from Needs you: it keeps its own instead.
			missing := unknownFacts(op.Section, known)
			i := slices.IndexFunc(cur, func(s *Section) bool { return s.ID == op.ID })
			if len(missing) > 0 && i >= 0 && cur[i].protected() {
				warns = append(warns, fmt.Sprintf("line %d: %s uses unknown facts %v (skipped)", op.Line, op.ID, missing))
				continue
			}
			warns = append(warns, lint(op.Section, values)...)
		}
		good = append(good, op)
	}
	if l.Platform || l.Module {
		for _, op := range good {
			if op.Section != nil {
				op.Section.Platform = true
				switch {
				case slices.Contains(l.Ahead, op.ID):
					op.Section.Claim = ClaimAhead
				case slices.Contains(l.Behind, op.ID):
					op.Section.Claim = ClaimBehind
				}
			}
		}
	}
	next = slices.Clone(cur)
	warns = append(warns, apply(&next, good, l)...)
	if err := validate(present(next, known, nil)); err != nil {
		return nil, warns, err
	}
	return next, warns, nil
}

// undoLet puts let name back to what it was before this layer.
func undoLet(lets Lets, saved map[string]Expr, name string) {
	if x, ok := saved[name]; ok {
		lets[name].X = x
	} else {
		delete(lets, name)
	}
}

// present drops sections naming a fact no running module provides (a disabled module's).
func present(secs []*Section, known Facts, warn *[]string) []*Section {
	var kept []*Section
	for _, s := range secs {
		if missing := unknownFacts(s, known); len(missing) > 0 {
			if warn != nil && !s.Platform { // a platform section of a module that is off is expected
				*warn = append(*warn, fmt.Sprintf("section %s skipped: unknown facts %v", s.ID, missing))
			}
			continue
		}
		kept = append(kept, s)
	}
	return kept
}

//nolint:gocyclo // one guard per layer kind and statement
func apply(secs *[]*Section, ops []Op, l Layer) (warns []string) {
	skip := func(op Op, format string, a ...any) {
		warns = append(warns, fmt.Sprintf("line %d: ", op.Line)+fmt.Sprintf(format, a...)+" (skipped)")
	}
	idx := func(id string) int { return slices.IndexFunc(*secs, func(s *Section) bool { return s.ID == id }) }
	trusted := l.Platform || l.Module
	prev := "" // the last section this file added: unplaced new sections follow it, in file order
	for _, op := range ops {
		i := idx(op.ID)
		guarded := !trusted && i >= 0 && (*secs)[i].protected()
		if guarded && op.Kind == opSection {
			if err := tune(*secs, op.Section); err != nil {
				skip(op, "%v", err)
			}
			continue
		}
		if guarded && (op.Kind != "move" || op.ID == NeedsYou) {
			skip(op, "%s is Poseidon's; you can only tune or move it", op.ID)
			continue
		}
		if l.Module && (op.Kind != opSection || i >= 0) {
			skip(op, "a module's rules only add new sections (%s)", op.ID)
			continue
		}
		if !trusted && op.Kind == opSection && op.Section.Render != "" {
			skip(op, "only the platform layer picks renderers")
			continue
		}
		if op.Kind == opSection && op.Section.When == nil && !op.Section.Else && !op.Section.Tab {
			skip(op, "section %s needs a when or else", op.ID)
			continue
		}
		switch op.Kind {
		case opSection:
			s := op.Section
			if r := s.Place.Ref; r == op.ID {
				skip(op, "%s can't be placed %s itself", op.ID, s.Place.Kind)
				continue
			} else if r != "" && idx(r) < 0 {
				skip(op, "place %s %s: no such section%s", s.Place.Kind, r, didYouMean(*secs, r))
				continue
			}
			if i >= 0 {
				if s.Place.Kind == "" {
					(*secs)[i] = s // replace in place
					continue
				}
				*secs = slices.Delete(*secs, i, i+1)
			}
			p := s.Place
			switch {
			case p.Kind != "":
			case s.Tab:
				p = Position{Kind: "last"}
			case prev != "":
				p = Position{Kind: posAfter, Ref: prev}
			default:
				p = underTop(*secs)
			}
			if err := placeAt(secs, s, p); err != nil {
				skip(op, "%v", err)
				continue
			}
			prev = s.ID
		case "drop":
			if i < 0 {
				skip(op, "no section %s%s", op.ID, didYouMean(*secs, op.ID))
				continue
			}
			if (*secs)[i].Else {
				skip(op, "%s is the else section; replace it instead of dropping it", op.ID)
				continue
			}
			*secs = slices.Delete(*secs, i, i+1)
		case "move":
			if i < 0 {
				skip(op, "no section %s%s", op.ID, didYouMean(*secs, op.ID))
				continue
			}
			s := (*secs)[i]
			if op.To.Ref == op.ID {
				skip(op, "%s can't move %s itself", op.ID, op.To.Kind)
				continue
			}
			if op.To.Ref != "" && idx(op.To.Ref) < 0 {
				skip(op, "no section %s%s", op.To.Ref, didYouMean(*secs, op.To.Ref))
				continue
			}
			*secs = slices.Delete(*secs, i, i+1)
			_ = placeAt(secs, s, op.To)
		}
	}
	return warns
}

// underTop is where a file's first unplaced new section goes: right under needs-you and the
// sections that pick right after the asks.
func underTop(secs []*Section) Position {
	ref := ""
	for _, s := range secs {
		if s.ID == NeedsYou || s.Claim == ClaimBehind {
			ref = s.ID
		}
	}
	if ref == "" {
		return Position{Kind: "first"}
	}
	return Position{Kind: posAfter, Ref: ref}
}

func placeAt(secs *[]*Section, s *Section, p Position) error {
	at := len(*secs)
	switch p.Kind {
	case "first":
		at = 0
	case "before", posAfter:
		i := slices.IndexFunc(*secs, func(x *Section) bool { return x.ID == p.Ref })
		if i < 0 {
			return fmt.Errorf("place %s %s: no such section%s", p.Kind, p.Ref, didYouMean(*secs, p.Ref))
		}
		at = i
		if p.Kind == posAfter {
			at++
		}
	}
	*secs = slices.Insert(*secs, at, s)
	return nil
}

func didYouMean(secs []*Section, id string) string {
	guess := strings.ReplaceAll(id, "_", "-")
	if guess != id && slices.ContainsFunc(secs, func(x *Section) bool { return x.ID == guess }) {
		return fmt.Sprintf(" (did you mean %s?)", guess)
	}
	return ""
}

func validate(all []*Section) error {
	secs := Sections(all)
	if len(secs) > MaxSections {
		return fmt.Errorf("more than %d sections", MaxSections)
	}
	if !slices.ContainsFunc(secs, func(s *Section) bool { return s.ID == NeedsYou }) {
		return fmt.Errorf("needs-you is missing")
	}
	seen := map[string]bool{}
	elses := 0
	for _, s := range secs {
		if seen[s.ID] {
			return fmt.Errorf("section %s defined twice", s.ID)
		}
		seen[s.ID] = true
		if s.Else {
			elses++
		}
		if s.ID == NeedsYou && (s.Fold || s.Page > 0) {
			return fmt.Errorf("needs-you can't fold or page")
		}
		if s.Also && s.protected() {
			return fmt.Errorf("%s holds its chats; it can't show copies", s.ID)
		}
	}
	if elses != 1 {
		return fmt.Errorf("exactly one else section")
	}
	return nil
}

type use struct {
	fact string
	want FactType // 0 = any registered type
}

// atoms lists every use of a fact in a section, with the type that use needs.
func atoms(s *Section) []use {
	var out []use
	var walk func(Expr)
	walk = func(e Expr) {
		switch x := e.(type) {
		case And:
			walk(x.L)
			walk(x.R)
		case Or:
			walk(x.L)
			walk(x.R)
		case Not:
			walk(x.X)
		case Ref:
			walk(x.Let.X)
		case Bool:
			out = append(out, use{x.Fact, TBool})
		case Eq:
			out = append(out, use{x.Fact, TText})
		case In:
			out = append(out, use{x.Fact, TTextSet})
		case Within:
			out = append(out, use{x.Fact, TTime})
		case Since:
			out = append(out, use{x.Fact, TTime})
		case Contains:
			out = append(out, use{x.Fact, TTextLike})
		case Cmp:
			out = append(out, use{x.Fact, TInt})
		}
	}
	if s.When != nil {
		walk(s.When)
	}
	if s.SortFact != "" {
		out = append(out, use{s.SortFact, TSortable})
	}
	switch {
	case s.GroupBy != "" && s.GroupUnit != "":
		out = append(out, use{s.GroupBy, TTime})
	case s.GroupBy != "":
		out = append(out, use{s.GroupBy, TTextLike})
	}
	return out
}

// unknownFacts names facts no running module registers: the section is skipped, not an error.
func unknownFacts(s *Section, known Facts) []string {
	var out []string
	for _, u := range atoms(s) {
		if known[u.fact] == 0 && !slices.Contains(out, u.fact) {
			out = append(out, u.fact)
		}
	}
	slices.Sort(out)
	return out
}

// typeCheck rejects a registered fact used as the wrong type, with how to use it instead.
func typeCheck(s *Section, known Facts) error {
	for _, u := range atoms(s) {
		got := known[u.fact]
		textual := got == TText || got == TTextSet
		if got == 0 || u.want == 0 || got == u.want || (u.want == TTextLike || u.want == TBool) && textual {
			continue
		}
		if u.want == TSortable {
			if got == TTime || got == TInt {
				continue
			}
			return fmt.Errorf("sort takes a time or number fact, and %s is neither", u.fact)
		}
		var how string
		switch got {
		case TBool:
			how = fmt.Sprintf("use it bare: when %s", u.fact)
		case TText:
			how = fmt.Sprintf(`compare it: %s = "value", or test it has a value: when %s`, u.fact, u.fact)
		case TTextSet:
			how = fmt.Sprintf(`test membership: "value" in %s`, u.fact)
		case TTime:
			how = fmt.Sprintf("%s within 7d, or %s older than 7d", u.fact, u.fact)
		case TInt:
			how = fmt.Sprintf("compare it: %s > 0", u.fact)
		}
		return fmt.Errorf("%s can't be used that way; %s", u.fact, how)
	}
	return nil
}

// Sections are the list's sections, without its tabs.
func Sections(all []*Section) []*Section {
	return slices.DeleteFunc(slices.Clone(all), func(s *Section) bool { return s.Tab })
}

// Tabs are the list's tabs, in order.
func Tabs(all []*Section) []*Section {
	return slices.DeleteFunc(slices.Clone(all), func(s *Section) bool { return !s.Tab })
}

// DisplayOrder is the list as written, with needs-you always on top.
func DisplayOrder(all []*Section) []*Section {
	out := Sections(all)
	if i := slices.IndexFunc(out, func(s *Section) bool { return s.ID == NeedsYou }); i > 0 {
		s := out[i]
		out = slices.Insert(slices.Delete(out, i, i+1), 0, s)
	}
	return out
}

// ClaimOrder is who picks first: the protected sections (ahead, needs-you, stale-asks, behind),
// then the rest top to bottom, then else. An also section picks separately, every chat it matches.
func ClaimOrder(all []*Section) []*Section {
	secs := Sections(all)
	out := ahead(all)
	for _, id := range []string{NeedsYou, staleAsks} {
		if i := slices.IndexFunc(secs, func(s *Section) bool { return s.ID == id }); i >= 0 {
			out = append(out, secs[i])
		}
	}
	for _, s := range secs {
		if s.Claim == ClaimBehind {
			out = append(out, s)
		}
	}
	for _, s := range secs {
		if !s.protected() && !s.Else && !s.Also {
			out = append(out, s)
		}
	}
	for _, s := range secs {
		if s.Else {
			out = append(out, s)
		}
	}
	return out
}

// ahead are the sections that pick before needs-you, in list order.
func ahead(all []*Section) []*Section {
	return slices.DeleteFunc(Sections(all), func(s *Section) bool { return s.Claim != ClaimAhead })
}

// lint warns about conditions that parse but can never match the way the author meant.
func lint(s *Section, values Values) []string {
	var out []string
	var walk func(Expr)
	walk = func(e Expr) {
		switch x := e.(type) {
		case And:
			walk(x.L)
			walk(x.R)
		case Or:
			walk(x.L)
			walk(x.R)
		case Not:
			walk(x.X)
		case Eq:
			if vals := values[x.Fact]; vals != nil && !slices.Contains(vals, x.Val) {
				out = append(out, fmt.Sprintf("line %d: %s is never %q; it is one of %s",
					s.Line, x.Fact, x.Val, strings.Join(vals, ", ")))
			}
		case In:
			if x.Fact == "pr.repo" && !strings.Contains(x.Val, "/") {
				out = append(out, fmt.Sprintf(`line %d: repos are owner/repo, so %q matches nothing; `+
					`write "<owner>/%s" in pr.repo, or pr.repo contains %q`, s.Line, x.Val, x.Val, x.Val))
			}
		}
	}
	if s.When != nil {
		walk(s.When)
	}
	return out
}

// tune applies a later layer's look-only changes to a protected section: its title, show-empty,
// sort, for sections other than needs-you fold and page, and hide or show for one picking ahead.
func tune(secs []*Section, t *Section) error {
	i := slices.IndexFunc(secs, func(s *Section) bool { return s.ID == t.ID })
	if i < 0 {
		return fmt.Errorf("no section %s", t.ID)
	}
	if t.Else || t.Also || t.Render != "" || t.Place.Kind != "" || t.GroupBy != "" {
		return fmt.Errorf("%s keeps Poseidon's place and look; you can change its title, show-empty, sort, fold and page, "+
			"and hide or show one that picks ahead of needs-you", t.ID)
	}
	// Narrowing a protected section only lets chats go; they fall to the sections below.
	if t.When != nil && t.ID == NeedsYou {
		return fmt.Errorf("needs-you picks what Poseidon says; add a trigger with: let needs_you = needs_you or <condition>")
	}
	if t.When != nil && t.ID != NeedsYou && !narrows(t.When, secs[i].When) {
		return fmt.Errorf("%s can only be narrowed: when %s and <condition>", t.ID, secs[i].When)
	}
	if (t.Hide || t.Show) && secs[i].Claim != ClaimAhead {
		return fmt.Errorf("%s can't be hidden or shown", t.ID)
	}
	if t.ID == NeedsYou && (t.Fold || t.Page > 0) {
		return fmt.Errorf("needs-you can't fold or page")
	}
	c := *secs[i]
	if t.When != nil {
		c.When = t.When
	}
	c.Title = cmp.Or(t.Title, c.Title)
	c.ShowEmpty = c.ShowEmpty || t.ShowEmpty
	c.Fold = c.Fold || t.Fold
	if t.Hide || t.Show {
		c.Hide = t.Hide
	}
	if t.Page > 0 {
		c.Page = t.Page
	}
	if t.SortFact != "" {
		c.SortFact, c.SortAsc = t.SortFact, t.SortAsc
	}
	secs[i] = &c
	return nil
}

// narrows reports whether e is "orig and ...": orig appears as a top-level and-term, so e can only
// let chats go, never take more.
func narrows(e, orig Expr) bool {
	if e.String() == orig.String() {
		return true
	}
	if x, ok := e.(And); ok {
		return narrows(x.L, orig) || narrows(x.R, orig)
	}
	return false
}
