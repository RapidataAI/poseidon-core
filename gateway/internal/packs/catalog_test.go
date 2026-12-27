package packs

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func catalogFixture(t *testing.T) *Catalog {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{
		"platform/skills/plat", "orgs/example/skills/open", "orgs/example/skills/metrics", "orgs/other/skills/x",
		"teams/growth/skills/gone", "users/riley/skills/open", "users/ani/skills/imagegen", "orgs/example/skills/watcher",
	} {
		p := filepath.Join(root, d, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		fm := "name: " + filepath.Base(d) + "\ndescription: d\n"
		if filepath.Base(d) == "watcher" {
			fm += "listed: false\n"
		}
		if err := os.WriteFile(p, []byte("---\n"+fm+"---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return LoadCatalog(root)
}

func TestCatalogEntries(t *testing.T) {
	c := catalogFixture(t)
	got := c.Entries("example", "user/riley")
	byName := map[string]Entry{}
	var order []string
	for _, e := range got {
		byName[e.Name] = e
		order = append(order, e.Name)
	}
	if want := "platform org/example user/riley"; strings.Join(order, " ") != want {
		t.Fatalf("entries = %q, want %q (precedence order, own user pack last; no other org or user)", order, want)
	}
	if e := byName["platform"]; !e.Required || !e.On || !e.ReadOnly {
		t.Errorf("platform entry = %+v", e)
	}
	if e := byName["org/example"]; !e.Required || !e.On || e.ReadOnly || len(e.Skills) != 3 ||
		e.Skills[0].Name != "metrics" || e.Skills[0].Description != "d" || e.Skills[0].Path != "skills/metrics/SKILL.md" {
		t.Errorf("org entry = %+v", e)
	}
	if e := byName["user/riley"]; !e.On || e.ReadOnly || len(e.Skills) != 1 {
		t.Errorf("own user entry = %+v", e)
	}
	if got := c.Entries("example", "user/bob"); !slices.ContainsFunc(got, func(e Entry) bool {
		return e.Name == "user/bob" && e.On && len(e.Skills) == 0
	}) || slices.ContainsFunc(got, func(e Entry) bool { return e.Name == "user/riley" }) {
		t.Errorf("a caller with no user pack yet still gets an empty one of their own, and never another's: %+v", got)
	}
	var nilCat *Catalog
	if got := nilCat.Entries("example", ""); got == nil || len(got) != 0 {
		t.Error("a nil catalog lists nothing, as an empty array")
	}
}

func TestCatalogEntriesShadows(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{
		"platform/skills/plat", "orgs/example/skills/open", "orgs/example/skills/plat", "users/riley/skills/open",
	} {
		p := filepath.Join(root, d, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("---\nname: "+filepath.Base(d)+"\ndescription: d\n---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skill := func(es []Entry, pack, name string) SkillInfo {
		for _, e := range es {
			for _, s := range e.Skills {
				if e.Name == pack && s.Name == name {
					return s
				}
			}
		}
		t.Fatalf("%s has no %s", pack, name)
		return SkillInfo{}
	}
	es := LoadCatalog(root).Entries("example", "user/riley")
	if s := skill(es, "org/example", "open"); s.OverriddenBy != "user/riley" {
		t.Errorf("org open = %+v, want replaced by the personal copy", s)
	}
	if s := skill(es, "user/riley", "open"); s.Overrides != "org/example" {
		t.Errorf("personal open = %+v", s)
	}
	if s := skill(es, "org/example", "plat"); s.IgnoredFor != "platform" {
		t.Errorf("org copy of a platform skill = %+v, want ignored", s)
	}
}

func TestCatalogHeader(t *testing.T) {
	c := catalogFixture(t)
	if unpinned := c.HeaderFor(context.Background(), nil, nil); len(unpinned.Packs) != 0 {
		t.Errorf("unpinned header = %+v, want no pinned packs", unpinned)
	}
	h := c.HeaderFor(context.Background(), nil, &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{
		{Name: "org/example"}, {Name: "user/riley"},
	}})
	if len(h.Packs) != 2 {
		t.Errorf("header = %+v", h)
	}
	if len(h.Shadows) != 1 || h.Shadows[0].Skill != "open" || h.Shadows[0].Winner != "user/riley" {
		t.Errorf("shadows = %+v, want the user's open over the org's", h.Shadows)
	}
	var names []string
	for _, s := range h.Skills {
		names = append(names, s.Name)
	}
	if want := "metrics open plat"; strings.Join(names, " ") != want {
		t.Errorf("skills = %q, want %q: listed ones of the pinned packs, sorted", names, want)
	}
	profiled := c.HeaderFor(context.Background(), nil, &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{
		{Name: "org/example"}}, Profile: &poseidonv1alpha1.SnapshotProfile{Name: "p", Skills: []string{"open"}}})
	if len(profiled.Skills) != 0 {
		t.Errorf("profiled skills = %+v, want none", profiled.Skills)
	}
}

func TestDecodeSettings(t *testing.T) {
	if st, err := DecodeSettings([]byte(`{"outputStyle":"concise","notifyTerminal":true}`)); err != nil || st.OutputStyle != "concise" || !st.NotifyTerminal {
		t.Errorf("valid = %+v, %v", st, err)
	}
	if st, err := DecodeSettings([]byte(`{"disableAutoCompact":true,"autoCompactWindow":500000,"progressUpdates":true}`)); err != nil || !st.DisableAutoCompact ||
		st.AutoCompactWindow != 500_000 || !st.ProgressUpdates {
		t.Errorf("compaction = %+v, %v", st, err)
	}
	for _, bad := range []string{`{"model":"opus"}`, `{"outputStyle":"../etc"}`, `{"outputStyle":"Pirate"}`, `[1]`, `{"autoCompactWindow":50000}`, `{"autoCompactWindow":2000000}`} {
		if _, err := DecodeSettings([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if st, err := DecodeSettings(nil); err != nil || st != (Settings{}) {
		t.Errorf("empty = %+v, %v", st, err)
	}
}

func TestUserPack(t *testing.T) {
	const riley, ani = "5f0c2b8e-1d34-4a7e-9b2a-6c1e0f3d8a11", "7a2d4e6f-8b1c-4d3e-a5f7-9c0b2d4e6f81"
	for id, want := range map[string]string{
		riley: "user/" + riley, " 5F0C2B8E-1D34-4A7E-9B2A-6C1E0F3D8A11 ": "user/" + riley,
		"riley@example.com": "", "": "",
	} {
		if got := UserPack(id); got != want {
			t.Errorf("UserPack(%q) = %q, want %q", id, got, want)
		}
	}
	if !CanRead(riley, "user/"+riley) || CanRead(ani, "user/"+riley) || CanRead(ani, "memory/"+riley) ||
		!CanRead(ani, "org/example") || CanRead("", "org/example") {
		t.Error("a user or memory pack is readable by its owner alone; every other pack by anyone signed in")
	}
}

func TestSnapshotForSettings(t *testing.T) {
	if s := snapshotFor("example", Settings{}); s.Settings != nil {
		t.Error("a user with no settings pins none (both off)")
	}
	s := snapshotFor("example", Settings{OutputStyle: "concise"})
	if s.Settings == nil || s.Settings.OutputStyle != "concise" || s.Settings.NotifyTerminal {
		t.Errorf("settings = %+v", s.Settings)
	}
}

func TestCatalogFile(t *testing.T) {
	c := catalogFixture(t)
	for _, ok := range []struct{ pack, rel string }{
		{"org/example", "skills/metrics/SKILL.md"}, {"platform", "skills/plat/SKILL.md"}, {"user/riley", "skills/open/SKILL.md"},
	} {
		if b, err := c.File(ok.pack, ok.rel); err != nil || len(b) == 0 {
			t.Fatalf("File(%s, %s) = %q, %v", ok.pack, ok.rel, b, err)
		}
	}
	for _, tc := range []struct{ pack, rel string }{
		{"org/example", "../../users/ani/skills/imagegen/SKILL.md"},
		{"org/example", "/../../../etc/passwd"},
		{"org/example", "skills"},
		{"team/growth", "skills/gone/SKILL.md"},
	} {
		if b, err := c.File(tc.pack, tc.rel); err == nil {
			t.Errorf("File(%s, %s) = %q, want ErrNoFile", tc.pack, tc.rel, b)
		}
	}
}

func TestCatalogGatesByFeature(t *testing.T) {
	root := t.TempDir()
	for p, body := range map[string]string{
		"modules/dump/skills/share/SKILL.md":  "---\nname: share\ndescription: d\n---\n",
		"modules/github/skills/ship/SKILL.md": "---\nname: ship\ndescription: d\n---\nship it\n",
		"platform/skills/plat/SKILL.md":       "---\nname: plat\ndescription: d\n---\n",
		"platform/rules/chat.md":              "---\nrequires: [example-chat]\n---\nchat\n",
		"platform/rules/env.md":               "env\n",
		"orgs/example/rules/env.md":           "---\nreplaces: env\n---\nours\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := LoadCatalog(root)
	c.SetFeatures([]string{"github"})
	var platform Entry
	for _, e := range c.Entries("example", "") {
		if e.Name == "platform" {
			platform = e
		}
	}
	var names []string
	for _, s := range platform.Skills {
		names = append(names, s.Name)
	}
	for _, r := range platform.Rules {
		names = append(names, r.Name+"|"+r.ReplacedBy)
	}
	slices.Sort(names)
	if want := []string{"env|org/example", "plat", "ship"}; !slices.Equal(names, want) {
		t.Errorf("platform lists %q, want %q: a file whose module is off is not there at all", names, want)
	}
	for _, rel := range []string{"skills/share/SKILL.md", "rules/chat.md"} {
		if _, err := c.File("platform", rel); err != ErrNoFile {
			t.Errorf("File(%s) = %v, want ErrNoFile", rel, err)
		}
	}
	if b, err := c.File("platform", "skills/ship/SKILL.md"); err != nil || !strings.Contains(string(b), "ship it") {
		t.Errorf("File(skills/ship/SKILL.md) = %q, %v: an enabled module's skill is read from its own pack", b, err)
	}
	if tree, ok := c.ImageTree("platform"); !ok || tree["skills/share/SKILL.md"] == nil {
		t.Error("ImageTree(platform) lacks a disabled module's skill: profile lint must still find it")
	}
	h := c.HeaderFor(context.Background(), nil, &poseidonv1alpha1.Snapshot{})
	var slash []string
	for _, s := range h.Skills {
		slash = append(slash, s.Name)
	}
	if want := []string{"plat", "ship"}; !slices.Equal(slash, want) {
		t.Errorf("slash skills = %q, want %q: a skill whose module is off is never offered", slash, want)
	}
}
