package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/agentconfig"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/packs/packstest"
)

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skill(name string) string {
	return "---\nname: " + name + "\ndescription: Do " + name + ".\n---\n"
}

func loadPacks(t *testing.T, root string) []packs.Pack {
	t.Helper()
	ps, err := packs.LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

type env struct {
	cfg assembleConfig
	ws  string
}

func newEnv(t *testing.T, packsDir string) env {
	t.Helper()
	data := t.TempDir()
	cfg := assembleConfig{dataDir: data, packsDir: packsDir}
	return env{cfg: cfg, ws: filepath.Join(data, "workspace")}
}

func (e env) skills(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.ws, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range entries {
		if !strings.HasPrefix(x.Name(), ".") {
			out = append(out, x.Name())
		}
	}
	return out
}

func (e env) status(t *testing.T) status {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.cfg.dataDir, ".poseidon", "packs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st status
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

var fixtureRoot string

// repoPacks is the shared packs fixture: the repo's platform pack plus a small org pack.
func repoPacks() string { return fixtureRoot }

func TestMain(m *testing.M) {
	// poseidon-event re-executes this binary for its detached half.
	if os.Getenv("POSEIDON_INIT_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "packs-fixture-")
	if err == nil {
		err = packstest.WriteRoot(dir)
	}
	if err != nil {
		panic(err)
	}
	fixtureRoot = dir
	// No test may touch a real pod's VCS env file.
	_ = os.Setenv("POSEIDON_VCS_ENV_FILE", filepath.Join(dir, "vcs.env"))
	// Nor the modules mounted in the pod the tests run in.
	_ = os.Setenv("POSEIDON_MODULES", "")
	_ = os.Setenv("POSEIDON_HARNESS_ROOTS", "")
	_ = os.Setenv("POSEIDON_MODULES_ENV", filepath.Join(dir, "modules.env"))
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// pinned holds each snap's refs, which the gateway keeps on the Vessel CR and never sends the pod.
var pinned = map[*packs.Snapshot][]packs.Ref{}

func snap(names ...string) *packs.Snapshot {
	s := &packs.Snapshot{}
	for _, n := range names {
		pinned[s] = append(pinned[s], packs.Ref{Name: n, Required: strings.HasPrefix(n, "org/")})
	}
	return s
}

// bundleOf is the bundle the gateway serves for s, its packs read from root; it sets s.Bundle, and
// leaves it "" for a snapshot whose required pack root lacks.
func bundleOf(t *testing.T, root string, s *packs.Snapshot) packs.Tree {
	t.Helper()
	tree, err := packs.Bundle(pinned[s], s.Profile, func(r packs.Ref) (packs.Tree, error) {
		dir := filepath.Join(root, packs.RelDir(r.Name))
		if _, err := os.Stat(dir); err != nil {
			return nil, packs.ErrNoRevision
		}
		return packs.ReadTree(dir, packs.MaxPackBytes)
	})
	if errors.Is(err, packs.ErrIncomplete) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	s.Bundle = tree.Hash()
	return tree
}

// bundled serves bundleOf from disk, as the PVC cache would.
func bundled(t *testing.T, root string, s *packs.Snapshot) bundleFetcher {
	t.Helper()
	tree := bundleOf(t, root, s)
	dir := filepath.Join(t.TempDir(), "bundle")
	if tree != nil {
		if err := packs.WriteTree(dir, tree); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = packs.RemoveTree(dir) })
	}
	return func(sha string) (string, error) {
		if tree == nil || sha != tree.Hash() {
			return "", errors.New("no such bundle")
		}
		return dir, nil
	}
}

// Golden: a boot without a snapshot links every skill of every repo pack verbatim, hands every rule
// to the harness under its layer name, and writes no CLAUDE.md.
func TestAssemble_RepoPacksGolden(t *testing.T) {
	e := newEnv(t, repoPacks())
	lay, err := assemble(e.cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ps := packs.Gate(loadPacks(t, repoPacks()), nil)

	want := map[string][]byte{}
	for _, p := range ps {
		for _, s := range p.Skills {
			err := filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(s.Dir, path)
				b, err := os.ReadFile(path)
				want[filepath.Join("skills", s.Name, rel)] = b
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, r := range p.Rules {
			want[filepath.Join("rules", packs.RuleFile(p, r))] = []byte(r.Body)
		}
	}
	got := map[string][]byte{}
	for _, r := range lay.rules {
		got[filepath.Join("rules", r.File)] = []byte(r.Body)
	}
	for _, sub := range []string{"skills"} {
		err := filepath.WalkDir(filepath.Join(e.ws, sub)+"/", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return filepath.WalkDir(path+"/", func(p2 string, d2 fs.DirEntry, err error) error {
					if err != nil || d2.IsDir() {
						return err
					}
					rel, _ := filepath.Rel(e.ws, filepath.Join(path, strings.TrimPrefix(p2, path+"/")))
					b, err := os.ReadFile(p2)
					got[rel] = b
					return err
				})
			}
			if d.IsDir() || strings.HasPrefix(d.Name(), ".poseidon") {
				return nil
			}
			rel, _ := filepath.Rel(e.ws, path)
			b, err := os.ReadFile(path)
			got[rel] = b
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != len(want) {
		t.Errorf("workspace has %d pack files, packs have %d", len(got), len(want))
	}
	for k, w := range want {
		if !bytes.Equal(got[k], w) {
			t.Errorf("%s differs from its pack source", k)
		}
	}
	if fileExists(filepath.Join(e.ws, "CLAUDE.md")) {
		t.Error("assemble wrote a CLAUDE.md; rules reach the harness through the agent config")
	}
	if st := e.status(t); len(st.Packs) != len(ps) {
		t.Errorf("status = %+v, want every pack", st)
	}
}

// An owner gets the platform and org packs: the org's skills and its always-loaded rules.
func TestAssemble_OrgPack(t *testing.T) {
	e := newEnv(t, repoPacks())
	s := snap("org/example")
	lay, err := assemble(e.cfg, s, bundled(t, repoPacks(), s))
	if err != nil {
		t.Fatal(err)
	}
	got := e.skills(t)
	for _, s := range []string{"image-gen", "metrics-report", "open-pull-request", "decompose-feature"} {
		if !slices.Contains(got, s) {
			t.Errorf("owner is missing %s", s)
		}
	}
	rules := ruleBodies(lay)
	for _, name := range []string{"0-platform.md", "1-org-example.md", "1-org-example-example-api.md"} {
		if _, ok := rules[name]; !ok {
			t.Errorf("%s missing", name)
		}
	}
	agents, _ := os.ReadFile(filepath.Join(e.ws, "AGENTS.md"))
	if !strings.Contains(string(agents), "# Example") {
		t.Error("AGENTS.md does not mirror the pinned always-loaded rules")
	}
	if strings.Contains(string(agents), "Comments in example-api") {
		t.Error("AGENTS.md carries a paths:-scoped rule")
	}
}

func TestAssemble_RequiredOrgMissingBlocks(t *testing.T) {
	e := newEnv(t, repoPacks())
	s := snap("org/elsewhere")
	if _, err := assemble(e.cfg, s, bundled(t, repoPacks(), s)); !errors.Is(err, ErrPolicyUnavailable) || s.Bundle != "" {
		t.Fatalf("err = %v, bundle %q; want ErrPolicyUnavailable and no bundle", err, s.Bundle)
	}
	if _, err := os.Stat(filepath.Join(e.ws, "skills")); err == nil {
		t.Error("a blocked assemble must not materialise anything")
	}
}

func TestAssemble_OptionalPackFailsOpen(t *testing.T) {
	e := newEnv(t, repoPacks())
	s := snap("org/example", "user/nonexistent")
	if _, err := assemble(e.cfg, s, bundled(t, repoPacks(), s)); err != nil {
		t.Fatal(err)
	}
	if st := e.status(t); !slices.Equal(st.Skipped, []string{"user/nonexistent"}) {
		t.Errorf("skipped = %v", st.Skipped)
	}
}

func TestAssemble_CollisionsAndShadows(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "orgs", "o", "skills", "open", "SKILL.md"), skill("open"))
	writeFile(t, filepath.Join(root, "users", "u", "skills", "open", "SKILL.md"), skill("open"))
	writeFile(t, filepath.Join(root, "orgs", "o", "skills", "imagegen", "SKILL.md"), skill("imagegen"))
	writeFile(t, filepath.Join(root, "users", "u", "rules", "rules.md"), "mine\n")
	e := newEnv(t, root)
	s := snap("org/o", "user/u")
	lay, err := assemble(e.cfg, s, bundled(t, root, s))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.skills(t); !slices.Equal(got, []string{"imagegen", "open"}) {
		t.Errorf("skills = %v", got)
	}
	if tgt, _ := os.Readlink(filepath.Join(e.ws, "skills", "open")); !strings.Contains(tgt, filepath.Join("users", "u")) {
		t.Errorf("open -> %s; the user's copy should win", tgt)
	}
	if st := e.status(t); len(st.Shadows) != 1 || st.Shadows[0].Winner != "user/u" {
		t.Errorf("shadows = %+v, want the user shadowing the org", st.Shadows)
	}
	if i := slices.IndexFunc(lay.rules, func(r agentconfig.Rule) bool { return r.File == "2-user-u.md" }); i < 0 ||
		lay.rules[i] != (agentconfig.Rule{File: "2-user-u.md", Body: "mine\n", User: true}) {
		t.Errorf("user rule not handed over as a user rule: %+v", lay.rules)
	}
}

// A harness that renders its own context gets no AGENTS.md; every other gets the rules and the skill
// list there. Either way core lays out skills/ only.
func TestMaterialise_PerHarness(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "platform", "skills", "shown", "SKILL.md"), skill("shown"))
	writeFile(t, filepath.Join(root, "platform", "skills", "hidden", "SKILL.md"),
		"---\nname: hidden\ndescription: Do hidden.\nlisted: false\n---\n")
	writeFile(t, filepath.Join(root, "platform", "rules", "rules.md"), "# Platform\n")
	ps := loadPacks(t, root)
	for _, c := range []struct {
		name           string
		rendersContext bool
		existing       string
		want           string // "" = no AGENTS.md
	}{
		{"neutral layout gets the rules", false, "", agentsHeader + "\n\n# Platform\n\n# Skills"},
		{"renders context gets none", true, "", ""},
		{"renders context drops a generated one", true, agentsHeader + "\n\nold", ""},
		{"hand written stays", false, "hand written\n", "hand written\n"},
		{"hand written stays when the harness renders context", true, "hand written\n", "hand written\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := filepath.Join(t.TempDir(), "workspace")
			p := filepath.Join(ws, "AGENTS.md")
			// A chat's workdir holds the copy poseidon-ensure-session.sh made; a refresh treats it as the workspace's.
			chat := filepath.Join(filepath.Dir(ws), "sessions", "c1", "AGENTS.md")
			if c.existing != "" {
				writeFile(t, p, c.existing)
				writeFile(t, chat, c.existing)
			}
			_, lay, err := materialise(ps, ws, c.rendersContext)
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(p)
			if got := string(b); (c.want == "") != errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(got, c.want) {
				t.Errorf("AGENTS.md = %.60q (err %v), want prefix %q", got, err, c.want)
			}
			if cb, cerr := os.ReadFile(chat); c.existing != "" && (string(cb) != string(b) || (cerr == nil) != (err == nil)) {
				t.Errorf("chat AGENTS.md = %.60q (err %v), want the workspace's", cb, cerr)
			}
			if strings.Contains(string(b), "hidden") {
				t.Error("AGENTS.md lists an unlisted skill")
			}
			for path, want := range map[string]bool{
				filepath.Join("skills", "hidden", "SKILL.md"):           true,
				filepath.Join(".claude", "rules", "0-platform.md"):      false,
				filepath.Join(".claude", "skills", "shown", "SKILL.md"): false,
			} {
				if fileExists(filepath.Join(ws, path)) != want {
					t.Errorf("%s exists = %v, want %v", path, !want, want)
				}
			}
			wantSkills := []agentconfig.Skill{{Name: "hidden", Dir: filepath.Join(root, "platform", "skills", "hidden")},
				{Name: "shown", Dir: filepath.Join(root, "platform", "skills", "shown"), Listed: true}}
			if !slices.Equal(lay.skills, wantSkills) {
				t.Errorf("skills = %+v, want %+v", lay.skills, wantSkills)
			}
		})
	}
}

func TestMaterialise_NoPacksLeavesWorkspace(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "workspace")
	writeFile(t, filepath.Join(ws, "skills", "keep", "SKILL.md"), "x")
	if _, _, err := materialise(nil, ws, false); err != nil {
		t.Fatal(err)
	}
	if !fileExists(filepath.Join(ws, "skills", "keep", "SKILL.md")) {
		t.Error("an empty packs dir must not wipe the skills farm")
	}
}

// gateway serves /agent/snapshot and the /agent/packs bundle; down makes it 503 until up is set.
type gateway struct {
	srv    *httptest.Server
	up     bool
	body   string
	bundle []byte
	hits   int
}

func newGateway(t *testing.T, body string) *gateway {
	g := &gateway{body: body}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.hits++
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Poseidon-Vessel") != "v1" {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		switch {
		case !g.up:
			http.Error(w, "down", http.StatusServiceUnavailable)
		case r.URL.Path == "/agent/packs":
			_, _ = w.Write(g.bundle)
		case g.body == "":
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte(g.body))
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// orgGateway serves an org-only snapshot and its bundle.
func orgGateway(t *testing.T) *gateway {
	t.Helper()
	s := snap("org/example")
	arc, err := bundleOf(t, repoPacks(), s).Archive()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(s)
	g := newGateway(t, string(body))
	g.bundle = arc
	return g
}

func setBootEnv(t *testing.T, e env, url string) {
	t.Setenv("DATA_DIR", e.cfg.dataDir)
	t.Setenv("POSEIDON_PACKS_DIR", e.cfg.packsDir)
	t.Setenv("POSEIDON_GATEWAY_URL", url)
	t.Setenv("POSEIDON_AUTH_TOKEN", "tok")
	t.Setenv("POSEIDON_VESSEL_NAME", "v1")
}

// Gateway down on a cold PVC: the agent waits (no workspace) and boots once it recovers.
func TestAssemblePacks_GatewayDownColdPVCWaits(t *testing.T) {
	e := newEnv(t, repoPacks())
	g := orgGateway(t)
	setBootEnv(t, e, g.srv.URL)
	t.Cleanup(func() { _ = packs.RemoveTree(bundleRoot(e.cfg.dataDir)) })

	var slept []time.Duration
	sleep := func(d time.Duration) {
		slept = append(slept, d)
		if fileExists(filepath.Join(e.ws, "AGENTS.md")) {
			t.Fatal("rules materialised while the policy was unavailable")
		}
		if st := e.status(t); st.Waiting == "" {
			t.Error("status does not say the agent is waiting")
		}
		if len(slept) == 3 {
			g.up = true
		}
	}
	if _, _, err := assemblePacks(http.DefaultClient, sleep); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 3 || slept[0] != time.Second || slept[2] != 4*time.Second {
		t.Errorf("backoff = %v", slept)
	}
	if !slices.Contains(e.skills(t), "metrics-report") {
		t.Errorf("after recovery skills = %v, want the org snapshot", e.skills(t))
	}
	if st := e.status(t); st.Waiting != "" {
		t.Errorf("status after recovery = %+v", st)
	}
}

// Gateway down on a warm PVC: the cached snapshot and its bundle boot without waiting, and a boot
// leaves only its own bundle on the PVC.
func TestAssemblePacks_GatewayDownWarmPVCBoots(t *testing.T) {
	e := newEnv(t, repoPacks())
	g := orgGateway(t)
	g.up = true
	setBootEnv(t, e, g.srv.URL)
	t.Cleanup(func() { _ = packs.RemoveTree(bundleRoot(e.cfg.dataDir)) })
	stale := []string{filepath.Join(bundleRoot(e.cfg.dataDir), "old")}
	for _, d := range stale {
		writeFile(t, filepath.Join(d, "x"), "x")
	}
	if _, _, err := assemblePacks(http.DefaultClient, func(time.Duration) { t.Fatal("slept with the gateway up") }); err != nil {
		t.Fatal(err)
	}
	g.up = false
	before := g.hits
	if _, _, err := assemblePacks(http.DefaultClient, func(time.Duration) { t.Fatal("slept with a warm cache") }); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.skills(t), "metrics-report") || g.hits != before+1 {
		t.Errorf("warm boot: skills %v, %d gateway calls; want the cached bundle after one snapshot try", e.skills(t), g.hits-before)
	}
	for _, d := range stale {
		if _, err := os.Stat(d); err == nil {
			t.Errorf("%s survived the boot", d)
		}
	}
}

func TestAssemble_ProfileKeepsItsSkillsAndPlatformRulesOnly(t *testing.T) {
	e := newEnv(t, repoPacks())
	s := snap("org/example")
	s.Profile = &packs.Profile{Name: "triage", Skills: []string{"open-pull-request", "share-files"}}
	lay, err := assemble(e.cfg, s, bundled(t, repoPacks(), s))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.skills(t); !slices.Equal(got, []string{"open-pull-request", "share-files"}) {
		t.Errorf("skills = %v", got)
	}
	if rules := ruleBodies(lay); rules["0-platform.md"] == "" || rules["1-org-example.md"] != "" {
		t.Error("a profiled vessel got rules beyond the platform's")
	}
	if st, _ := os.ReadFile(filepath.Join(e.cfg.dataDir, ".poseidon", "packs.json")); strings.Contains(string(st), `"mcp"`) {
		t.Errorf("a profiled vessel got MCP servers: %s", st)
	}
}

// A profile in a pack keeps the skills it names from platform, org or its pack, and its AGENTS.md
// as a rule.
func TestAssemble_ProfileFromPack(t *testing.T) {
	e := newEnv(t, repoPacks())
	s := snap("org/example")
	s.Profile = &packs.Profile{Name: "growth-research", Pack: "org/example",
		Skills: []string{"metrics-report", "open-pull-request", "share-files"}, MCP: []string{"sentry"}}
	lay, err := assemble(e.cfg, s, bundled(t, repoPacks(), s))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.skills(t); !slices.Equal(got, []string{"metrics-report", "open-pull-request", "share-files"}) {
		t.Errorf("skills = %v", got)
	}
	rules := ruleBodies(lay)
	if b := rules["1-org-example-profile-growth-research.md"]; b != "# Research a person\n" {
		t.Errorf("profile rules = %q", b)
	}
	if _, ok := rules["1-org-example.md"]; ok {
		t.Error("the profile's pack rules were installed besides its AGENTS.md")
	}
	if mcp := e.status(t).MCP; len(mcp) != 1 || mcp[0].ID != "sentry" {
		t.Errorf("mcp = %+v, want the profile's sentry only", mcp)
	}
}

func ruleBodies(lay layout) map[string]string {
	out := map[string]string{}
	for _, r := range lay.rules {
		out[r.File] = r.Body
	}
	return out
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func TestFeatures(t *testing.T) {
	exposed := func(k string) string { return map[string]string{"POSEIDON_EXPOSED_BASE_URL": "https://x"}[k] }
	none := func(string) string { return "" }
	for _, tc := range []struct {
		name   string
		s      *packs.Snapshot
		getenv func(string) string
		want   []string
	}{
		{"no snapshot gates nothing", nil, exposed, nil},
		{"public URLs add exposures", &packs.Snapshot{Features: []string{"dump"}}, exposed, []string{"dump", packs.FeatureExposures}},
		{"no public URLs, no exposures", &packs.Snapshot{Features: []string{}}, none, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := features(tc.s, tc.getenv)
			if (got == nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Errorf("features = %q, want %q", got, tc.want)
			}
		})
	}
}
