package packs

import (
	"slices"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestDiff(t *testing.T) {
	pinned := &poseidonv1alpha1.Snapshot{Image: "img:1", Packs: []poseidonv1alpha1.PackRef{
		{Name: "org/example", Rev: 3}, {Name: "team/old", Rev: 2},
	}}
	fresh := &poseidonv1alpha1.Snapshot{
		Packs: []poseidonv1alpha1.PackRef{
			{Name: "org/example", Rev: 5}, {Name: "user/riley", Rev: 4},
		},
		Settings: &poseidonv1alpha1.UserSettings{OutputStyle: "concise"},
	}
	want := []Update{
		{Pack: "org/example", Change: "newer", From: 3, To: 5},
		{Pack: "user/riley", Change: "added", To: 4},
		{Pack: "team/old", Change: "removed", From: 2},
		{Change: "settings"},
	}
	if got := Diff(pinned, fresh); !slices.Equal(got, want) {
		t.Errorf("Diff = %+v\nwant %+v", got, want)
	}
	if got := Diff(fresh, fresh); len(got) != 0 {
		t.Errorf("an up-to-date session has updates: %+v", got)
	}
	empty := &poseidonv1alpha1.Snapshot{Packs: fresh.Packs, Settings: &poseidonv1alpha1.UserSettings{}}
	if got := Diff(empty, &poseidonv1alpha1.Snapshot{Packs: fresh.Packs}); len(got) != 0 {
		t.Errorf("empty settings vs none must not differ: %+v", got)
	}
	if Diff(nil, fresh) != nil || Diff(pinned, nil) != nil {
		t.Error("a legacy or unresolvable session has nothing to update")
	}
}
