package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// defaultEnvFile lives on a memory emptyDir, never the PVC, so secrets never persist on disk.
const defaultEnvFile = "/run/poseidon/env"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func envFilePath() string { return getenvDefault("POSEIDON_ENV_FILE", defaultEnvFile) }

// fetchEnv asks the gateway for this vessel owner's resolved secrets and VCS tokens;
// vcs is empty on a deployment without a configured VCS integration.
func fetchEnv(sc snapshotConfig, client *http.Client) (map[string]string, []vcsCreds, error) {
	if sc.gatewayURL == "" || sc.token == "" || sc.vessel == "" {
		return nil, nil, fmt.Errorf("no gateway wiring")
	}
	target := strings.TrimRight(sc.gatewayURL, "/") + "/agent/secrets"
	if os.Getenv("POSEIDON_VCS_FRESH") == "1" {
		target += "?fresh=1"
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sc.token)
	req.Header.Set("X-Poseidon-Vessel", sc.vessel)
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("GET /agent/secrets: %s", resp.Status)
	}
	var out struct {
		Env map[string]string `json:"env"`
		VCS []vcsCreds        `json:"vcs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, nil, fmt.Errorf("decode secrets: %w", err)
	}
	for k, v := range out.Env {
		out.Env[k] = strings.TrimRight(v, " \t\r\n")
	}
	return out.Env, out.VCS, nil
}

// deliveredHeader starts the file's first line: every name this pod has been given, so a later
// rewrite can `unset` the ones since removed, which the agent's own process still carries.
const deliveredHeader = "# delivered: "

// renderEnv is `unset NAME` for each delivered name env no longer has, then one `export NAME='value'`
// line per secret, sorted, safe to source from bash.
func renderEnv(env map[string]string, delivered []string) []byte {
	names := make([]string, 0, len(env))
	for k := range env {
		if envName.MatchString(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	all := append(append([]string{}, delivered...), names...)
	sort.Strings(all)
	all = slices.Compact(all)
	var b strings.Builder
	b.WriteString(deliveredHeader + strings.Join(all, " ") + "\n")
	for _, k := range all {
		if _, ok := env[k]; !ok && envName.MatchString(k) {
			b.WriteString("unset " + k + "\n")
		}
	}
	for _, k := range names {
		b.WriteString("export " + k + "='" + strings.ReplaceAll(env[k], "'", `'\''`) + "'\n")
	}
	return []byte(b.String())
}

// deliveredNames reads the header of the env file at path; none when it is absent or unheaded.
func deliveredNames(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	first, _, _ := strings.Cut(string(b), "\n")
	rest, ok := strings.CutPrefix(first, deliveredHeader)
	if !ok {
		return nil
	}
	return strings.Fields(rest)
}

// writeSecretsFile replaces path atomically with mode 0600, so a pane sourcing it never reads half a file.
func writeSecretsFile(path string, env map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".env-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(renderEnv(env, deliveredNames(path))); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// refreshEnv fetches and writes the env and VCS files, then applies both to this process so
// mcpConfig's `requires` sees user and org secrets. On a fetch error nothing changes.
func refreshEnv(client *http.Client) (int, error) {
	env, vcs, err := fetchEnv(snapshotConfigFromEnv(), client)
	if err != nil {
		return 0, err
	}
	if err := applyVCS(vcs); err != nil {
		return 0, fmt.Errorf("vcs credentials: %w", err)
	}
	path := envFilePath()
	delivered := deliveredNames(path)
	if err := writeSecretsFile(path, env); err != nil {
		return 0, err
	}
	for _, k := range delivered {
		if _, ok := env[k]; !ok {
			_ = os.Unsetenv(k)
		}
	}
	for k, v := range env {
		if envName.MatchString(k) {
			_ = os.Setenv(k, v)
		}
	}
	return len(env), nil
}
