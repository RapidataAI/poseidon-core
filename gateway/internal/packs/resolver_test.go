package packs

import (
	"context"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func names(s *poseidonv1alpha1.Snapshot) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, p := range s.Packs {
		out = append(out, p.Name)
	}
	return out
}

func TestResolve_DisabledIsLegacy(t *testing.T) {
	var nilResolver *Resolver
	if s := nilResolver.ResolveOrUnpinned(context.Background(), "a@example.com"); s != nil {
		t.Error("a nil resolver must give a legacy boot")
	}
	r := &Resolver{Org: "example"}
	if s := r.ResolveOrUnpinned(context.Background(), "a@example.com"); s != nil {
		t.Error("resolving switched off must give a legacy boot, not an org-only one")
	}
}
