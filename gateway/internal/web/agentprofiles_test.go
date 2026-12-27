package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	packspkg "github.com/RapidataAI/poseidon-core/pkg/packs"
)

// A profile names platform and org skills, never a person's.
func TestProfileSkillsAreSharedOnes(t *testing.T) {
	entries := []packs.Entry{
		{Name: "platform", Scope: "platform", Skills: []packs.SkillInfo{{Name: "notes"}}},
		{Name: "org/example", Scope: "org", Skills: []packs.SkillInfo{{Name: "triage"}, {Name: "metrics-report"}}},
		{Name: "user/riley", Scope: "user", Skills: []packs.SkillInfo{{Name: "mine"}}},
	}
	var got []string
	for _, s := range profileSkills(entries, "org/example") {
		got = append(got, s.Name)
	}
	want := []string{"notes", "triage", "metrics-report"}
	if len(got) != len(want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("skills = %v, want %v", got, want)
		}
	}
}

func TestListedSpecSendsEmptyListsNotNull(t *testing.T) {
	b, err := json.Marshal(listedSpec(packspkg.ProfileSpec{Skills: []string{"notes"}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"mcp":[]`, `"secrets":[]`, `"deny":[]`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("%s missing from %s", key, b)
		}
	}
}
