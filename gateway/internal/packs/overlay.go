package packs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// revDirs materialises store revisions on local disk once; a revision never changes.
type revDirs struct {
	mu    sync.Mutex
	root  string
	packs map[string]packs.Pack // "<name>@<rev>"
}

var materialised = &revDirs{root: filepath.Join(os.TempDir(), "poseidon-pack-revs"), packs: map[string]packs.Pack{}}

func (d *revDirs) load(ctx context.Context, s *Store, name string, rev int64) (packs.Pack, error) {
	key := fmt.Sprintf("%s@%d", name, rev)
	d.mu.Lock()
	defer d.mu.Unlock()
	if p, ok := d.packs[key]; ok {
		return p, nil
	}
	t, _, err := s.Tree(ctx, name, rev)
	if err != nil {
		return packs.Pack{}, err
	}
	dir := filepath.Join(d.root, strings.ReplaceAll(name, "/", "-")+fmt.Sprintf("@%d", rev))
	_ = packs.RemoveTree(dir)
	if err := packs.WriteTree(dir, t); err != nil {
		return packs.Pack{}, err
	}
	p, err := packs.Load(dir, name)
	if err != nil {
		return packs.Pack{}, err
	}
	d.packs[key] = p
	return p, nil
}

// Overlay is the catalog as new sessions see it: each pack's newest live store revision
// where one exists, else the image copy. Store-only packs are included.
func (c *Catalog) Overlay(ctx context.Context, s *Store) (*Catalog, map[string]int64) {
	revs := map[string]int64{}
	if c == nil {
		return c, revs
	}
	rows, err := s.q.AllLatestLiveRevisions(ctx)
	if err != nil {
		return c, revs
	}
	byName := map[string]packs.Pack{}
	for _, p := range c.packs {
		byName[p.Name] = p
	}
	for _, r := range rows {
		p, err := materialised.load(ctx, s, r.Pack, r.Rev)
		if err != nil {
			continue
		}
		byName[r.Pack] = packs.Prune([]packs.Pack{p}, c.features)[0]
		revs[r.Pack] = r.Rev
	}
	out := &Catalog{features: c.features, image: c.image}
	for _, p := range byName {
		out.packs = append(out.packs, p)
	}
	sort.Slice(out.packs, func(i, j int) bool { return out.packs[i].Name < out.packs[j].Name })
	return out, revs
}

// HasImage reports whether the catalog loaded an image pack named name.
func (c *Catalog) HasImage(name string) bool {
	if c == nil {
		return false
	}
	for _, p := range c.image {
		if p.Name == name {
			return true
		}
	}
	return false
}

// ImageTree is the image copy of a pack, the base of its first store revision.
func (c *Catalog) ImageTree(name string) (packs.Tree, bool) {
	if c == nil {
		return nil, false
	}
	for _, p := range c.image {
		if p.Name == name {
			t, err := p.Tree(packs.MaxPackBytes)
			return t, err == nil
		}
	}
	return nil, false
}
