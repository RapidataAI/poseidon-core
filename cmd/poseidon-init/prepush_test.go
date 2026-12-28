package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The pre-push hook refuses main and master except in the agent's scratch repos and the exact repos the owner names.
func TestPrePushGuardsMain(t *testing.T) {
	const notes = "https://git.example.com/ada/notes.git"
	for _, tc := range []struct {
		name, url, ref, repos string
		allowed               bool
	}{
		{"main is refused by default", notes, "main", "", false},
		{"master is refused by default", notes, "master", "", false},
		{"another branch passes", notes, "topic", "", true},
		{"a scratch repo passes", "https://git.example.com/acme/agent-x.git", "main", "", true},
		{"a named repo passes", notes, "main", "git.example.com/ada/notes", true},
		{"one of several, with credentials in the URL", "https://x:tok@git.example.com/ada/notes", "main",
			"git.example.com/ada/todo,\ngit.example.com/ada/notes", true},
		{"scp-style URL", "git@git.example.com:ada/notes.git", "main", "git.example.com/ada/notes", true},
		{"ssh URL", "ssh://git@git.example.com/ada/notes.git", "main", "git.example.com/ada/notes", true},
		{"same name, other owner", "https://git.example.com/acme/notes.git", "main", "git.example.com/ada/notes", false},
		{"same owner and name, other host", "https://git.other.example/ada/notes.git", "main", "git.example.com/ada/notes", false},
		{"the named host only as user info", "https://git.example.com:x@git.other.example/ada/notes", "main",
			"git.example.com/ada/notes", false},
		{"a longer name", "https://git.example.com/ada/notes-old.git", "main", "git.example.com/ada/notes", false},
		{"a bare name matches nothing", notes, "main", "notes ada/notes", false},
		{"a pattern matches nothing", notes, "main", "git.example.com/ada/* *", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "../../vessel/git-hooks/pre-push", "origin", tc.url)
			cmd.Env = append(os.Environ(), "BASH_ENV=", "POSEIDON_AGENT_REPO_PREFIX=agent-", "PUSH_TO_MAIN_REPOS="+tc.repos)
			cmd.Stdin = strings.NewReader("refs/heads/x 1 refs/heads/" + tc.ref + " 0\n")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
				t.Fatalf("hook failed: %v\n%s", err, out)
			}
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed = %t, want %t\n%s", err == nil, tc.allowed, out)
			}
		})
	}
}
