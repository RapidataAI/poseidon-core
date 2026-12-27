package packs

import (
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

func TestRefs_RequiresOrg(t *testing.T) {
	got := Refs(&poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "org/example"},
		{Name: "user/riley", Rev: 2, SHA256: "cd"}}})
	want := []packs.Ref{
		{Name: "org/example", Scope: "org", Required: true},
		{Name: "user/riley", Scope: "user", Rev: 2, SHA256: "cd"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Refs = %+v, want %+v", got, want)
	}
}
