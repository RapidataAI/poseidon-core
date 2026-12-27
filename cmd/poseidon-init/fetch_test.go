package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// The PVC copy of a bundle is used only while its tree hash is the snapshot's; the gateway's is
// refused unless it hashes to it, and lands read-only.
func TestGatewayBundle(t *testing.T) {
	tree := packs.Tree{"orgs/o/skills/a/SKILL.md": []byte(skill("a")), packs.BundleFile: []byte("{}\n")}
	arc, err := tree.Archive()
	if err != nil {
		t.Fatal(err)
	}
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/agent/packs" || r.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(arc)
	}))
	t.Cleanup(srv.Close)
	sc := snapshotConfig{gatewayURL: srv.URL, token: "tok", vessel: "v1"}
	for _, c := range []struct {
		name   string
		sha    string
		cached packs.Tree
		hits   int
		ok     bool
	}{
		{"cold PVC fetches", tree.Hash(), nil, 1, true},
		{"warm PVC skips the gateway", tree.Hash(), tree, 0, true},
		{"tampered PVC copy is fetched again", tree.Hash(), packs.Tree{"x": []byte("y")}, 1, true},
		{"served tree is not the pinned one", strings.Repeat("0", 64), nil, 1, false},
		{"hash that is no sha256", "../x", nil, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			t.Cleanup(func() { _ = packs.RemoveTree(root) })
			if c.cached != nil {
				if err := packs.WriteTree(filepath.Join(root, c.sha), c.cached); err != nil {
					t.Fatal(err)
				}
			}
			before := hits
			dir, err := gatewayBundle(sc, root, srv.Client())(c.sha)
			if (err == nil) != c.ok || hits-before != c.hits {
				t.Fatalf("err = %v after %d fetches; want ok=%v after %d", err, hits-before, c.ok, c.hits)
			}
			if !c.ok {
				return
			}
			if got, _ := packs.ReadTree(dir, packs.MaxBundleBytes); got.Hash() != tree.Hash() {
				t.Error("the bundle on the PVC is not the pinned one")
			}
			if err := os.WriteFile(filepath.Join(dir, "x.md"), []byte("x"), 0o644); err == nil {
				t.Error("the PVC copy must be read-only")
			}
		})
	}
}

// workspaceFiles maps every file the agent can read (skills through their links, the rules handed to
// the harness, AGENTS.md) to its content, keyed by workspace-relative path.
func workspaceFiles(t *testing.T, ws string, lay layout) map[string]string {
	t.Helper()
	out := map[string]string{}
	add := func(rel string, b []byte) { out[rel] = string(b) }
	entries, _ := os.ReadDir(filepath.Join(ws, "skills"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		tree, err := packs.ReadTree(filepath.Join(ws, "skills", e.Name())+"/", packs.MaxPackBytes)
		if err != nil {
			t.Fatal(err)
		}
		for p, b := range tree {
			add("skills/"+e.Name()+"/"+p, b)
		}
	}
	for _, r := range lay.rules {
		add("rules/"+r.File, []byte(r.Body))
	}
	b, _ := os.ReadFile(filepath.Join(ws, "AGENTS.md"))
	add("AGENTS.md", b)
	return out
}

// Golden for the bundle: an image of platform and module packs plus one bundle of the org pack assembles
// exactly the workspace a local boot of every pack on disk does.
func TestAssemble_BundleMatchesImage(t *testing.T) {
	local := newEnv(t, repoPacks())
	localLay, err := assemble(local.cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	slim := t.TempDir()
	for _, dir := range []string{"platform", packs.ModulesDir} {
		tree, err := packs.ReadTree(filepath.Join(repoPacks(), dir), packs.MaxPackBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := packs.WriteTree(filepath.Join(slim, dir), tree); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = packs.RemoveTree(filepath.Join(slim, dir)) })
	}

	s := snap("org/example")
	store := newEnv(t, slim)
	storeLay, err := assemble(store.cfg, s, bundled(t, repoPacks(), s))
	if err != nil {
		t.Fatal(err)
	}

	want, got := workspaceFiles(t, local.ws, localLay), workspaceFiles(t, store.ws, storeLay)
	if len(want) < 20 || len(got) != len(want) {
		t.Fatalf("workspace files: bundle %d, image %d", len(got), len(want))
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s differs between the image and the bundle", p)
		}
	}
}

// A boot without a snapshot and without an org pack on disk has no org policy: the agent waits.
func TestAssemble_NoSnapshotWithoutOrgBlocks(t *testing.T) {
	slim := t.TempDir()
	for _, dir := range []string{"platform", packs.ModulesDir} {
		tree, err := packs.ReadTree(filepath.Join(repoPacks(), dir), packs.MaxPackBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := packs.WriteTree(filepath.Join(slim, dir), tree); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = packs.RemoveTree(filepath.Join(slim, dir)) })
	}

	e := newEnv(t, slim)
	if _, err := assemble(e.cfg, nil, nil); !errors.Is(err, ErrPolicyUnavailable) {
		t.Fatalf("boot without snapshot or org: err = %v, want ErrPolicyUnavailable", err)
	}
}
