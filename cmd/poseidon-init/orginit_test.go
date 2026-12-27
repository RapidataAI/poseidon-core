package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The entrypoint's org boot hook runs each executable init.d script in order, keeps going past a failure,
// and leaves the session with what the scripts exported; without the dir it does nothing.
func TestRunOrgInit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scripts map[string]string // name -> body; a "-" prefix leaves it non-executable
		want    string
	}{
		{"no init.d", nil, "A= B= ORDER= LEAK=keep"},
		{"exports in order, past a failure", map[string]string{
			"10-a.sh":  `echo "export A=1 ORDER=\"\${ORDER:-}a\"" >>"$POSEIDON_ORG_ENV"`,
			"20-b.sh":  `echo "export B='two words' ORDER=\"$ORDER\"b"  >>"$POSEIDON_ORG_ENV"; echo unset LEAK >>"$POSEIDON_ORG_ENV"; exit 3`,
			"25-c.sh":  `echo "export ORDER=\"$ORDER\"c" >>"$POSEIDON_ORG_ENV"`,
			"-30-d.sh": `echo "export A=skipped" >>"$POSEIDON_ORG_ENV"`,
			"40-e.txt": `echo "export A=skipped" >>"$POSEIDON_ORG_ENV"`,
		}, "A=1 B=two words ORDER=abc LEAK="},
	} {
		dir := filepath.Join(t.TempDir(), "init.d")
		if tc.scripts != nil {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for name, body := range tc.scripts {
			mode := os.FileMode(0o755)
			if strings.HasPrefix(name, "-") {
				name, mode = name[1:], 0o644
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), mode); err != nil {
				t.Fatal(err)
			}
		}
		script := `set -euo pipefail; . ../../vessel/poseidon-org-init.sh; run_org_init "$1"; ` +
			`echo "A=${A-} B=${B-} ORDER=${ORDER-} LEAK=${LEAK-} ENVFILE=${POSEIDON_ORG_ENV-}"`
		cmd := exec.Command("bash", "-c", script, "bash", dir)
		cmd.Env = append(os.Environ(), "LEAK=keep", "A=", "B=", "ORDER=")
		out, err := cmd.Output()
		if got, want := strings.TrimSpace(string(out)), tc.want+" ENVFILE="; err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, want)
		}
	}
}
