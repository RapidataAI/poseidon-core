package main

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWritePinsTouchesOnlyTheirLines(t *testing.T) {
	core, src := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const rest = "# Kept as it is.\nregistry:   x/y   # odd spacing\nsources:\n  - local: .\n    modules: [z]\n"
	for _, tc := range []struct{ name, in, want string }{
		{"commits are added after the versions they pin",
			"core:\n  version: v1.0.0 # the release\n" + rest + "  - git: https://x/y\n    ref: v1.0.0\n    modules: [a, b]\n",
			"core:\n  version: v1.2.0 # the release\n  commit: " + core + "\n" + rest +
				"  - git: https://x/y\n    ref: v2.0.0\n    commit: " + src + "\n    modules: [a, b]\n"},
		{"pins are replaced in place",
			"core:\n  commit: old # c\n  version: v1.0.0\n" + rest + "  - ref: v1.0.0\n    commit: old\n    git: https://x/y\n",
			"core:\n  commit: " + core + " # c\n  version: v1.2.0\n" + rest + "  - ref: v2.0.0\n    commit: " + src + "\n    git: https://x/y\n"},
		{"a quoted version is refused", "core:\n  version: \"v1.0.0\"\n" + rest + "  - ref: v1.0.0\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "poseidon.yaml")
			write(t, f, tc.in)
			err := writePins(f, Config{Core: Core{"v1.2.0", core}, Sources: []Source{{Local: "."}, {Ref: "v2.0.0", Commit: src}}})
			if got, _ := os.ReadFile(f); err == nil && string(got) != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("writePins = %v, wrote:\n%s\nwant:\n%s", err, got, tc.want)
			}
		})
	}
}

// moduleProxy serves core v1.0.0 to v1.3.0, and extras v1.0.0 and v1.1.0, which needs core v1.2.0.
func moduleProxy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	add := func(mod, version, require string) {
		at := filepath.Join(dir, strings.ReplaceAll(strings.ReplaceAll(mod, "RapidataAI", "!rapidata!a!i"), "/", string(filepath.Separator)), "@v")
		gomod := "module " + mod + "\n\ngo 1.24\n" + require
		write(t, filepath.Join(at, version+".info"), fmt.Sprintf(`{"Version":%q}`, version))
		write(t, filepath.Join(at, version+".mod"), gomod)
		f, err := os.Create(filepath.Join(at, version+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		for name, text := range map[string]string{"go.mod": gomod, "x.go": "package x\n"} {
			w, _ := z.Create(mod + "@" + version + "/" + name)
			_, _ = w.Write([]byte(text))
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0"} {
		add(coreModule, v, "")
	}
	add("example.com/extras", "v1.0.0", "\nrequire "+coreModule+" v1.0.0\n")
	add("example.com/extras", "v1.1.0", "\nrequire "+coreModule+" v1.2.0\n")
	return dir
}

func TestMoveVersionsFollowsTheLocalGoMod(t *testing.T) {
	t.Setenv("GOPROXY", "file://"+moduleProxy(t))
	t.Setenv("GONOPROXY", "none")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", filepath.Join(t.TempDir(), "mod"))
	t.Cleanup(func() { _ = exec.Command("go", "clean", "-modcache").Run() }) // the cache is read-only
	const extras = "https://example.com/extras"
	for _, tc := range []struct {
		name         string
		at           [2]string // core and extras before
		core, extras string    // asked for
		want         [2]string
		wantErr      string
	}{
		{"both move", [2]string{"v1.0.0", "v1.0.0"}, "v1.3.0", "v1.1.0", [2]string{"v1.3.0", "v1.1.0"}, ""},
		{"extras pulls core along", [2]string{"v1.0.0", "v1.0.0"}, "", "v1.1.0", [2]string{"v1.2.0", "v1.1.0"}, ""},
		{"nothing asked", [2]string{"v1.0.0", "v1.0.0"}, "", "", [2]string{"v1.0.0", "v1.0.0"}, ""},
		{"extras needs a newer core than asked", [2]string{"v1.0.0", "v1.0.0"}, "v1.1.0", "v1.1.0", [2]string{}, "v1.2.0"},
		{"core below what extras needs", [2]string{"v1.2.0", "v1.1.0"}, "v1.0.0", "", [2]string{}, "example.com/extras"},
		{"not a release", [2]string{"v1.0.0", "v1.0.0"}, "main", "", [2]string{}, "not a release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "x.go"), "package x\n\nimport (\n\t_ \""+coreModule+"\"\n\t_ \"example.com/extras\"\n)\n")
			write(t, filepath.Join(dir, "go.mod"), "module example.com/hub\n\ngo 1.24\n\nrequire (\n\t"+coreModule+" "+tc.at[0]+
				"\n\texample.com/extras "+tc.at[1]+"\n)\n")
			u := updateRequest{core: tc.core, sources: map[string]string{}}
			if tc.extras != "" {
				u.sources[extras] = tc.extras
			}
			c, err := u.moveVersions(Config{Core: Core{Version: tc.at[0]}, Sources: []Source{{Git: extras, Ref: tc.at[1]}, {Local: ".", dir: dir}}})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("moveVersions = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := [2]string{c.Core.Version, c.Sources[0].Ref}; got != tc.want {
				t.Errorf("settled on %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMovePins(t *testing.T) {
	for _, tc := range []struct{ spec, want string }{
		{"npm:@acme/dashboard@1.0.0", "npm:@acme/dashboard@2.0.0"},
		{"npm:@acme/dashboard@^1.0.0", "npm:@acme/dashboard@2.0.0"},
		{"1.0.0", "2.0.0"}, {"=1.0.0", "2.0.0"}, {"= 1.0.0", "2.0.0"}, {"v1.0.0", "2.0.0"}, {"^1.0.0", "^2.0.0"},
		{">=1.0.0", ">=1.0.0"}, {"1.0.0 || 1.1.0", "1.0.0 || 1.1.0"},
	} {
		manifest := func(spec string) string {
			return `{"dependencies": {"@poseidon/dashboard":  "` + spec + `", "other": "1.0.0"}}`
		}
		got, found := movePins(manifest(tc.spec), map[string]string{dashboardPackage: "2.0.0"})
		if got != manifest(tc.want) || found != (tc.spec != tc.want) {
			t.Errorf("movePins(%q) = %s, %v; want %q", tc.spec, got, found, tc.want)
		}
	}
}

// update -bare moves the pins of a build whose versions may not go together, and nothing else.
func TestBareUpdateWritesOnlyPins(t *testing.T) {
	core, dir := t.TempDir(), t.TempDir()
	write(t, filepath.Join(core, "x"), "x")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.email=a@b", "-c", "user.name=a", "commit", "-qm", "x"}} {
		if err := run(core, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	commit, err := headCommit(core)
	if err != nil {
		t.Fatal(err)
	}
	localCore = core
	t.Cleanup(func() { localCore = "" })
	if err := run(dir, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	const goMod = "module example.com/hub\n\ngo 1.24\n\nrequire " + coreModule + " v1.0.0\n"
	file, image := filepath.Join(dir, "poseidon.yaml"), filepath.Join(dir, "Dockerfile")
	write(t, filepath.Join(dir, "go.mod"), goMod)
	write(t, image, "FROM ghcr.io/x/poseidon-os:v1.0.0\n")
	write(t, file, "core:\n  version: v1.0.0\nregistry: example.com/r/p-\ntag: release\nvalues: deploy/v.yaml\nsources:\n  - local: .\n    modules: [x]\n")
	u := updateRequest{file: file, valuesFile: filepath.Join(dir, "deploy", "v.yaml"), core: "v1.3.0", orgImage: image, bare: true}
	if err := u.run(workdir(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	pins, _ := os.ReadFile(file)
	from, _ := os.ReadFile(image)
	mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.Contains(string(pins), "version: v1.3.0\n  commit: "+commit) || !strings.Contains(string(from), ":v1.3.0") ||
		string(mod) != goMod || fileExists(u.valuesFile) {
		t.Errorf("poseidon.yaml:\n%s\nDockerfile: %s\ngo.mod:\n%s", pins, from, mod)
	}
}

func TestAFailedUpdateRestoresItsFiles(t *testing.T) {
	dir := t.TempDir()
	kept, made := filepath.Join(dir, "go.mod"), filepath.Join(dir, "go.sum")
	write(t, kept, "before")
	restore, err := snapshotFiles(kept, made)
	if err != nil {
		t.Fatal(err)
	}
	write(t, kept, "after")
	write(t, made, "new")
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(kept); string(raw) != "before" || fileExists(made) {
		t.Errorf("go.mod holds %q and go.sum exists: %v", raw, fileExists(made))
	}
	if _, err := snapshotFiles(dir); err == nil {
		t.Error("an unreadable file counted as absent, so a failure would delete it")
	}
}

// The probe is the one step of update that runs a module's code: it finds no token, git config or .npmrc.
func TestTheProbeSeesNoCredential(t *testing.T) {
	home, gen := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, ".npmrc"), "//registry/:_authToken=secret")
	write(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = secret\n")
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"HOME": home, "GOCACHE": strings.TrimSpace(string(cache)), envGitToken: "secret",
		"NODE_AUTH_TOKEN": "secret", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "secret"} {
		t.Setenv(k, v)
	}
	write(t, filepath.Join(gen, "go.mod"), "module x\n\ngo 1.24\n")
	write(t, filepath.Join(gen, "probe", "main.go"), `package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	home, _ := os.UserHomeDir()
	files, _ := os.ReadDir(home)
	name, _ := exec.Command("git", "config", "user.name").Output()
	fmt.Println(os.Environ(), files, string(name))
}
`)
	out, err := runProbe(gen)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); strings.Contains(s, "secret") || strings.Contains(s, ".npmrc") {
		t.Errorf("the probe sees a credential:\n%s", s)
	}
}
