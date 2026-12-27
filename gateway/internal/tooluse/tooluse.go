// Package tooluse turns one tool call an agent made, as poseidon-event digests it, into the
// step a chat's "What I did" shows: a verb, what it acted on, and what came of it.
package tooluse

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Call is the hook's digest of one tool call. Input and Response hold only the fields the hook
// keeps, with long text already cut. DurationMs is 0 when the harness did not time the call.
type Call struct {
	Tool       string         `json:"tool"`
	Input      map[string]any `json:"input"`
	Response   map[string]any `json:"response"`
	DurationMs int64          `json:"durationMs,omitempty"`
	// Harness is the vessel's spec.harness, set by the gateway rather than the hook.
	Harness string `json:"-"`
}

// Step is what a reader sees of a call. Outcome is "ok", "failed" or "" when the call says
// nothing either way; Plan is set only on a plan update. Detail is nil when there is no more to show.
type Step struct {
	Verb       string
	Target     string
	Summary    string // the agent's own sentence for a command; Target keeps the command
	Result     string
	Outcome    string
	Additions  int
	Deletions  int
	Plan       []PlanItem
	Detail     *Detail
	DurationMs int
}

// Detail is the call as a reader who opens its step sees it: what it was given, what came back
// and an edit's patch, each line prefixed "+", "-", " " or "@@".
type Detail struct {
	Input  string   `json:"input,omitempty"`
	Output string   `json:"output,omitempty"`
	Diff   []string `json:"diff,omitempty"`
}

// PlanItem is one step of the plan an agent keeps with its to-do tool.
type PlanItem struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending | in_progress | completed
}

// Outcome words.
const (
	OK     = "ok"
	Failed = "failed"
)

const (
	maxTarget     = 160
	maxDetailText = 4000
	maxDiffLines  = 120
	maxDiffLine   = 240
	// A day: past it the number is a clock jump, not a call, and it must fit the int column.
	maxDuration = 24 * 60 * 60 * 1000
)

type kind int

const (
	other kind = iota
	skip
	shellKind
	readKind
	searchKind
	findKind
	editKind
	writeKind
	fetchKind
	webSearchKind
	delegateKind
	planKind
)

// kinds turns a harness descriptor's tool kind into the summarizer it takes.
var kinds = map[string]kind{
	moduleapi.ToolSkip: skip, moduleapi.ToolShell: shellKind, moduleapi.ToolRead: readKind,
	moduleapi.ToolSearch: searchKind, moduleapi.ToolFind: findKind, moduleapi.ToolEdit: editKind,
	moduleapi.ToolWrite: writeKind, moduleapi.ToolFetch: fetchKind, moduleapi.ToolWebSearch: webSearchKind,
	moduleapi.ToolDelegate: delegateKind, moduleapi.ToolPlan: planKind,
}

// Summarize reads a call; ok is false for a call the log skips (a question to the human, which
// the chat shows as its own card).
func Summarize(c Call) (Step, bool) {
	s, ok := summarize(c)
	if ok {
		s.Detail = detail(c)
		if c.DurationMs > 0 && c.DurationMs <= maxDuration {
			s.DurationMs = int(c.DurationMs)
		}
	}
	return s, ok
}

func kindOf(c Call) kind {
	if strings.HasPrefix(c.Tool, "mcp__") {
		return other
	}
	return kinds[agents.ToolKind(c.Harness, c.Tool)]
}

func summarize(c Call) (Step, bool) {
	if strings.HasPrefix(c.Tool, "mcp__") {
		return mcp(c), true
	}
	switch kindOf(c) {
	case skip:
		return Step{}, false
	case shellKind:
		return shell(c), true
	case readKind:
		return Step{Verb: "Read", Target: path(c), Result: count(num(c.Response, "numLines"), "line")}, true
	case searchKind:
		return search(c), true
	case findKind:
		files := count(num(c.Response, "numFiles"), "file")
		return Step{Verb: "Find", Target: str(c.Input, "pattern", "path", "Pattern", "DirectoryPath"), Result: files}, true
	case editKind:
		return edit(c, "Edit"), true
	case writeKind:
		return write(c), true
	case fetchKind:
		return Step{Verb: "Fetch", Target: shortURL(str(c.Input, "url", "Url"))}, true
	case webSearchKind:
		return Step{Verb: "Search web", Target: clip(str(c.Input, "query"))}, true
	case delegateKind:
		return Step{Verb: "Delegate", Target: clip(str(c.Input, "description", "subagent_type"))}, true
	case planKind:
		return plan(c), true
	default:
		return Step{Verb: c.Tool, Outcome: errored(c)}, c.Tool != ""
	}
}

func mcp(c Call) Step {
	parts := strings.SplitN(strings.TrimPrefix(c.Tool, "mcp__"), "__", 2)
	target := parts[0]
	if len(parts) == 2 {
		target += " · " + strings.ReplaceAll(parts[1], "_", " ")
	}
	return Step{Verb: "Call", Target: target, Outcome: errored(c)}
}

func write(c Call) Step {
	s := edit(c, "Write")
	if s.Additions == 0 {
		s.Additions = num(c.Input, "writtenLines")
		s.Result = diffResult(s.Additions, 0)
	}
	return s
}

var (
	prURL   = regexp.MustCompile(`https?://[^\s"'<>]+/(?:pull|pulls|-/merge_requests)/(\d+)`)
	passedN = regexp.MustCompile(`(?i)\b(\d+)\s+(?:tests?\s+)?passed\b|\bPassed:\s*(\d+)`)
	failedN = regexp.MustCompile(`(?i)\b(\d+)\s+(?:tests?\s+)?failed\b|\bFailed:\s*(\d+)`)
	goFail  = regexp.MustCompile(`(?m)^(?:--- FAIL|FAIL\s)`)
	goOK    = regexp.MustCompile(`(?m)^ok\s+\S+`)
)

func shell(c Call) Step {
	cmd := strings.TrimSpace(str(c.Input, "command", "cmd", "CommandLine"))
	first, _, _ := strings.Cut(cmd, "\n")
	out := str(c.Response, "stdout") + "\n" + str(c.Response, "stderr")
	s := Step{Verb: "Run", Target: clip(first), Summary: clip(str(c.Input, "description", "toolSummary"))}
	switch {
	case strings.Contains(cmd, "gh pr create") || strings.Contains(cmd, "glab mr create") || strings.Contains(cmd, "/agent/pr/open"):
		s.Verb, s.Target = "Open", "pull request"
		if m := prURL.FindStringSubmatch(out); m != nil {
			s.Result, s.Outcome = "#"+m[1], OK
		}
	case strings.Contains(cmd, "git clone"):
		s.Verb = "Clone"
		if repo := clonedRepo(cmd); repo != "" {
			s.Target = repo
		}
	}
	if s.Result == "" {
		s.Result, s.Outcome = testResult(out)
	}
	if code := num(c.Response, "exitCode"); code != 0 {
		s.Outcome = Failed
		if s.Result == "" {
			s.Result = "exit " + strconv.Itoa(code)
		}
	}
	if b, _ := c.Response["interrupted"].(bool); b {
		s.Result, s.Outcome = "interrupted", Failed
	}
	return s
}

// clonedRepo is the repository a `git clone` names: its URL's last segment, without .git.
func clonedRepo(cmd string) string {
	_, args, _ := strings.Cut(cmd, "git clone")
	for f := range strings.FieldsSeq(args) {
		f = strings.Trim(f, `"'`)
		if strings.Contains(f, "://") || strings.HasPrefix(f, "git@") || strings.HasSuffix(f, ".git") {
			f = strings.TrimSuffix(strings.TrimSuffix(f, "/"), ".git")
			return f[strings.LastIndexAny(f, "/:")+1:]
		}
	}
	return ""
}

// testResult reads a test run's verdict off its output: counts where the runner prints them,
// else Go's per-package lines.
func testResult(out string) (string, string) {
	passed, failed := firstInt(passedN, out), firstInt(failedN, out)
	switch {
	case failed > 0:
		return fmt.Sprintf("%d failed", failed), Failed
	case passed > 0:
		return fmt.Sprintf("%d passed", passed), OK
	case goFail.MatchString(out):
		return "tests failed", Failed
	case goOK.MatchString(out):
		return "tests passed", OK
	}
	return "", ""
}

func search(c Call) Step {
	target := str(c.Input, "pattern", "Query")
	if where := shortPath(str(c.Input, "path", "glob", "SearchPath")); where != "" && target != "" {
		target += " in " + where
	}
	s := Step{Verb: "Search", Target: clip(target)}
	if n := num(c.Response, "numMatches"); n > 0 {
		s.Result = count(n, "match")
	} else {
		s.Result = count(num(c.Response, "numFiles"), "file")
	}
	return s
}

func edit(c Call, verb string) Step {
	adds, dels := num(c.Response, "additions"), num(c.Response, "deletions")
	return Step{
		Verb: verb, Target: path(c), Result: diffResult(adds, dels),
		Additions: adds, Deletions: dels, Outcome: errored(c),
	}
}

func plan(c Call) Step {
	var items []PlanItem
	for _, key := range []string{"todos", "plan"} {
		raw, _ := c.Input[key].([]any)
		for _, r := range raw {
			m, _ := r.(map[string]any)
			text := str(m, "content", "step", "text")
			if text == "" {
				continue
			}
			items = append(items, PlanItem{Text: clip(text), Status: planStatus(str(m, "status"))})
		}
	}
	done := 0
	for _, it := range items {
		if it.Status == "completed" {
			done++
		}
	}
	return Step{Verb: "Plan", Target: count(len(items), "step"), Result: fmt.Sprintf("%d done", done), Plan: items}
}

func planStatus(s string) string {
	switch strings.ToLower(s) {
	case "completed", "done":
		return "completed"
	case "in_progress", "in-progress", "active":
		return "in_progress"
	default:
		return "pending"
	}
}

// editArgs hold the text an edit's patch already shows; writtenLines is the hook's count, not an argument.
var editArgs = []string{"old_string", "oldString", "new_string", "newString", "content", "edits"}

func detail(c Call) *Detail {
	var d Detail
	switch kindOf(c) {
	case planKind:
		return nil
	case shellKind:
		d.Input = cutHead(strings.TrimSpace(str(c.Input, "command", "cmd")))
		d.Output = cutTail(joinText(str(c.Response, "stdout"), str(c.Response, "stderr")))
	case editKind, writeKind:
		d.Input = args(c.Input, editArgs...)
		if d.Diff = diff(c); d.Diff == nil {
			d.Output = output(c)
		}
	default:
		d.Input = args(c.Input)
		d.Output = output(c)
	}
	if d.Input == "" && d.Output == "" && d.Diff == nil {
		return nil
	}
	return &d
}

// args lists a call's arguments one per line, sorted, a non-string one as JSON.
func args(in map[string]any, skip ...string) string {
	keys := make([]string, 0, len(in))
	for k, v := range in {
		if v == nil || v == "" || k == "writtenLines" || slices.Contains(skip, k) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		v, ok := in[k].(string)
		if !ok {
			b, _ := json.Marshal(in[k])
			v = string(b)
		}
		lines = append(lines, k+": "+v)
	}
	return cutHead(strings.Join(lines, "\n"))
}

// diff is an edit's patch as the harness reported it, else the replaced and the new text.
func diff(c Call) []string {
	lines := strs(c.Response["patch"])
	if len(lines) == 0 {
		lines = append(prefixed("-", str(c.Input, "old_string", "oldString")),
			prefixed("+", str(c.Input, "new_string", "newString", "content"))...)
	}
	if len(lines) == 0 {
		return nil
	}
	more := len(lines) - maxDiffLines
	lines = lines[:min(len(lines), maxDiffLines)]
	for i, l := range lines {
		if r := []rune(l); len(r) > maxDiffLine {
			lines[i] = string(r[:maxDiffLine-1]) + "…"
		}
	}
	if more > 0 {
		lines = append(lines, fmt.Sprintf("… %d more lines", more))
	}
	return lines
}

func prefixed(mark, text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, l := range lines {
		lines[i] = mark + l
	}
	return lines
}

// output is what came back: a file's or a page's text, the files a search found, else the stream.
func output(c Call) string {
	files := strs(c.Response["filenames"])
	for i, f := range files {
		files[i] = shortPath(f)
	}
	return cutHead(joinText(str(c.Response, "text"), strings.Join(files, "\n"), str(c.Response, "stdout"), str(c.Response, "stderr")))
}

func joinText(parts ...string) string {
	kept := parts[:0]
	for _, p := range parts {
		if p = strings.TrimRight(strings.TrimLeft(p, "\n"), " \t\n"); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n")
}

func cutHead(s string) string {
	if r := []rune(s); len(r) > maxDetailText {
		return string(r[:maxDetailText-1]) + "…"
	}
	return s
}

func cutTail(s string) string {
	if r := []rune(s); len(r) > maxDetailText {
		return "…" + string(r[len(r)-maxDetailText+1:])
	}
	return s
}

func strs(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		if s, ok := r.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func errored(c Call) string {
	if b, _ := c.Response["isError"].(bool); b {
		return Failed
	}
	return ""
}

func diffResult(adds, dels int) string {
	switch {
	case adds == 0 && dels == 0:
		return ""
	case dels == 0:
		return fmt.Sprintf("+%d", adds)
	default:
		return fmt.Sprintf("+%d −%d", adds, dels)
	}
}

func count(n int, noun string) string {
	if n <= 0 {
		return ""
	}
	if n == 1 {
		return "1 " + noun
	}
	if strings.HasSuffix(noun, "ch") {
		return fmt.Sprintf("%d %ses", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func path(c Call) string {
	return clip(shortPath(str(c.Input, "file_path", "filePath", "notebook_path", "path", "Path", "AbsolutePath", "TargetFile")))
}

// shortPath drops the workspace roots a vessel works under, so a path reads from its repo.
func shortPath(p string) string {
	for _, root := range []string{"/data/workspace/", "/home/agent/workspace/"} {
		if rest, ok := strings.CutPrefix(p, root); ok {
			return rest
		}
	}
	if rest, ok := strings.CutPrefix(p, "/data/sessions/"); ok {
		if _, tail, found := strings.Cut(rest, "/"); found {
			return tail
		}
	}
	return p
}

func shortURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return clip(raw)
	}
	return clip(u.Host + u.Path)
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxTarget {
		return string(r[:maxTarget-1]) + "…"
	}
	return s
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func num(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func firstInt(re *regexp.Regexp, s string) int {
	m := re.FindStringSubmatch(s)
	for _, g := range m[min(1, len(m)):] {
		if n, err := strconv.Atoi(g); err == nil {
			return n
		}
	}
	return 0
}
