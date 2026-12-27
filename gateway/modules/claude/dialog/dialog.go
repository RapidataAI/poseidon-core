// Package dialog reads a Claude Code consent or permission dialog off a captured tmux pane, for
// poseidon-dialog-relay.sh to post as an /agent/question.
package dialog

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// Caps mirroring the gateway's own clamps (agentapi.maxQuestionText /
// maxOptionText), so a garbled pane can't post a wall of text it would reject.
const (
	maxDialogText   = 2 * 1024
	maxDialogOption = 512
	maxDialogOpts   = 16
)

// clamp truncates to at most n runes, so a wide pane can't post a wall of text.
func clamp(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

// ErrNoDialog means the pane carries no answerable dialog, which is the common
// case: the hook fires on every permission-prompt notification.
var ErrNoDialog = errors.New("no dialog on pane")

// dialogQuestion is the /agent/question body for a relayed pane dialog. The
// shape matches QuestionRequest so the gateway needs no separate decoding path.
type dialogQuestion struct {
	Questions  []dialogQ `json:"questions"`
	SessionKey string    `json:"sessionKey,omitempty"`
	Dialog     bool      `json:"dialog"`
}

type dialogQ struct {
	Question string         `json:"question"`
	Header   string         `json:"header,omitempty"`
	Options  []dialogOption `json:"options"`
}

type dialogOption struct {
	Label string `json:"label"`
}

// Parse reads a `tmux capture-pane -p` dump from in and writes the /agent/question body for the
// dialog it finds; ErrNoDialog when there is nothing answerable, which the hook leaves alone.
func Parse(in io.Reader, out io.Writer, sessionKey string) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}
	q, err := parseDialog(lines)
	if err != nil {
		return err
	}
	q.SessionKey = sessionKey
	return json.NewEncoder(out).Encode(q)
}

// isDivider reports whether a line is the dashed frame a permission dialog draws around the
// command it asks about; unlike a rule it sits inside the dialog, so it is dropped, not a bound.
func isDivider(s string) bool {
	t := strings.TrimSpace(s)
	return t != "" && strings.Trim(t, "╌┄") == ""
}

// isFooter reports whether a line closes a dialog: consent dialogs say "Enter to confirm",
// tool-permission prompts only "Esc to cancel".
func isFooter(s string) bool {
	return strings.Contains(s, "Enter to confirm") || strings.Contains(s, "Esc to cancel")
}

// isRule reports whether a line is one of the TUI's horizontal rules, which is
// what bounds the dialog block above the footer.
func isRule(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	for _, r := range t {
		if r != '─' && r != '━' && r != '—' {
			return false
		}
	}
	return true
}

// caretLabel splits an option line into its label and the rune column that label
// starts at. ok is false for a line that carries no selection caret.
func caretLabel(line string) (label string, indent int, ok bool) {
	rs := []rune(line)
	for i, r := range rs {
		if r == '❯' || r == '>' {
			rest := strings.TrimLeft(string(rs[i+1:]), " ")
			if rest == "" {
				return "", 0, false
			}
			// The label starts where the caret's trailing spaces end.
			return rest, i + 1 + (len(rs[i+1:]) - len([]rune(rest))), true
		}
		if r != ' ' {
			return "", 0, false
		}
	}
	return "", 0, false
}

// indentOf returns the rune column the line's text starts at, and whether the
// line has any text at all.
func indentOf(line string) (int, bool) {
	rs := []rune(line)
	for i, r := range rs {
		if r != ' ' {
			return i, true
		}
	}
	return 0, false
}

// parseDialog locates the modal dialog on a captured pane and reads its prompt
// text and options off it, in pane order — the order the operator's cursor
// keys will walk, so an option's position in the returned slice IS its index.
//
// The shape it keys on is the one every Claude consent and permission dialog
// renders: a block closed by an isFooter line and bounded above by a horizontal
// rule, holding prose lines, then option lines that share one indent, exactly
// one of which carries the selection caret.
func parseDialog(lines []string) (dialogQuestion, error) {
	footer := -1
	for i, line := range slices.Backward(lines) {
		if isFooter(line) {
			footer = i
			break
		}
	}
	if footer < 0 {
		return dialogQuestion{}, ErrNoDialog
	}

	start := 0
	for i := footer - 1; i >= 0; i-- {
		if isRule(lines[i]) {
			start = i + 1
			break
		}
	}

	// The caret line anchors the option block: its label column is the indent
	// every sibling option shares.
	caret, label, indent := -1, "", 0
	for i := start; i < footer; i++ {
		if l, ind, ok := caretLabel(lines[i]); ok {
			caret, label, indent = i, l, ind
			break
		}
	}
	if caret < 0 {
		return dialogQuestion{}, ErrNoDialog
	}

	first := caret
	for i := caret - 1; i >= start; i-- {
		ind, ok := indentOf(lines[i])
		if !ok || ind != indent {
			break
		}
		first = i
	}
	last := caret
	for i := caret + 1; i < footer; i++ {
		ind, ok := indentOf(lines[i])
		if !ok || ind != indent {
			break
		}
		last = i
	}

	opts := make([]dialogOption, 0, last-first+1)
	for i := first; i <= last && len(opts) < maxDialogOpts; i++ {
		text := strings.TrimSpace(lines[i])
		if i == caret {
			text = strings.TrimSpace(label)
		}
		if text == "" {
			continue
		}
		opts = append(opts, dialogOption{Label: clamp(text, maxDialogOption)})
	}
	if len(opts) == 0 {
		return dialogQuestion{}, ErrNoDialog
	}

	var body []string
	for i := start; i < first; i++ {
		if t := strings.TrimSpace(lines[i]); t != "" && !isDivider(t) && !strings.HasPrefix(t, "Tip:") {
			body = append(body, t)
		}
	}
	if len(body) == 0 {
		return dialogQuestion{}, ErrNoDialog
	}

	return dialogQuestion{
		Questions: []dialogQ{{
			Question: clamp(strings.Join(body, "\n"), maxDialogText),
			Header:   clamp(body[0], maxDialogOption),
			Options:  opts,
		}},
		Dialog: true,
	}, nil
}
