package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// memoryGateway is /agent/memory over one in-memory file set per owner, refusing a POST whose
// base predates a change to a path it touches.
type memoryGateway struct {
	owner   string
	files   map[string]map[string]string
	posts   int
	rev     int64
	changed map[string]int64
	shared  bool
}

func (g *memoryGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tok" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if g.files[g.owner] == nil {
		g.files[g.owner] = map[string]string{}
	}
	if g.changed == nil {
		g.changed = map[string]int64{}
	}
	mine := g.files[g.owner]
	if r.Method == http.MethodPost && g.shared {
		http.Error(w, `{"error":"shared_vessel"}`, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		g.posts++
		var c memoryPost
		_ = json.NewDecoder(r.Body).Decode(&c)
		touched := slices.Clone(c.Delete)
		for _, f := range c.Put {
			touched = append(touched, f.Path)
		}
		for _, p := range touched {
			if g.changed[g.owner+p] > c.Base {
				http.Error(w, "moved", http.StatusConflict)
				return
			}
		}
		g.rev++
		for _, f := range c.Put {
			mine[f.Path] = f.Body
			g.changed[g.owner+f.Path] = g.rev
		}
		for _, p := range c.Delete {
			delete(mine, p)
			g.changed[g.owner+p] = g.rev
		}
	}
	s := usermemory.State{Owner: g.owner, Rev: g.rev}
	for p, b := range mine {
		s.Files = append(s.Files, usermemory.File{Path: p, Body: b})
	}
	_ = json.NewEncoder(w).Encode(s)
}

func TestSyncMemory(t *testing.T) {
	gw := &memoryGateway{owner: "jordan@example.com", files: map[string]map[string]string{
		"jordan@example.com": {"MEMORY.md": "- [Role](role.md)\n", "role.md": "Founder\n"},
		"riley@example.com":  {"MEMORY.md": "- riley\n"},
	}}
	srv := httptest.NewServer(gw)
	defer srv.Close()
	data := t.TempDir()
	cfg := memoryConfig{
		snapshot:  snapshotConfig{gatewayURL: srv.URL, token: "tok", vessel: "v"},
		dir:       filepath.Join(data, "memory"),
		statePath: filepath.Join(data, "memory-sync.json"),
	}
	sync := func() {
		t.Helper()
		if err := syncMemory(cfg, srv.Client()); err != nil {
			t.Fatalf("syncMemory: %v", err)
		}
	}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(cfg.dir, p))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}
	write := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(cfg.dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(cfg.dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sync()
	if read("MEMORY.md") != "- [Role](role.md)\n" || read("role.md") != "Founder\n" || gw.posts != 0 {
		t.Fatalf("first boot did not pull: MEMORY=%q role=%q posts=%d", read("MEMORY.md"), read("role.md"), gw.posts)
	}

	write("topics/deploy.md", "argo\n")
	_ = os.Remove(filepath.Join(cfg.dir, "role.md"))
	write("MEMORY.md", "- [Deploy](topics/deploy.md)\n")
	sync()
	mine := gw.files["jordan@example.com"]
	if mine["topics/deploy.md"] != "argo\n" || mine["MEMORY.md"] != "- [Deploy](topics/deploy.md)\n" {
		t.Fatalf("local edits not pushed: %v", mine)
	}
	if _, ok := mine["role.md"]; ok {
		t.Fatalf("local delete not pushed: %v", mine)
	}

	// Another vessel of the same owner wrote and deleted meanwhile.
	remote := func(p, body string) {
		gw.rev++
		gw.changed["jordan@example.com"+p] = gw.rev
		if body == "" {
			delete(mine, p)
		} else {
			mine[p] = body
		}
	}
	remote("prefs.md", "terse\n")
	remote("topics/deploy.md", "")
	posts := gw.posts
	sync()
	if read("prefs.md") != "terse\n" || read("topics/deploy.md") != "<missing>" || gw.posts != posts {
		t.Fatalf("remote changes not pulled: prefs=%q deploy=%q posts=%d->%d",
			read("prefs.md"), read("topics/deploy.md"), posts, gw.posts)
	}

	// Both sides changed one file: merged by line, both lines kept where they clash.
	write("MEMORY.md", "- [Prefs](prefs.md)\n- [Role](role.md)\n- [Deploy](topics/deploy.md)\n- [Notes](notes.md)\n")
	sync()
	remote("MEMORY.md", "- [Prefs](prefs.md) — terse\n- [Role](role.md)\n- [Deploy](topics/deploy.md)\n- [Notes](notes.md)\n- [Pin](pin.md)\n")
	remote("prefs.md", "remote\n")
	write("MEMORY.md", "- [Prefs](prefs.md)\n- [Role](role.md)\n- [Notes](notes.md)\n- [Repo](repo.md)\n")
	write("prefs.md", "local\n")
	sync()
	wantIndex := "- [Prefs](prefs.md) — terse\n- [Role](role.md)\n- [Notes](notes.md)\n- [Pin](pin.md)\n- [Repo](repo.md)\n"
	if mine["MEMORY.md"] != wantIndex || read("MEMORY.md") != wantIndex {
		t.Fatalf("merge: remote=%q local=%q, want %q on both", mine["MEMORY.md"], read("MEMORY.md"), wantIndex)
	}
	if mine["prefs.md"] != "remote\nlocal\n" || read("prefs.md") != "remote\nlocal\n" {
		t.Fatalf("clash: remote=%q local=%q, want both lines", mine["prefs.md"], read("prefs.md"))
	}

	// A local delete of a file another vessel changed since brings it back.
	remote("role.md", "CTO\n")
	sync()
	_ = os.Remove(filepath.Join(cfg.dir, "role.md"))
	remote("role.md", "CEO\n")
	sync()
	if mine["role.md"] != "CEO\n" || read("role.md") != "CEO\n" {
		t.Fatalf("stale delete: remote=%q local=%q", mine["role.md"], read("role.md"))
	}

	// Files the gateway would not take are left alone, never overwritten or deleted.
	big := strings.Repeat("x", usermemory.MaxFileBytes+1)
	write("MEMORY.md", big)
	write("scratch.txt", "keep")
	sync()
	if read("MEMORY.md") != big || read("scratch.txt") != "keep" {
		t.Fatalf("unsyncable local files were touched")
	}
	if mine["MEMORY.md"] == big {
		t.Fatalf("oversized file was pushed")
	}

	// A fork onto someone else's account starts from their memory, not the source's.
	gw.owner = "riley@example.com"
	sync()
	if read("MEMORY.md") != "- riley\n" || read("prefs.md") != "<missing>" {
		t.Fatalf("fork kept the source owner's memory: MEMORY=%q prefs=%q", read("MEMORY.md"), read("prefs.md"))
	}
	if gw.files["riley@example.com"]["prefs.md"] != "" {
		t.Fatalf("source owner's memory leaked into the forker's: %v", gw.files["riley@example.com"])
	}

	// A shared vessel wipes cached personal memory so collaborators cannot read it.
	gw.shared = true
	write("MEMORY.md", "- planted\n")
	sync()
	if read("MEMORY.md") != "<missing>" {
		t.Fatalf("shared vessel kept cached memory: MEMORY=%q", read("MEMORY.md"))
	}
}

func TestSyncMemoryDisabled(t *testing.T) {
	data := t.TempDir()
	cfg := memoryConfig{dir: filepath.Join(data, "memory"), statePath: filepath.Join(data, "s.json")}
	if err := syncMemory(cfg, http.DefaultClient); err != nil {
		t.Fatalf("no gateway wiring: %v", err)
	}
	if _, err := os.Stat(cfg.dir); err == nil {
		t.Fatalf("created a memory dir without a gateway")
	}

	off := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"module_disabled"}`, http.StatusNotFound)
	}))
	t.Cleanup(off.Close)
	cfg.snapshot = snapshotConfig{gatewayURL: off.URL, token: "t", vessel: "v"}
	if err := syncMemory(cfg, off.Client()); err != nil {
		t.Fatalf("memory module off: %v", err)
	}
}
