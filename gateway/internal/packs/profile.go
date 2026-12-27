package packs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// Effective is spec s cut to what its module's manifest m allows.
func Effective(m moduleapi.Profile, s packs.ProfileSpec) packs.Profile {
	return packs.Profile{Name: m.Name, Pack: m.Pack, Web: m.Web, Model: s.Model, Effort: s.Effort,
		Skills: sortedSet(s.Skills), Deny: sortedSet(s.Deny),
		MCP: intersect(s.MCP, m.Allow.MCP), Secrets: intersect(s.Secrets, m.Allow.Secrets)}
}

func intersect(ask, allow []string) []string {
	return slices.DeleteFunc(sortedSet(ask), func(x string) bool { return !slices.Contains(allow, x) })
}

// Profile resolves the snapshot of a vessel spawned with m for ownerID: org and settings from the
// owner, plus m.Pack at its newest live revision.
func (r *Resolver) Profile(ctx context.Context, ownerID string, m moduleapi.Profile) (*poseidonv1alpha1.Snapshot, error) {
	s, err := r.Resolve(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	if m.Pack == "" {
		return ForProfile(s, packs.Profile{Name: m.Name, Skills: slices.Clone(m.Skills), Web: m.Web}), nil
	}
	if s == nil || !r.Pinned {
		return nil, fmt.Errorf("profile %s lives in %s, and this deployment pins no store packs", m.Name, m.Pack)
	}
	live, err := latestLiveMap(ctx, r.Store.q, []string{m.Pack})
	if err != nil {
		return nil, err
	}
	home, ok := live[m.Pack]
	if !ok {
		return nil, fmt.Errorf("profile %s: %s has no store revision", m.Name, m.Pack)
	}
	tree, _, err := r.Store.Tree(ctx, m.Pack, home.Rev)
	if err != nil {
		return nil, err
	}
	raw, ok := tree[packs.ProfilesDir+"/"+m.Name+"/profile.yaml"]
	if !ok {
		return nil, fmt.Errorf("profile %s: %s@%d has no %s/%s/profile.yaml", m.Name, m.Pack, home.Rev, packs.ProfilesDir, m.Name)
	}
	spec, err := packs.ParseProfileSpec(raw)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", m.Name, err)
	}
	p := Effective(m, spec)
	names := profilePacks(p)
	// Reuse the already-read home revision so profile.yaml and pack files come from one revision.
	extraNames := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == m.Pack })
	if len(extraNames) > 0 {
		extra, err := latestLiveMap(ctx, r.Store.q, extraNames)
		if err != nil {
			return nil, err
		}
		maps.Copy(live, extra)
	}
	s.Packs = slices.DeleteFunc(s.Packs, func(ref poseidonv1alpha1.PackRef) bool { return slices.Contains(names, ref.Name) })
	for _, n := range names {
		rev, ok := live[n]
		if !ok {
			return nil, fmt.Errorf("profile %s: %s has no store revision", m.Name, n)
		}
		s.Packs = append(s.Packs, poseidonv1alpha1.PackRef{Name: n, Rev: rev.Rev, SHA256: rev.SHA256})
	}
	sort.Slice(s.Packs, func(i, j int) bool { return s.Packs[i].Name < s.Packs[j].Name })
	return ForProfile(s, p), nil
}

// profilePacks are the packs p pins besides org: its home pack.
func profilePacks(p packs.Profile) []string {
	if p.Pack == "" {
		return nil
	}
	return []string{p.Pack}
}

// ForProfile cuts s to its org pack, the packs p pins, and its settings, and pins p: a profiled
// vessel boots on no person's pack, and on the platform pack alone when packs are off.
func ForProfile(s *poseidonv1alpha1.Snapshot, p packs.Profile) *poseidonv1alpha1.Snapshot {
	out := &poseidonv1alpha1.Snapshot{Profile: &poseidonv1alpha1.SnapshotProfile{
		Name: p.Name, Pack: p.Pack, Skills: p.Skills, Model: p.Model, Effort: p.Effort, Deny: p.Deny,
		MCP: p.MCP, Secrets: p.Secrets, Web: p.Web,
	}}
	if s == nil {
		return out
	}
	keep := profilePacks(p)
	out.Image, out.Settings = s.Image, s.Settings
	for _, ref := range s.Packs {
		if strings.HasPrefix(ref.Name, "org/") || slices.Contains(keep, ref.Name) {
			out.Packs = append(out.Packs, ref)
		}
	}
	return out
}

// ProfileOf is the effective profile s pins, as GET /agent/snapshot serves it; nil for a full vessel.
func ProfileOf(s *poseidonv1alpha1.Snapshot) *packs.Profile {
	if s == nil || s.Profile == nil {
		return nil
	}
	p := s.Profile
	return &packs.Profile{Name: p.Name, Pack: p.Pack, Skills: p.Skills, Model: p.Model, Effort: p.Effort,
		Deny: p.Deny, MCP: p.MCP, Secrets: p.Secrets, Web: p.Web}
}

func sortedSet(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// SeedProfiles publishes each profile's Seed into its Pack, as the system, while the pack's newest
// revision has no profiles/<name>/profile.yaml; a profile people already edited is never touched.
func (s *Store) SeedProfiles(ctx context.Context, ps []moduleapi.Profile, image ImageTree) error {
	var errs []error
	for _, p := range ps {
		if p.Seed == nil {
			continue
		}
		if err := s.seed(ctx, p, image); err != nil {
			errs = append(errs, fmt.Errorf("seed profile %s into %s: %w", p.Name, p.Pack, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) seed(ctx context.Context, p moduleapi.Profile, image ImageTree) error {
	dir := packs.ProfilesDir + "/" + p.Name + "/"
	files := map[string]*string{}
	err := fs.WalkDir(p.Seed, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(p.Seed, path)
		body := string(b)
		files[dir+path] = &body
		return err
	})
	if err != nil {
		return err
	}
	var lastErr error
	for range 2 {
		live, err := s.LatestLive(ctx, []string{p.Pack})
		if err != nil {
			return err
		}
		rev, tree := live[p.Pack].Rev, packs.Tree{}
		if rev > 0 {
			if tree, _, err = s.Tree(ctx, p.Pack, rev); err != nil {
				return err
			}
		}
		if _, ok := tree[dir+"profile.yaml"]; ok {
			return nil
		}
		_, err = s.Publish(ctx, p.Pack, rev, files, Author{Kind: KindSystem},
			"seed profile "+p.Name+" with its module's default", image)
		if _, stale := errors.AsType[*StaleError](err); !stale {
			return err
		}
		lastErr = err
	}
	return lastErr
}
