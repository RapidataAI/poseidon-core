// Package runspec is the contract shared by the two sides of an approved run:
// the gateway, which registers and grants it, and the runner sidecar, which
// executes it. Both must agree bit-for-bit on what "the approved script" means,
// so the hash, the caps, and the wire types live here rather than being written
// twice.
//
// It deliberately has no dependencies beyond the standard library: the runner is
// a small static binary baked into the agent image, and the gateway's internal
// packages are unreachable from cmd/ anyway (Go's internal rule).
package runspec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Script limits. These are reviewer-protection, not resource limits: a 300-line
// script rubber-stamped at 02:00 is a rubber stamp, so the caps push work that
// has outgrown a one-shot repair back toward a PR. Most approved scripts should
// stay well under them; these are the hard ceiling.
const (
	// MaxScriptLines caps the line count of the script body.
	MaxScriptLines = 200
	// MaxScriptBytes caps the raw size (16 KiB).
	MaxScriptBytes = 16 * 1024
	// MaxArgs caps the argument vector. Args are part of the hash, so a long
	// list is a long thing to review.
	MaxArgs = 32
	// MaxArgBytes caps one argument's length.
	MaxArgBytes = 1024
	// MaxCapabilities caps declared capabilities per run. A run needing more
	// than this is doing several jobs and should be several runs.
	MaxCapabilities = 8
	// MaxIntentBytes / MaxBlastRadiusBytes / MaxDryRunBytes bound the
	// reviewer-facing prose. The dry-run output is the generous one: it is
	// evidence, and truncating evidence defeats its purpose.
	MaxIntentBytes      = 500
	MaxBlastRadiusBytes = 1000
	MaxDryRunBytes      = 64 * 1024
	// MaxSlugBytes bounds the human-readable label.
	MaxSlugBytes = 64
	// MaxAccessGrants caps declared AccessGrant rows per run.
	MaxAccessGrants = 64
	// MaxAccessGrantBytes caps total Kind+Spec bytes across all declared grants.
	MaxAccessGrantBytes = 64 * 1024
	// MaxAccessGrantDepth caps JSON nesting depth in grant specs and metadata.
	MaxAccessGrantDepth = 32
	// MaxAccessGrantMetaBytes caps total persisted advisory Meta bytes across all grants.
	MaxAccessGrantMetaBytes = 64 * 1024
)

// RequiredShebang is the interpreter line every approved script must open with.
// Fixing it means the reviewer never has to ask "what runs this" — and the
// runner refuses anything else rather than guessing an interpreter.
const RequiredShebang = "#!/usr/bin/env bash"

// RequiredPreamble must appear within PreambleScanLines of the top. Without
// `set -e` a failing step silently continues into the next; without `-o
// pipefail` a failure mid-pipe is invisible. A repair script that continues past
// its own errors is the shape of an incident, so this is enforced rather than
// recommended.
const RequiredPreamble = "set -euo pipefail"

// PreambleScanLines is how far down the file the preamble may appear, leaving
// room for a comment header above it.
const PreambleScanLines = 10

// Run statuses, shared verbatim with the agent_runs.status CHECK constraint and
// the SPA's types.
const (
	StatusProposed  = "proposed"
	StatusApproved  = "approved"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusExpired   = "expired"
	StatusWithdrawn = "withdrawn"
)

// Event kinds, shared verbatim with the agent_run_events.kind CHECK constraint.
const (
	EventProposed  = "proposed"
	EventApproved  = "approved"
	EventRejected  = "rejected"
	EventStarted   = "started"
	EventLog       = "log"
	EventFinished  = "finished"
	EventExpired   = "expired"
	EventWithdrawn = "withdrawn"
)

// Hash returns the content address a grant is bound to: sha256 over the script
// bytes and the argument vector.
//
// The encoding is unambiguous because Lint rejects NUL bytes in both, so a NUL
// can serve as the separator: no (script, args) pair can be re-partitioned into
// a different pair with the same digest. That matters more than it looks — if
// two different (script, args) could collide, an approval of one would authorize
// the other.
func Hash(script string, args []string) string {
	h := sha256.New()
	h.Write([]byte(script))
	for _, a := range args {
		h.Write([]byte{0})
		h.Write([]byte(a))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LintError is a rejected script, carrying a message written for the agent that
// proposed it — it has to be able to fix the script without a human explaining
// the rule.
type LintError struct{ Reason string }

func (e *LintError) Error() string { return e.Reason }

func lintf(format string, a ...any) error {
	return &LintError{Reason: fmt.Sprintf(format, a...)}
}

// Lint enforces the structural gates on a proposed script. It runs on the
// gateway at propose time (so a bad script never reaches a human) AND in the
// runner before execution (so the bytes that actually run were checked by the
// process that runs them, not only by the one that stored them).
//
// What it deliberately does NOT do is judge what the script *does*. Static
// analysis of bash is a losing game, and pretending otherwise would shift the
// reviewer's trust from "I read this" to "the linter passed it". The reviewer is
// the control; these gates only guarantee the artifact is reviewable.
func Lint(script string, args []string) error {
	if strings.TrimSpace(script) == "" {
		return lintf("the script is empty")
	}
	if len(script) > MaxScriptBytes {
		return lintf("the script is %d bytes; the cap is %d (%d KiB). Anything this size belongs in a PR, not a one-shot run",
			len(script), MaxScriptBytes, MaxScriptBytes/1024)
	}
	if !utf8.ValidString(script) {
		return lintf("the script is not valid UTF-8")
	}
	if strings.ContainsRune(script, 0) {
		return lintf("the script contains a NUL byte")
	}
	if strings.Contains(script, "\r\n") {
		return lintf("the script has CRLF line endings; use LF so the bytes a human reads are the bytes bash runs")
	}

	lines := strings.Split(script, "\n")
	if len(lines) > MaxScriptLines {
		return lintf("the script is %d lines; the cap is %d. Split it, or land the durable part as a PR",
			len(lines), MaxScriptLines)
	}
	if strings.TrimRight(lines[0], " \t") != RequiredShebang {
		return lintf("the script must start with exactly %q (got %q)", RequiredShebang, lines[0])
	}
	if !hasPreamble(lines) {
		return lintf("the script must contain %q within its first %d lines — "+
			"a repair script must not continue past its own errors",
			RequiredPreamble, PreambleScanLines)
	}

	if len(args) > MaxArgs {
		return lintf("too many args (%d); the cap is %d", len(args), MaxArgs)
	}
	for i, a := range args {
		if len(a) > MaxArgBytes {
			return lintf("arg %d is %d bytes; the cap is %d", i, len(a), MaxArgBytes)
		}
		if strings.ContainsRune(a, 0) {
			return lintf("arg %d contains a NUL byte", i)
		}
		if !utf8.ValidString(a) {
			return lintf("arg %d is not valid UTF-8", i)
		}
	}
	return nil
}

// hasPreamble reports whether the strict-mode line appears near the top.
func hasPreamble(lines []string) bool {
	for i, l := range lines {
		if i >= PreambleScanLines {
			break
		}
		if strings.Contains(l, RequiredPreamble) {
			return true
		}
	}
	return false
}

// Warnings returns advisory findings the dashboard shows *next to* the script —
// things that make an approval mean less than it appears to, which the reviewer
// should weigh rather than the gateway refuse.
//
// The important one is the design's stated limit: hash-pinning pins the entrypoint,
// not the world. A script that sources another file from the PVC, or pipes a
// downloaded body into a shell, has an effect the hash does not cover — the
// agent can change that file after approval. These are surfaced loudly instead
// of blocked because the legitimate versions exist (reading a CSV the agent
// already produced is the normal case), and only the reviewer can tell them
// apart.
func Warnings(script string) []string {
	var out []string
	for l := range strings.SplitSeq(script, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			continue
		}
		switch {
		case sourcesFromPVC(t):
			out = append(out, "sources another file from the session volume — its contents are NOT covered "+
				"by the approved hash and can change after approval: "+truncate(t, 120))
		case pipesRemoteToShell(t):
			out = append(out, "pipes a downloaded body into a shell — what executes is decided at run time, "+
				"not at approval time: "+truncate(t, 120))
		case usesShellEval(t):
			out = append(out, "uses eval — what executes may not be what the reviewer read: "+truncate(t, 120))
		}
	}
	return out
}

// sourcesFromPVC spots `source /data/...` and its `.` form. Runs execute from a
// copy the agent cannot write; the lint is advisory because a data file read is legitimate.
func sourcesFromPVC(line string) bool {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return false
	}
	if fields[0] != "source" && fields[0] != "." {
		return false
	}
	return strings.Contains(fields[1], "/data") || strings.HasPrefix(fields[1], "./") || strings.HasPrefix(fields[1], "$")
}

// shellEvalRe matches `eval` in a *command* position: at the start of the line,
// after a shell separator, after `then`/`do`/`else`, or opening a quoted `-c`
// body. Matching the bare substring instead also fires on `mongosh --eval
// '<literal JS>'` — the ordinary shape of a document repair, and one whose bytes
// are exactly what the reviewer read — so the warning appeared on nearly every
// mongo script and taught both agents and reviewers to discount it.
var shellEvalRe = regexp.MustCompile("(?:^|[;&|(){}\"'`]|\\b(?:then|do|else)[ \t])[ \t]*eval[ \t]")

// usesShellEval reports whether the line hands a constructed string to the shell
// to execute, which is what makes the approved bytes an unreliable description of
// what will run.
func usesShellEval(line string) bool {
	return shellEvalRe.MatchString(line)
}

// pipesRemoteToShell spots the curl|bash family.
func pipesRemoteToShell(line string) bool {
	if !strings.Contains(line, "|") {
		return false
	}
	fetches := strings.Contains(line, "curl") || strings.Contains(line, "wget")
	if !fetches {
		return false
	}
	after := line[strings.Index(line, "|")+1:]
	for _, sh := range []string{"bash", "sh", "zsh", "python", "node"} {
		if strings.Contains(after, sh) {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
