package splits

import (
	"strings"
	"testing"
)

// Children are waited for and detached sessions are not, so a mixed split tells the node both;
// an all-detached one must not tell it to sit and wait.
func TestBuildApprovalPrompt(t *testing.T) {
	child := func(name, repo, goal string, detached bool) spawnedChild {
		return spawnedChild{name: name, subtask: ProposedSubtask{Repo: repo, Goal: goal, Detached: detached}}
	}
	for _, tc := range []struct {
		name     string
		children []spawnedChild
		want     []string
		unwanted []string
	}{
		{"one child", []spawnedChild{child("node-ab12cd", "example-org/example-api", "add the webhook endpoint", false)},
			[]string{"1 child session is now running", "node-ab12cd [example-org/example-api] — add the webhook endpoint",
				"messages you itself when it finishes"}, nil},
		{"no repo", []spawnedChild{child("node-1", "", "backend", false), child("node-2", "", "frontend", false)},
			[]string{"2 child sessions are now running"}, []string{"[]"}},
		{"mixed", []spawnedChild{child("node-1", "", "the feature", false), child("session-2", "", "fix the lint job", true),
			child("session-3", "", "retire the dead flag", true)},
			[]string{"1 child session is now running", "messages you itself when it finishes",
				"2 sessions were spawned as their own feature, NOT as your children", "session-2", "session-3", "cannot"},
			[]string{"3 child sessions"}},
		{"all detached", []spawnedChild{child("session-1", "", "fix the lint job", true)},
			[]string{"1 session was spawned as its own feature, NOT as your child"},
			[]string{"conductor", "stop here and wait", "messages you itself"}},
	} {
		got := buildApprovalPrompt(tc.children)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q:\n%s", tc.name, want, got)
			}
		}
		for _, unwanted := range tc.unwanted {
			if strings.Contains(got, unwanted) {
				t.Errorf("%s: should not contain %q:\n%s", tc.name, unwanted, got)
			}
		}
	}
}
