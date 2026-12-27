package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BundleFile is the manifest at the root of a bundle.
const BundleFile = "bundle.json"

// MaxBundleBytes caps a bundle: one vessel's org and user packs together.
const MaxBundleBytes = 32 << 20

// ErrNoRevision is a pinned pack whose revision a bundle's reader does not hold.
var ErrNoRevision = errors.New("no such pack revision")

// ErrIncomplete is a bundle whose required pack has no revision: its vessel waits rather than boot without it.
var ErrIncomplete = errors.New("a required pack has no revision")

// BundleManifest is a bundle's bundle.json.
type BundleManifest struct {
	Packs   []Ref    `json:"packs"`
	Skipped []string `json:"skipped,omitempty"` // optional packs with no revision
	Shadows []Shadow `json:"shadows,omitempty"`
}

// RelDir is a pack's directory under a packs root: "orgs/acme" for "org/acme".
func RelDir(name string) string {
	if scope, handle, ok := strings.Cut(name, "/"); ok {
		return scope + "s/" + handle
	}
	return name
}

// Bundle is what a vessel pinned to refs boots on besides its image's platform pack: each pack read
// by read and cut to p when set, laid out as one packs root without the skills and MCP files another
// of them shadows, plus its BundleFile.
func Bundle(refs []Ref, p *Profile, read func(Ref) (Tree, error)) (Tree, error) {
	trees := map[string]Tree{}
	var m BundleManifest
	for _, ref := range refs {
		t, err := read(ref)
		switch {
		case errors.Is(err, ErrNoRevision) && ref.Required:
			return nil, fmt.Errorf("%w: %s@%d", ErrIncomplete, ref.Name, ref.Rev)
		case errors.Is(err, ErrNoRevision):
			m.Skipped = append(m.Skipped, ref.Name)
			continue
		case err != nil:
			return nil, fmt.Errorf("%s@%d: %w", ref.Name, ref.Rev, err)
		}
		if p != nil {
			t = t.Cut(ref.Name, *p)
		}
		trees[ref.Name] = t
		m.Packs = append(m.Packs, Ref{Name: ref.Name, Scope: ref.Scope, Rev: ref.Rev, Required: ref.Required})
	}
	keep, shadows, err := installed(trees)
	if err != nil {
		return nil, err
	}
	out, total := Tree{}, 0
	for name, t := range trees {
		for path, b := range t {
			if keep(name, path) {
				out[RelDir(name)+"/"+path] = b
				total += len(b)
			}
		}
	}
	if total > MaxBundleBytes {
		return nil, fmt.Errorf("bundle over %d bytes", MaxBundleBytes)
	}
	m.Shadows = shadows
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	out[BundleFile] = append(b, '\n')
	return out, nil
}

// installed plans trees as PlanSkills and PlanMCP do and reports which of their files a vessel installs.
func installed(trees map[string]Tree) (func(pack, path string) bool, []Shadow, error) {
	dir, err := os.MkdirTemp("", "pack-bundle-")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = RemoveTree(dir) }()
	for name, t := range trees {
		if err := WriteTree(filepath.Join(dir, RelDir(name)), t); err != nil {
			return nil, nil, err
		}
	}
	ps, err := LoadAll(dir)
	if err != nil {
		return nil, nil, err
	}
	plan := PlanSkills(ps)
	mcp, mcpShadows := PlanMCP(ps)
	wins := map[string]bool{}
	for _, s := range plan.Skills {
		wins[s.Pack+"\x00skills/"+filepath.Base(s.Dir)] = true
	}
	for _, f := range mcp {
		wins[f.Pack+"\x00mcp/"+f.ID+".yaml"] = true
	}
	keep := func(pack, path string) bool {
		top, rest, _ := strings.Cut(path, "/")
		switch top {
		case "skills":
			skill, _, _ := strings.Cut(rest, "/")
			return wins[pack+"\x00skills/"+skill]
		case "mcp":
			return wins[pack+"\x00"+path]
		}
		return true
	}
	return keep, append(plan.Shadows, mcpShadows...), nil
}
