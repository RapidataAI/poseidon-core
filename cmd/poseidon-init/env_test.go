package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestRefreshEnvWritesSourceableFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/secrets" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"env":{"MONGO_URL":"mongodb://u:p@h/db?a=1&b='2'","MULTI":"line1\nline2","PASTED":"key-1234\r\n","bad name":"x"}}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "run", "env")
	t.Setenv("POSEIDON_GATEWAY_URL", srv.URL)
	t.Setenv("POSEIDON_AUTH_TOKEN", "tok")
	t.Setenv("POSEIDON_VESSEL_NAME", "ves")
	t.Setenv("POSEIDON_ENV_FILE", path)
	t.Setenv("MONGO_URL", "")
	t.Setenv("MULTI", "")
	t.Setenv("PASTED", "")

	n, err := refreshEnv(srv.Client())
	if err != nil || n != 4 {
		t.Fatalf("refreshEnv = %d, %v", n, err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode = %v, %v", fi, err)
	}
	out, err := exec.Command("bash", "-c", `. "$1" && printf '%s|%s|%s' "$MONGO_URL" "$MULTI" "$PASTED"`, "_", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "mongodb://u:p@h/db?a=1&b='2'|line1\nline2|key-1234"; string(out) != want {
		t.Errorf("sourced = %q, want %q", out, want)
	}
}

func TestRefreshEnvKeepsFileOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(path, []byte("export KEEP='1'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSEIDON_GATEWAY_URL", srv.URL)
	t.Setenv("POSEIDON_AUTH_TOKEN", "tok")
	t.Setenv("POSEIDON_VESSEL_NAME", "ves")
	t.Setenv("POSEIDON_ENV_FILE", path)
	if _, err := refreshEnv(srv.Client()); err == nil {
		t.Fatal("want an error from a 502")
	}
	if b, _ := os.ReadFile(path); string(b) != "export KEEP='1'\n" {
		t.Errorf("file changed on error: %q", b)
	}
}

// The agent process keeps every var it was launched with, so a removed secret must be unset by the
// file itself, or every shell it spawns inherits the old value until the pane respawns.
func TestRemovedSecretIsUnsetInTheNextShell(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env")
	source := func(inherited ...string) string {
		cmd := exec.Command("bash", "-c", `. "$1" && printf '%s|%s' "${VERIFY:-gone}" "${KEEP:-gone}"`, "_", path)
		cmd.Env = append(os.Environ(), inherited...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if err := writeSecretsFile(path, map[string]string{"VERIFY": "v1", "KEEP": "k"}); err != nil {
		t.Fatal(err)
	}
	if got := source(); got != "v1|k" {
		t.Fatalf("after set: %q", got)
	}
	if err := writeSecretsFile(path, map[string]string{"KEEP": "k"}); err != nil {
		t.Fatal(err)
	}
	if got := source("VERIFY=v1"); got != "gone|k" {
		t.Errorf("after rm, with the stale value inherited: %q, want gone|k", got)
	}
	if err := writeSecretsFile(path, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if got := source("VERIFY=v1", "KEEP=k"); got != "gone|gone" {
		t.Errorf("a later rewrite must keep unsetting earlier removals: %q", got)
	}
	if err := writeSecretsFile(path, map[string]string{"VERIFY": "v2"}); err != nil {
		t.Fatal(err)
	}
	if got := source("VERIFY=v1"); got != "v2|gone" {
		t.Errorf("re-added: %q, want v2|gone", got)
	}
}

// A server's `requires` is met by a user or org secret, which only the env file carries.
func TestRefreshEnvFeedsMCPRequires(t *testing.T) {
	env := `{"env":{"ACME_DOCS_API_KEY":"phk"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(env))
	}))
	defer srv.Close()
	dataDir := t.TempDir()
	pinServers(t, dataDir)
	rendered := captureMCP(t)
	withEnv(t, map[string]string{
		"DATA_DIR": dataDir, "HOME": t.TempDir(),
		"POSEIDON_ENV_FILE": filepath.Join(t.TempDir(), "env"), "POSEIDON_GATEWAY_URL": srv.URL,
		"POSEIDON_AUTH_TOKEN": "tok", "POSEIDON_VESSEL_NAME": "ves",
		"ACME_DOCS_API_KEY": "",
	})
	has := func() bool {
		t.Helper()
		if _, err := refreshEnv(srv.Client()); err != nil {
			t.Fatal(err)
		}
		if _, err := mcpConfig(); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(serverIDs(t, rendered), "acme-docs")
	}
	if !has() {
		t.Errorf("acme-docs left out with ACME_DOCS_API_KEY set on a secrets layer: %v", serverIDs(t, rendered))
	}
	env = `{"env":{}}`
	if has() {
		t.Errorf("acme-docs still wired after its secret was removed: %v", serverIDs(t, rendered))
	}
}
