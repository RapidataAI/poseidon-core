// Package sidebarrules parses, resolves and evaluates the sidebar's placement rules: facts about
// each chat, layered rule files (platform, org, personal), and the sections they place chats in.
package sidebarrules

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits that keep one person's file from making every request expensive.
const (
	MaxLayerBytes = 16 << 10
	MaxSections   = 32
	MaxNodes      = 64
	MaxPage       = 200
	MaxRows       = 2000 // per section, however far show more went
)

var sectionID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

func nodes(e Expr) int {
	switch x := e.(type) {
	case And:
		return 1 + nodes(x.L) + nodes(x.R)
	case Or:
		return 1 + nodes(x.L) + nodes(x.R)
	case Not:
		return 1 + nodes(x.X)
	case nil:
		return 0
	}
	return 1
}

// Section is one placement rule: the chats its When matches, and how it shows them.
type Section struct {
	ID, Title string
	When      Expr // nil when Else
	Else      bool
	Place     Position // where it goes in the list; zero = keep its place, or right under the top sections if new
	SortFact  string
	SortAsc   bool
	GroupBy   string // fact the rows are grouped by, or ""
	GroupUnit string // day, week or month for a time fact; "" for a text fact (a set: one group per value)
	Fold      bool
	// Also shows every chat the section matches as a copy, besides the section that holds it.
	Also bool
	// Tab marks a tab of the tab bar instead of a section: its when picks which chats the tab shows
	// (no when = every chat), and the sections then place those chats as usual.
	Tab       bool
	ShowEmpty bool // draw the header even when nothing is in it
	Hide      bool // picks its chats but isn't drawn: they leave the sidebar, search still finds them
	Show      bool // undoes a hide; a protected section takes hide or show only if it picks ahead
	Page      int  // rows per page; 0 = MaxPage
	Render    string
	Line      int
	Platform  bool  // defined by the platform layer or a module's
	Claim     Claim // set on a trusted layer's protected section
}

// Position is first, last, or before/after another section.
type Position struct {
	Kind string // "", first, last, before, after
	Ref  string
}

// Op is one line of a layer: a section definition, or a drop/move of an existing one.
type Op struct {
	Kind    string // section, drop, move
	Section *Section
	ID      string
	To      Position
	Line    int
}

// Parse reads one layer file. A bad line costs only its own statement or section: it comes
// back as a warning and the rest of the file still applies. err is for a file too large to read.
//
//nolint:gocyclo // one case per statement
func Parse(src string, lets Lets) (ops []Op, warns []string, err error) {
	if lets == nil {
		lets = Lets{}
	}
	var letOps []Op
	if len(src) > MaxLayerBytes {
		return nil, nil, fmt.Errorf("layer larger than %d bytes", MaxLayerBytes)
	}
	var cur *Section
	bad := map[*Section]bool{}
	warn := func(line int, format string, a ...any) {
		warns = append(warns, fmt.Sprintf("line %d: ", line)+fmt.Sprintf(format, a...))
	}
	for n, raw := range strings.Split(src, "\n") {
		line := n + 1
		text := stripComment(strings.TrimRight(raw, "\r"))
		if strings.TrimSpace(text) == "" {
			continue
		}
		indented := text[0] == ' ' || text[0] == '\t'
		toks, terr := tokenize(strings.TrimSpace(text))
		if terr != nil {
			if indented && cur != nil {
				bad[cur] = true
				warn(line, "%v (section %s skipped)", terr, cur.ID)
			} else {
				warn(line, "%v (line skipped)", terr)
			}
			continue
		}
		if !indented {
			cur = nil
			switch toks[0].v {
			case "let":
				if len(toks) < 4 || toks[1].kind != tIdent || toks[2].v != "=" || reserved[toks[1].v] {
					warn(line, "want: let <name> = <condition> (line skipped)")
					continue
				}
				name := toks[1].v
				e, lerr := parseExpr(toks[3:], lets)
				if lerr != nil {
					warn(line, "%v (let %s skipped)", lerr, name)
					continue
				}
				cell := lets[name]
				if cell == nil {
					lets[name] = &Let{Name: name, X: e}
					letOps = append(letOps, Op{Kind: "let", ID: name, Line: line})
					continue
				}
				// Only Needs you's let takes more from a later layer, and only more: its triggers stay.
				if name != needsYouLet || !widensLet(e, cell) {
					warn(line, "%s is already defined; only needs_you takes additions: "+
						"let needs_you = needs_you or ... (line skipped)", name)
					continue
				}
				old := &Let{Name: name, X: cell.X}
				cell.X = rebind(e, cell, old)
				letOps = append(letOps, Op{Kind: "let", ID: name, Line: line})
			case opSection, "tab":
				if len(toks) != 3 || toks[1].kind != tIdent || toks[2].kind != tString {
					warn(line, `want: %s <id> "<title>" (skipped)`, toks[0].v)
					cur = &Section{ID: "?"}
					bad[cur] = true
					continue
				}
				cur = &Section{ID: toks[1].v, Title: toks[2].v, Line: line, Tab: toks[0].v == "tab"}
				if !sectionID.MatchString(toks[1].v) || len([]rune(toks[2].v)) > 80 {
					warn(line, "ids are a-z, 0-9 and -, titles at most 80 characters (section skipped)")
					bad[cur] = true
				}
				ops = append(ops, Op{Kind: opSection, Section: cur, ID: cur.ID, Line: line})
			case "drop":
				if len(toks) != 2 {
					warn(line, "want: drop <id> (line skipped)")
					continue
				}
				ops = append(ops, Op{Kind: "drop", ID: toks[1].v, Line: line})
			case "move":
				var p Position
				perr := fmt.Errorf("short")
				if len(toks) >= 3 {
					p, perr = position(toks[2:])
				}
				if perr != nil {
					warn(line, "want: move <id> first|last|before <id>|after <id> (line skipped)")
					continue
				}
				ops = append(ops, Op{Kind: "move", ID: toks[1].v, To: p, Line: line})
			default:
				warn(line, "unknown statement %q (line skipped)", toks[0].v)
			}
			continue
		}
		if cur == nil {
			warn(line, "clause outside a section (line skipped)")
			continue
		}
		if cerr := clause(cur, toks, lets); cerr != nil {
			bad[cur] = true
			warn(line, "%v (section %s skipped)", cerr, cur.ID)
		}
	}
	var kept []Op
	defined := map[string]bool{}
	sections := 0
	for _, op := range ops {
		if op.Kind == opSection {
			s := op.Section
			switch {
			case bad[s]:
				continue
			case defined[op.ID]:
				warn(op.Line, "section %s defined twice (second skipped)", op.ID)
				continue
			case nodes(s.When) > MaxNodes:
				warn(op.Line, "condition has %d terms, max %d (section skipped)", nodes(s.When), MaxNodes)
				continue
			case s.Also && s.Else:
				warn(op.Line, "else takes the chats no other section took; drop also (section skipped)")
				continue
			case s.Hide && s.Show:
				warn(op.Line, "a section takes hide or show, not both (section %s skipped)", op.ID)
				continue
			case s.Tab && (s.Else || s.Also || s.GroupBy != "" || s.Hide || s.Show || s.Fold || s.Page > 0 ||
				s.SortFact != "" || s.ShowEmpty || s.Render != ""):
				warn(op.Line, "a tab takes only when and place (tab %s skipped)", op.ID)
				continue
			}
			defined[op.ID] = true
			if sections++; sections > MaxSections {
				warn(op.Line, "more than %d sections (rest skipped)", MaxSections)
				break
			}
		}
		kept = append(kept, op)
	}
	return append(letOps, kept...), warns, nil
}

//nolint:gocyclo // one case per clause
func clause(s *Section, toks []token, lets Lets) error {
	args := toks[1:]
	switch toks[0].v {
	case "when":
		if s.When != nil || s.Else {
			return fmt.Errorf("a section takes one when, or else")
		}
		e, err := parseExpr(args, lets)
		if err != nil {
			return err
		}
		s.When = e
	case "else":
		if len(args) > 0 || s.When != nil || s.Else {
			return fmt.Errorf("else takes nothing and replaces when")
		}
		s.Else = true
	case "place":
		p, err := position(args)
		if err != nil {
			return err
		}
		s.Place = p
	case "sort":
		if len(args) != 2 || (args[1].v != "asc" && args[1].v != "desc") {
			return fmt.Errorf("want: sort <fact> asc|desc")
		}
		if args[0].kind != tIdent || reserved[args[0].v] {
			return fmt.Errorf("want: sort <time or number fact> asc|desc")
		}
		s.SortFact, s.SortAsc = args[0].v, args[1].v == "asc"
	case "group":
		switch {
		case len(args) == 4 && args[1].v == "(" && args[3].v == ")" &&
			(args[0].v == "day" || args[0].v == "week" || args[0].v == unitMonth):
			s.GroupBy, s.GroupUnit = args[2].v, args[0].v
		case len(args) == 1 && args[0].kind == tIdent:
			s.GroupBy = args[0].v
		default:
			return fmt.Errorf("want: group <fact>, or group day|week|month(<time fact>)")
		}
	case "also":
		if len(args) > 0 {
			return fmt.Errorf("also takes nothing")
		}
		s.Also = true
	case "hide":
		if len(args) > 0 {
			return fmt.Errorf("hide takes nothing")
		}
		s.Hide = true
	case "show":
		if len(args) > 0 {
			return fmt.Errorf("show takes nothing")
		}
		s.Show = true
	case "show-empty":
		if len(args) > 0 {
			return fmt.Errorf("show-empty takes nothing")
		}
		s.ShowEmpty = true
	case "fold":
		if len(args) > 0 {
			return fmt.Errorf("fold takes nothing")
		}
		s.Fold = true
	case "page":
		if len(args) != 1 {
			return fmt.Errorf("want: page <n>")
		}
		n, err := strconv.Atoi(args[0].v)
		if err != nil || n <= 0 || n > MaxPage {
			return fmt.Errorf("page wants 1..%d", MaxPage)
		}
		s.Page = n
	case "render":
		if len(args) != 1 {
			return fmt.Errorf("want: render <name>")
		}
		s.Render = args[0].v
	default:
		return fmt.Errorf("unknown clause %q", toks[0].v)
	}
	return nil
}

func position(t []token) (Position, error) {
	switch {
	case len(t) == 1 && (t[0].v == "first" || t[0].v == "last"):
		return Position{Kind: t[0].v}, nil
	case len(t) == 2 && (t[0].v == "before" || t[0].v == posAfter):
		return Position{Kind: t[0].v, Ref: t[1].v}, nil
	}
	return Position{}, fmt.Errorf("want: first | last | before <id> | after <id>")
}

// stripComment cuts the line at the first # outside quotes.
func stripComment(s string) string {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			quoted = !quoted
		case '#':
			if !quoted {
				return s[:i]
			}
		}
	}
	return s
}

// ---- expressions

// Expr is a boolean condition over a chat's facts.
type Expr interface{ String() string }

type (
	And  struct{ L, R Expr }
	Or   struct{ L, R Expr }
	Not  struct{ X Expr }
	Bool struct{ Fact string }
	Eq   struct {
		Fact, Val string
		Neg       bool
	}
	In struct{ Val, Fact string }
	// Contains is a case-insensitive substring test on a text fact, or on any value of a set.
	Contains struct{ Fact, Val string }
	// Cmp compares a number fact.
	Cmp struct {
		Fact, Op string
		N        int
	}
	// Ref names a let. It reads the let's body when matched, so a later layer that widens the let
	// widens every section using it, whichever layer wrote that section.
	Ref struct{ Let *Let }
	// Since is a calendar test in the viewer's zone: today, yesterday, monday (this week), month.
	Since  struct{ Fact, Anchor string }
	Within struct {
		Fact  string
		D     time.Duration
		Older bool
	}
)

func (e And) String() string  { return "(" + e.L.String() + " and " + e.R.String() + ")" }
func (e Or) String() string   { return "(" + e.L.String() + " or " + e.R.String() + ")" }
func (e Not) String() string  { return "not " + e.X.String() }
func (e Bool) String() string { return e.Fact }
func (e Ref) String() string  { return e.Let.Name }
func (e Eq) String() string {
	op := "="
	if e.Neg {
		op = "!="
	}
	return e.Fact + " " + op + " " + strconv.Quote(e.Val)
}
func (e In) String() string       { return strconv.Quote(e.Val) + " in " + e.Fact }
func (e Contains) String() string { return e.Fact + " contains " + strconv.Quote(e.Val) }
func (e Cmp) String() string      { return fmt.Sprintf("%s %s %d", e.Fact, e.Op, e.N) }
func (e Since) String() string    { return e.Fact + " since " + e.Anchor }
func (e Within) String() string {
	d := e.D.String()
	if e.D%(24*time.Hour) == 0 {
		d = fmt.Sprintf("%dd", e.D/(24*time.Hour))
	}
	if e.Older {
		return e.Fact + " older than " + d
	}
	return e.Fact + " within " + d
}

var reserved = map[string]bool{
	"and": true, "or": true, "not": true, "in": true, "within": true,
	"older": true, "than": true, "contains": true, "since": true,
}

type exprParser struct {
	t     []token
	i     int
	depth int
	lets  Lets
}

func parseExpr(t []token, lets Lets) (Expr, error) {
	if len(t) == 0 {
		return nil, fmt.Errorf("empty condition")
	}
	p := &exprParser{t: t, lets: lets}
	e, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.i != len(p.t) {
		return nil, fmt.Errorf("unexpected %q", p.t[p.i].v)
	}
	return e, nil
}

// peek returns the next operator or fact word; a quoted value never reads as an operator.
func (p *exprParser) peek() string {
	if p.i < len(p.t) && p.t[p.i].kind != tString {
		return p.t[p.i].v
	}
	return ""
}

func (p *exprParser) next() (token, error) {
	if p.i >= len(p.t) {
		return token{}, fmt.Errorf("condition ends early")
	}
	p.i++
	return p.t[p.i-1], nil
}

func (p *exprParser) or() (Expr, error) {
	l, err := p.and()
	for err == nil && p.peek() == "or" {
		p.i++
		var r Expr
		if r, err = p.and(); err == nil {
			l = Or{l, r}
		}
	}
	return l, err
}

func (p *exprParser) and() (Expr, error) {
	l, err := p.unary()
	for err == nil && p.peek() == "and" {
		p.i++
		var r Expr
		if r, err = p.unary(); err == nil {
			l = And{l, r}
		}
	}
	return l, err
}

//nolint:gocyclo // one case per operator
func (p *exprParser) unary() (Expr, error) {
	if p.peek() == "not" {
		p.i++
		if p.depth++; p.depth > 16 {
			return nil, fmt.Errorf("conditions nest deeper than 16")
		}
		defer func() { p.depth-- }()
		x, err := p.unary()
		return Not{x}, err
	}
	if p.peek() == "(" {
		p.i++
		if p.depth++; p.depth > 16 {
			return nil, fmt.Errorf("conditions nest deeper than 16")
		}
		defer func() { p.depth-- }()
		e, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, fmt.Errorf("missing )")
		}
		p.i++
		return e, nil
	}
	a, err := p.next()
	if err != nil {
		return nil, err
	}
	if a.kind == tString {
		if p.peek() != "in" {
			return nil, fmt.Errorf(`a quoted value must be followed by "in <fact>"`)
		}
		p.i++
		f, err := p.next()
		if err != nil || f.kind != tIdent || reserved[f.v] {
			return nil, fmt.Errorf("want a fact after in")
		}
		return In{Val: a.v, Fact: f.v}, nil
	}
	if a.kind != tIdent || reserved[a.v] {
		return nil, fmt.Errorf("unexpected %q", a.v)
	}
	switch p.peek() {
	case "contains":
		p.i++
		v, err := p.next()
		if err != nil || v.kind != tString {
			return nil, fmt.Errorf(`want a quoted value after contains, e.g. title contains "trace"`)
		}
		return Contains{Fact: a.v, Val: v.v}, nil
	case ">", "<", ">=", "<=":
		op, _ := p.next()
		v, err := p.next()
		n, cerr := strconv.Atoi(v.v)
		if err != nil || cerr != nil {
			return nil, fmt.Errorf("want a number after %s", op.v)
		}
		return Cmp{Fact: a.v, Op: op.v, N: n}, nil
	case "=", "!=":
		op, _ := p.next()
		v, err := p.next()
		if err != nil || v.kind != tString {
			return nil, fmt.Errorf(`want a quoted value after %s, e.g. state = "you"`, op.v)
		}
		return Eq{Fact: a.v, Val: v.v, Neg: op.v == "!="}, nil
	case "within":
		p.i++
		d, err := p.dur()
		return Within{Fact: a.v, D: d}, err
	case "since":
		p.i++
		v, err := p.next()
		if err != nil || !slices.Contains([]string{"today", "yesterday", "monday", unitMonth}, v.v) {
			return nil, fmt.Errorf("want: since today|yesterday|monday|month")
		}
		return Since{Fact: a.v, Anchor: v.v}, nil
	case "older":
		p.i++
		if p.peek() != "than" {
			return nil, fmt.Errorf("want: older than <duration>")
		}
		p.i++
		d, err := p.dur()
		return Within{Fact: a.v, D: d, Older: true}, err
	}
	if l, ok := p.lets[a.v]; ok {
		return Ref{l}, nil
	}
	return Bool{Fact: a.v}, nil
}

func (p *exprParser) dur() (time.Duration, error) {
	t, err := p.next()
	if err != nil {
		return 0, err
	}
	s := t.v
	if len(s) < 2 {
		return 0, fmt.Errorf("bad duration %q", s)
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad duration %q", s)
	}
	units := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
	unit := units[s[len(s)-1]]
	if unit == 0 {
		return 0, fmt.Errorf("duration unit must be m, h, d or w: %q", s)
	}
	if n > int(10*365*24*time.Hour/unit) {
		return 0, fmt.Errorf("duration longer than 10 years: %q", s)
	}
	return time.Duration(n) * unit, nil
}

// Let is a named condition, shared by every section and layer that names it.
type Let struct {
	Name string
	X    Expr
}

// Lets are the named conditions in scope, by name.
type Lets map[string]*Let

// snapshot returns a copy that restore puts back, so a layer that fails leaves no let changed.
func (l Lets) snapshot() map[string]Expr {
	out := make(map[string]Expr, len(l))
	for n, c := range l {
		out[n] = c.X
	}
	return out
}

func (l Lets) restore(saved map[string]Expr) {
	for n, c := range l {
		if x, ok := saved[n]; ok {
			c.X = x
		} else {
			delete(l, n)
		}
	}
}

// widensLet reports whether e is "<let> or ...": the let is a top-level or-term of e.
func widensLet(e Expr, l *Let) bool {
	switch x := e.(type) {
	case Ref:
		return x.Let == l
	case Or:
		return widensLet(x.L, l) || widensLet(x.R, l)
	}
	return false
}

// rebind points e's references to from at to.
func rebind(e Expr, from, to *Let) Expr {
	switch x := e.(type) {
	case And:
		return And{rebind(x.L, from, to), rebind(x.R, from, to)}
	case Or:
		return Or{rebind(x.L, from, to), rebind(x.R, from, to)}
	case Not:
		return Not{rebind(x.X, from, to)}
	case Ref:
		if x.Let == from {
			return Ref{to}
		}
	}
	return e
}

// ---- tokens

const (
	tIdent = iota
	tString
	tSym
)

type token struct {
	kind int
	v    string
}

func tokenize(s string) ([]token, error) {
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == '"':
			j := strings.IndexByte(s[i+1:], '"')
			if j < 0 {
				return nil, fmt.Errorf("unclosed quote")
			}
			out = append(out, token{tString, s[i+1 : i+1+j]})
			i += j + 2
		case (c == '>' || c == '<') && i+1 < len(s) && s[i+1] == '=':
			out = append(out, token{tSym, s[i : i+2]})
			i += 2
		case c == '(' || c == ')' || c == '=' || c == '>' || c == '<':
			out = append(out, token{tSym, string(c)})
			i++
		case c == '!' && i+1 < len(s) && s[i+1] == '=':
			out = append(out, token{tSym, "!="})
			i += 2
		default:
			j := i
			for j < len(s) && !strings.ContainsRune(" \t\"()=!<>", rune(s[j])) {
				j++
			}
			if j == i {
				return nil, fmt.Errorf("unexpected %q", string(c))
			}
			out = append(out, token{tIdent, s[i:j]})
			i = j
		}
	}
	return out, nil
}
