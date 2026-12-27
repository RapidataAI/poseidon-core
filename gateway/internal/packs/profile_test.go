package packs

import (
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// The pack asks; the module caps.
func TestEffective(t *testing.T) {
	m := moduleapi.Profile{Name: "research-readonly", Pack: "org/example", Web: true,
		Allow: moduleapi.Allow{MCP: []string{"gmail"}, Secrets: []string{"SERP_KEY"}}}
	got := Effective(m, packs.ProfileSpec{Skills: []string{"b", "a", "a"}, MCP: []string{"slack", "gmail"},
		Secrets: []string{"STRIPE_KEY", "SERP_KEY"}, Model: "opus"})
	if !slices.Equal(got.Skills, []string{"a", "b"}) || !slices.Equal(got.MCP, []string{"gmail"}) ||
		!slices.Equal(got.Secrets, []string{"SERP_KEY"}) || got.Model != "opus" || !got.Web || got.Pack != "org/example" {
		t.Errorf("effective = %+v", got)
	}
}
