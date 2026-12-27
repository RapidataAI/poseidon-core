package harness

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// poseidon-env.sh loads the image layers in order (platform, modules, org.env last) once per process tree and
// reloads rotated secrets into every shell, but a value the caller set itself wins.
func TestEnvScriptKeepsCallerValuesAndReloadsRotatedOnes(t *testing.T) {
	script, err := filepath.Abs("../../vessel/poseidon-env.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, steps, want string
	}{
		{"first load takes the file", `. "$S"; echo "$X"`, "v1"},
		{"a name never loaded takes the file", `X=mine; export X; . "$S"; echo "$X"`, "v1"},
		{"a caller's prefix wins", `. "$S"; X=mine $SH -c '. "$S"; echo "$X"'`, "mine"},
		{"a caller's value survives a nested shell", `. "$S"; X=mine $SH -c '. "$S"; $SH -c ". \"\$S\"; echo \"\$X\""'`, "mine"},
		{"a rotated value reaches the next shell", `. "$S"; rotate; $SH -c '. "$S"; echo "$X"'`, "v2"},
		{"a rotated github token reaches the next shell", `. "$S"; rotate; $SH -c '. "$S"; echo "$GH_TOKEN"'`, "g2"},
		{"layers in order", `. "$S"; echo "$L $M $O"`, "platform module org"},
		{"module bins follow the platform's", `rm "$ORG"; . "$S"; echo "$PATH"`, "/p/bin:/m/bin:/usr/bin"},
		{"org.env overrides a module's PATH", `. "$S"; echo "$PATH"`, "/org/bin:/p/bin:/m/bin:/usr/bin"},
		{"a login shell's layers never outrank a secret", `. "$S"; POSEIDON_ENV_LAYERS=; . "$S"; echo "$Y"`, "secret"},
		{"a caller's PATH survives a nested shell", `. "$S"; PATH=/mine:$PATH $SH -c '. "$S"; echo "${PATH%%:*}"'`, "/mine"},
	} {
		for _, sh := range []string{"bash", "dash"} {
			shPath, err := exec.LookPath(sh)
			if err != nil {
				continue
			}
			t.Run(c.name+"/"+sh, func(t *testing.T) {
				dir := t.TempDir()
				env, vcs := filepath.Join(dir, "env"), filepath.Join(dir, "vcs.env")
				write := func(p, s string) {
					if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				write(env, "# delivered: X\nexport X='v1'\nexport Y='secret'\n")
				bin, mods, org := filepath.Join(dir, "bin"), filepath.Join(dir, "modules.env"), filepath.Join(dir, "org.env")
				if err := errors.Join(os.MkdirAll(bin, 0o755), os.MkdirAll(filepath.Join(dir, "share"), 0o755)); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(dir, "share", "platform.env"), "L=platform\nM=platform\nO=platform\n")
				write(mods, "export PATH='/p/bin:/m/bin:/usr/bin'\nexport M='module'\n")
				write(org, "O=org\nY=org\nPATH=/org/bin:$PATH\n")
				write(vcs, "export GH_TOKEN='g1'\nunset POSEIDON_VCS_HOST_GITHUB_COM_ERROR\n")
				rotate := "rotate() { printf \"export X='v2'\\n\" >\"$POSEIDON_ENV_FILE\"; printf \"export GH_TOKEN='g2'\\n\" >\"$POSEIDON_VCS_ENV_FILE\"; }; "
				cmd := exec.Command(shPath, "-c", rotate+c.steps)
				cmd.Env = []string{"S=" + script, "SH=" + shPath, "PATH=/usr/bin:/bin", "ORG=" + org,
					"POSEIDON_ENV_FILE=" + env, "POSEIDON_VCS_ENV_FILE=" + vcs,
					"POSEIDON_BIN=" + bin, "POSEIDON_MODULES_ENV=" + mods, "POSEIDON_ORG_ENV_FILE=" + org}
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				if got := strings.TrimSpace(string(out)); got != c.want {
					t.Fatalf("got %q, want %q", got, c.want)
				}
			})
		}
	}
}
