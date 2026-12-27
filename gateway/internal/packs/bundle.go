package packs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// bundleFormat is part of every bundle's cache key: bump it when packs.Bundle lays a snapshot out differently.
const bundleFormat = "bundle/v3"

// WithoutUserPacks returns a shallow copy of s with user/* pack refs omitted.
func WithoutUserPacks(s *poseidonv1alpha1.Snapshot) *poseidonv1alpha1.Snapshot {
	if s == nil {
		return nil
	}
	cp := *s
	cp.Packs = make([]poseidonv1alpha1.PackRef, 0, len(s.Packs))
	for _, p := range s.Packs {
		if !strings.HasPrefix(p.Name, "user/") {
			cp.Packs = append(cp.Packs, p)
		}
	}
	return &cp
}

// Refs are the packs s pins as GET /agent/snapshot serves them; org and a profile's home pack are required.
func Refs(s *poseidonv1alpha1.Snapshot) []packs.Ref {
	if s == nil {
		return nil
	}
	home := ""
	if s.Profile != nil {
		home = s.Profile.Pack
	}
	out := make([]packs.Ref, 0, len(s.Packs))
	for _, p := range s.Packs {
		scope, _, _ := strings.Cut(p.Name, "/")
		out = append(out, packs.Ref{Name: p.Name, Scope: scope, Rev: p.Rev, SHA256: p.SHA256,
			Required: Required(p.Name) || home != "" && home == p.Name})
	}
	return out
}

// Bundle is what a vessel pinned to s boots on besides its image's platform pack (packs.Bundle), as a
// gzip tar plus its tree hash, cached under s's hash: revisions never change, so neither does the bundle.
// A required pack without a store revision is packs.ErrIncomplete.
func (s *Store) Bundle(ctx context.Context, cache ArchiveCache, snap *poseidonv1alpha1.Snapshot) ([]byte, string, error) {
	key := bundleKey(snap)
	if cache != nil {
		b, err := cache.Get(ctx, key)
		if err != nil {
			slog.WarnContext(ctx, "packs: bundle cache read failed", "key", key, "error", err)
		} else if b != nil {
			t, err := packs.Unarchive(bytes.NewReader(b), packs.MaxBundleBytes)
			if err == nil {
				return b, t.Hash(), nil
			}
			slog.WarnContext(ctx, "packs: cached bundle unreadable; rebuilding", "key", key, "error", err)
		}
	}
	t, err := packs.Bundle(Refs(snap), ProfileOf(snap), func(r packs.Ref) (packs.Tree, error) {
		if r.Rev < 1 {
			return nil, packs.ErrNoRevision
		}
		t, _, err := s.Tree(ctx, r.Name, r.Rev)
		return t, err
	})
	if err != nil {
		return nil, "", err
	}
	b, err := t.Archive()
	if err != nil {
		return nil, "", err
	}
	if cache != nil {
		if err := cache.Put(ctx, key, b); err != nil {
			slog.WarnContext(ctx, "packs: bundle cache write failed", "key", key, "error", err)
		}
	}
	return b, t.Hash(), nil
}

// bundleKey is "bundles/<sha256 over the format, the pinned revisions and the profile>.tar.gz".
func bundleKey(s *poseidonv1alpha1.Snapshot) string {
	h := sha256.New()
	fmt.Fprintln(h, bundleFormat)
	refs := slices.Clone(s.Packs)
	slices.SortFunc(refs, func(a, b poseidonv1alpha1.PackRef) int { return strings.Compare(a.Name, b.Name) })
	for _, p := range refs {
		fmt.Fprintf(h, "%s@%d %s\n", p.Name, p.Rev, p.SHA256)
	}
	if p := ProfileOf(s); p != nil {
		b, _ := json.Marshal(p)
		h.Write(b)
	}
	return "bundles/" + hex.EncodeToString(h.Sum(nil)) + ".tar.gz"
}
