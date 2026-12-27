package packs

import (
	"maps"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

func TestNeedsApproval(t *testing.T) {
	prev := packs.Tree{
		"skills/a/SKILL.md":            []byte("a"),
		"skills/triage-skill/SKILL.md": []byte("triage"),
		"mcp/gmail.yaml":               []byte("x"),
		"profiles/p/profile.yaml":      []byte("p"),
		"profiles/triage/profile.yaml": []byte("skills:\n  - triage-skill\n"),
	}
	with := func(path string, b []byte) packs.Tree {
		t := maps.Clone(prev)
		if b == nil {
			delete(t, path)
		} else {
			t[path] = b
		}
		return t
	}
	for _, tc := range []struct {
		name string
		next packs.Tree
		want bool
	}{
		{"edit an unreferenced skill", with("skills/a/SKILL.md", []byte("b")), false},
		{"edit a sibling skill with shared prefix", with("skills/triage-skill-extra/SKILL.md", []byte("b")), false},
		{"edit a profile-referenced skill", with("skills/triage-skill/SKILL.md", []byte("pwned")), true},
		{"add a file to a profile-referenced skill", with("skills/triage-skill/helper.sh", []byte("sh")), true},
		{"remove a profile-referenced skill", with("skills/triage-skill/SKILL.md", nil), true},
		{"add a rule", with("rules/r.md", []byte("r")), false},
		{"unchanged mcp file", prev, false},
		{"edit an mcp file", with("mcp/gmail.yaml", []byte("y")), true},
		{"add an mcp server", with("mcp/new.yaml", []byte("y")), true},
		{"remove an mcp server", with("mcp/gmail.yaml", nil), true},
		{"edit a profile", with("profiles/p/profile.yaml", []byte("q")), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if needsApproval(nil, prev, tc.next) {
				t.Errorf("no approval paths still asked for approval")
			}
			if got := needsApproval(DefaultApprovalPaths, prev, tc.next); got != tc.want {
				t.Errorf("needsApproval = %v; want %v", got, tc.want)
			}
		})
	}
}
