package main

import (
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// rebaseThenPush is `git rebase --continue` and a push in one command: a rebase that stops again on a
// conflict still pushes the half-rebased branch.
var rebaseThenPush = regexp.MustCompile(`\brebase\s+--continue\b[\s\S]*\bpush\b`)

// shellWords splits a command into the words a shell would see, near enough to spot programs and
// assignments; quotes are dropped and ; & | ( ) < > end a word.
func shellWords(cmd string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range cmd {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case strings.ContainsRune(" \t\n;&|()<>", r):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// commandDecision refuses a shell command the platform forbids outright; the reason names the way that works.
func commandDecision(cmd string, harnesses []harness.Manifest) (harness.Decision, bool) {
	if rebaseThenPush.MatchString(cmd) {
		return deny("Run `git rebase --continue` on its own, check `git status` shows no rebase in progress, " +
			"then push in a separate command: chained, a rebase that stops on the next conflict pushes " +
			"a half-rebased branch."), true
	}
	if v, ok := inferenceOverride(shellWords(cmd), harnesses); ok {
		return deny("This command points an agent CLI at " + v + ". Your own inference runs only on the session " +
			"owner's own login: run the CLI without overriding it, or stop and say which limit you hit."), true
	}
	return harness.Decision{}, false
}

// inferenceOverride is the variable a command sets for a harness's own CLI that it runs, when it does.
func inferenceOverride(words []string, harnesses []harness.Manifest) (string, bool) {
	var vars, procs []string
	for _, m := range harnesses {
		vars = append(vars, m.InferenceEnv...)
		if m.ProcessName != "" {
			procs = append(procs, m.ProcessName)
		}
	}
	set, runs := "", false
	for _, w := range words {
		if name, _, ok := strings.Cut(w, "="); ok && slices.Contains(vars, name) {
			set = name
		}
		if i := strings.LastIndexByte(w, '/'); slices.Contains(procs, w[i+1:]) {
			runs = true
		}
	}
	return set, set != "" && runs
}

func deny(reason string) harness.Decision {
	return harness.Decision{Decision: "deny", Reason: reason}
}
