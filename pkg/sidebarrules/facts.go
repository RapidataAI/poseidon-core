package sidebarrules

import (
	_ "embed"
	"maps"
	"regexp"
	"slices"
)

// NeedsYou is the id of the section that holds what waits on the reader; every stack has it.
const NeedsYou = "needs-you"

const (
	needsYouLet = "needs_you"
	opSection   = "section"
	posAfter    = "after"
	unitMonth   = "month"
)

//go:embed platform.rules
var platform string

// Platform is the text of Poseidon's own layer.
func Platform() string { return platform }

// PlatformLayer is Poseidon's own layer, the first of every stack, with the sections it protects:
// background picks ahead of needs-you, so a tainted chat is never an ask.
func PlatformLayer() Layer {
	return Layer{Name: "platform", Src: platform, Platform: true, Ahead: []string{"background"}}
}

var coreFacts = Facts{
	"state": TText, "done": TBool, "touched": TTime, "title": TText, "source": TText,
	"shared": TBool, "children": TInt, "taint": TText,
	"pr.open": TBool, "pr.merged": TBool, "pr.repo": TTextSet,
}

// CoreFacts are the facts core registers for every chat; a module may not register one of them.
func CoreFacts() Facts { return maps.Clone(coreFacts) }

// Values lists the only values some text facts take, so a typo can be flagged.
type Values map[string][]string

// CoreValues are core's: every chat state, and a source that is the dashboard's or one of channels, the chat
// sources modules claimed, running or not.
func CoreValues(channels ...string) Values {
	return Values{
		"state":  {"you", "working", "waiting", "done", "open"},
		"source": append([]string{"dashboard"}, slices.Sorted(slices.Values(channels))...),
	}
}

var factName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// ValidFactName reports whether name can be a fact: lower-case dotted words, never an operator.
func ValidFactName(name string) bool {
	return len(name) <= 64 && factName.MatchString(name) && !reserved[name] && !clauseWords[name]
}

// clauseWords read as clauses or anchors, never as facts.
var clauseWords = map[string]bool{
	"first": true, "last": true, "before": true, posAfter: true,
	"today": true, "yesterday": true, "monday": true, unitMonth: true,
}
