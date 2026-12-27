package dialog

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// The fixture is a real `tmux capture-pane -p` of Claude Code 2.1.273 blocked on
// the Fable usage-credits dialog — the case that hung a vessel for seven minutes.
func TestParseDialog_FableCreditsCapture(t *testing.T) {
	b, err := os.ReadFile("testdata/pane-fable-credits.txt")
	if err != nil {
		t.Fatal(err)
	}
	q, err := parseDialog(strings.Split(string(b), "\n"))
	if err != nil {
		t.Fatalf("parseDialog: %v", err)
	}
	if !q.Dialog {
		t.Error("Dialog=false, want true")
	}
	if len(q.Questions) != 1 {
		t.Fatalf("questions=%d want 1", len(q.Questions))
	}
	got := q.Questions[0]
	if got.Header != "Fable 5.1 now uses usage credits" {
		t.Errorf("header=%q", got.Header)
	}
	if !strings.Contains(got.Question, "You don't have usage credits yet.") {
		t.Errorf("question missing body line: %q", got.Question)
	}
	// Order is the order the operator's Down-keys will walk, so it is asserted
	// exactly rather than as a set.
	want := []string{"Switch to Sonnet 5 and continue", "Request usage credits from your admin"}
	if len(got.Options) != len(want) {
		t.Fatalf("options=%v want %v", got.Options, want)
	}
	for i, w := range want {
		if got.Options[i].Label != w {
			t.Errorf("option %d = %q want %q", i, got.Options[i].Label, w)
		}
	}
}

// The composer's own caret must not be mistaken for a dialog: it sits below the
// footer-less prompt rule and there is no "Enter to confirm" anywhere.
func TestParseDialog_IdlePaneIsNotADialog(t *testing.T) {
	pane := []string{
		"  ▐▛███▛█   Claude Code v2.1.273",
		"  ▝▝ ▝▝    /data/workspace",
		"",
		"● pong",
		"────────────────────────────────",
		"❯ ",
		"────────────────────────────────",
		"  ⏵⏵ bypass permissions on",
	}
	if _, err := parseDialog(pane); !errors.Is(err, ErrNoDialog) {
		t.Fatalf("err=%v want ErrNoDialog", err)
	}
}

// A footer with no caret above it (a notice the user only acknowledges) has
// nothing to select, so it is not relayed.
func TestParseDialog_FooterWithoutOptions(t *testing.T) {
	pane := []string{
		"────────────────────────────────",
		"  Something happened",
		"",
		"  Enter to confirm · Esc to cancel",
	}
	if _, err := parseDialog(pane); !errors.Is(err, ErrNoDialog) {
		t.Fatalf("err=%v want ErrNoDialog", err)
	}
}

// Prose above the options must not be swept into the option list even when it
// is adjacent to it — only lines at the caret's own label indent are options.
func TestParseDialog_ProseIsNotAnOption(t *testing.T) {
	pane := []string{
		"────────────────────────────────",
		"  Title line",
		"  Body prose at a shallower indent",
		"  ❯ First choice",
		"    Second choice",
		"  Enter to confirm · Esc to cancel",
	}
	q, err := parseDialog(pane)
	if err != nil {
		t.Fatalf("parseDialog: %v", err)
	}
	if len(q.Questions[0].Options) != 2 {
		t.Fatalf("options=%v want 2", q.Questions[0].Options)
	}
	if !strings.Contains(q.Questions[0].Question, "Body prose") {
		t.Errorf("prose dropped from question: %q", q.Questions[0].Question)
	}
}

// The bypass-permissions warning is the other dialog a fresh vessel can block
// on, and it must relay with its options in pane order too.
func TestParseDialog_BypassPermissionsWarning(t *testing.T) {
	pane := []string{
		"────────────────────────────────",
		"  WARNING: Claude Code running in Bypass Permissions mode",
		"",
		"  In Bypass Permissions mode, Claude Code will not ask for your approval",
		"",
		"  ❯ No, exit",
		"    Yes, I accept",
		"",
		"  Enter to confirm · Esc to cancel",
	}
	q, err := parseDialog(pane)
	if err != nil {
		t.Fatalf("parseDialog: %v", err)
	}
	opts := q.Questions[0].Options
	if len(opts) != 2 || opts[0].Label != "No, exit" || opts[1].Label != "Yes, I accept" {
		t.Fatalf("options=%v", opts)
	}
}

func TestDialogParse_EmitsQuestionBody(t *testing.T) {
	b, err := os.ReadFile("testdata/pane-fable-credits.txt")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Parse(bytes.NewReader(b), &out, "chat-7"); err != nil {
		t.Fatalf("dialogParse: %v", err)
	}
	var body struct {
		SessionKey string `json:"sessionKey"`
		Dialog     bool   `json:"dialog"`
		Questions  []struct {
			Options []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("emitted invalid JSON: %v", err)
	}
	if body.SessionKey != "chat-7" || !body.Dialog {
		t.Errorf("sessionKey=%q dialog=%v", body.SessionKey, body.Dialog)
	}
	if len(body.Questions) != 1 || len(body.Questions[0].Options) != 2 {
		t.Errorf("unexpected body: %s", out.String())
	}
}

// The fixture is a real capture of Claude Code 2.1.317 asking to run a Bash command. Its footer
// has no "Enter to confirm", and the dashed frame and tip around the command are not prose.
func TestParseDialog_BashPermissionCapture(t *testing.T) {
	b, err := os.ReadFile("testdata/pane-bash-permission.txt")
	if err != nil {
		t.Fatal(err)
	}
	q, err := parseDialog(strings.Split(string(b), "\n"))
	if err != nil {
		t.Fatalf("parseDialog: %v", err)
	}
	got := q.Questions[0]
	if got.Header != "Bash command" {
		t.Errorf("header=%q", got.Header)
	}
	wantBody := "Bash command\nCreate the probe file at /tmp/permdemo-probe.txt\ntouch /tmp/permdemo-probe.txt\nDo you want to proceed?"
	if got.Question != wantBody {
		t.Errorf("question=%q\nwant %q", got.Question, wantBody)
	}
	want := []string{
		"1. Yes",
		"2. Yes, and always allow access to /tmp from this project",
		"3. Yes, and switch to auto mode · auto mode handles these prompts for you",
		"4. No",
	}
	if len(got.Options) != len(want) {
		t.Fatalf("options=%v want %v", got.Options, want)
	}
	for i, w := range want {
		if got.Options[i].Label != w {
			t.Errorf("option %d = %q want %q", i, got.Options[i].Label, w)
		}
	}
}
