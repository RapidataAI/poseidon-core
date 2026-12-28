package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidVCSNamespace(t *testing.T) {
	for _, tc := range []struct {
		ns   string
		want bool
	}{
		{"acme", true},
		{"acme-org", true},
		{"acme.io/platform/api", true},
		{"group/sub_group/team-1", true},
		{"", false},
		{".", false},
		{"..", false},
		{"acme/..", false},
		{"../evil", false},
		{"acme/./sub", false},
		{"/acme", false},
		{"acme/", false},
		{"acme//sub", false},
		{"bad owner", false},
		{"acme;rm", false},
	} {
		if got := validVCSNamespace(tc.ns); got != tc.want {
			t.Errorf("validVCSNamespace(%q) = %v, want %v", tc.ns, got, tc.want)
		}
	}
}

func cleanVCSEnv(t *testing.T) {
	t.Helper()
	saved := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "POSEIDON_VCS_") {
			saved[k] = v
		}
	}
	t.Cleanup(func() {
		for _, kv := range os.Environ() {
			k, _, ok := strings.Cut(kv, "=")
			if ok && strings.HasPrefix(k, "POSEIDON_VCS_") {
				if v, had := saved[k]; had {
					_ = os.Setenv(k, v)
				} else {
					_ = os.Unsetenv(k)
				}
			}
		}
	})
}

func TestApplyVCS(t *testing.T) {
	exp1 := time.Unix(1900000000, 0).UTC().Format(time.RFC3339)
	exp2 := time.Unix(1900003600, 0).UTC().Format(time.RFC3339)
	cases := []struct {
		name      string
		entries   []vcsCreds
		inherited []string
		script    string
		want      string
		wantRepos string
	}{
		{
			name: "github enterprise sets host vars and GH_HOST",
			entries: []vcsCreds{{
				Provider:  "github",
				Host:      "github.corp.internal",
				Username:  "x-access-token",
				Primary:   "ghs_ent",
				Tokens:    map[string]string{"corp": "ghs_ent", "corp/../bad": "x"},
				ExpiresAt: exp1,
				Env:       map[string]string{"GH_HOST": "github.corp.internal", "bad-key": "drop"},
			}},
			script: `printf '%s|%s|%s|%s|%s|%s' "${POSEIDON_VCS_HOSTS:--}" "${POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_USERNAME:--}" ` +
				`"${POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_TOKENS:--}" "${GH_HOST:--}" "${GITHUB_TOKEN:--}" "${POSEIDON_VCS_TOKEN_EXPIRES:--}"`,
			want: "github.corp.internal|x-access-token|corp=ghs_ent|github.corp.internal|ghs_ent|1900000000",
		},
		{
			name: "gitlab subgroups and provider env",
			entries: []vcsCreds{{
				Provider:  "gitlab",
				Host:      "gitlab.example.com",
				Username:  "oauth2",
				Primary:   "glpat_root",
				Tokens:    map[string]string{"acme": "glpat_root", "acme/platform": "glpat_plat", "acme/..": "drop", ".": "drop"},
				ExpiresAt: exp2,
				Env: map[string]string{
					"GITLAB_TOKEN":               "glpat_root",
					"GITLAB_HOST":                "gitlab.example.com",
					"lowercase":                  "drop",
					"POSEIDON_VCS_HOST_SPOOF":    "drop",
					"POSEIDON_VCS_TOKEN_EXPIRES": "drop",
				},
			}},
			script: `printf '%s|%s|%s|%s|%s|%s' "${POSEIDON_VCS_HOSTS:--}" "${POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_USERNAME:--}" ` +
				`"${POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_TOKENS:--}" "${GITLAB_TOKEN:--}" "${GITLAB_HOST:--}" "${POSEIDON_VCS_HOST_SPOOF:--}"`,
			want: "gitlab.example.com|oauth2|acme=glpat_root acme/platform=glpat_plat|glpat_root|gitlab.example.com|-",
		},
		{
			name: "multi-host keeps earliest expiry",
			entries: []vcsCreds{
				{Provider: "gitlab", Host: "gitlab.example.com", Username: "oauth2", Primary: "glpat_1", ExpiresAt: exp2,
					Author: vcsAuthor{Name: "GitLab Bot", Email: "bot@gitlab.example.com"}},
				{Provider: "github", Host: "github.com", Primary: "ghs_1", Tokens: map[string]string{"org": "ghs_1"}, ExpiresAt: exp1,
					Author: vcsAuthor{Name: "GH Bot", Email: "bot@github.com"}, Repos: []string{"org/a", "other/*", "../x"}},
			},
			script: `printf '%s|%s|%s|%s' "${POSEIDON_VCS_HOSTS:--}" "${POSEIDON_VCS_TOKEN_EXPIRES:--}" ` +
				`"${POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY:--}" "${GITHUB_TOKEN:--}"`,
			want:      "gitlab.example.com github.com|1900000000|glpat_1|ghs_1",
			wantRepos: "github.com/org/a\ngithub.com/other/*\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleanVCSEnv(t)
			dir := t.TempDir()
			vcsPath := filepath.Join(dir, "vcs.env")
			withEnv(t, map[string]string{
				"POSEIDON_VCS_ENV_FILE": vcsPath, "HOME": dir,
				"GITHUB_TOKEN": "", "GH_TOKEN": "", "GH_HOST": "", "GITLAB_TOKEN": "", "GITLAB_HOST": "",
			})
			if err := applyVCS(tc.entries); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(vcsPath)
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("vcs.env stat = %v, %v", fi, err)
			}
			cmd := exec.Command("bash", "-c", `. "$1"; `+tc.script, "_", vcsPath)
			cmd.Env = append(os.Environ(), tc.inherited...)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("sourced = %q, want %q", out, tc.want)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "vcs.repos")); string(b) != tc.wantRepos {
				t.Errorf("vcs.repos = %q, want %q", b, tc.wantRepos)
			}
		})
	}
}

func TestApplyVCSUnsetsStaleProviderEnvOnRewrite(t *testing.T) {
	cleanVCSEnv(t)
	dir := t.TempDir()
	vcsPath := filepath.Join(dir, "vcs.env")
	withEnv(t, map[string]string{
		"POSEIDON_VCS_ENV_FILE": vcsPath, "HOME": dir, "GITLAB_TOKEN": "",
	})
	if err := applyVCS([]vcsCreds{{
		Provider: "gitlab", Host: "gitlab.example.com", Username: "oauth2", Primary: "glpat_1",
		Env: map[string]string{"GITLAB_TOKEN": "glpat_1"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := applyVCS([]vcsCreds{{
		Provider: "gitlab", Host: "gitlab.example.com", Error: "disconnected",
	}}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `. "$1"; printf '%s|%s|%s' "${GITLAB_TOKEN:-gone}" "${POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY:-gone}" "${POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_ERROR:-gone}"`, "_", vcsPath)
	cmd.Env = append(os.Environ(), "GITLAB_TOKEN=glpat_1", "POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY=glpat_1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "gone|gone|disconnected"; string(out) != want {
		t.Errorf("after rewrite = %q, want %q", out, want)
	}
	if got := os.Getenv("GITLAB_TOKEN"); got != "" {
		t.Errorf("process GITLAB_TOKEN = %q, want empty", got)
	}
}

func TestRefreshEnvVCSArrayAndFreshParam(t *testing.T) {
	cleanVCSEnv(t)
	var sawFresh bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawFresh = r.URL.Query().Get("fresh") == "1"
		_, _ = w.Write([]byte(`{"env":{},"vcs":[{"provider":"gitlab","host":"gitlab.example.com","username":"oauth2",` +
			`"primary":"glpat_a","tokens":{"acme":"glpat_a","acme/platform":"glpat_b"},` +
			`"expiresAt":"2030-01-01T00:00:00Z","author":{"name":"Poseidon Bot","email":"bot@acme.test"},` +
			`"env":{"GITLAB_TOKEN":"glpat_a"}}]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	vcsPath := filepath.Join(dir, "vcs.env")
	withEnv(t, map[string]string{
		"POSEIDON_GATEWAY_URL": srv.URL, "POSEIDON_AUTH_TOKEN": "tok", "POSEIDON_VESSEL_NAME": "ves",
		"POSEIDON_ENV_FILE": filepath.Join(dir, "env"), "POSEIDON_VCS_ENV_FILE": vcsPath,
		"POSEIDON_VCS_FRESH": "1", "HOME": dir,
	})
	if _, err := refreshEnv(srv.Client()); err != nil {
		t.Fatal(err)
	}
	if !sawFresh {
		t.Error("expected ?fresh=1 when POSEIDON_VCS_FRESH=1")
	}
	b, err := os.ReadFile(vcsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"export POSEIDON_VCS_HOSTS='gitlab.example.com'",
		"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_USERNAME='oauth2'",
		"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_TOKENS='acme=glpat_a acme/platform=glpat_b'",
		"export GITLAB_TOKEN='glpat_a'",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("vcs.env lacks %q:\n%s", want, b)
		}
	}
	if out, _ := exec.Command("git", "config", "--global", "user.name").Output(); strings.TrimSpace(string(out)) != "Poseidon Bot" {
		t.Errorf("git user.name = %q", out)
	}
}

func TestGitCredentialHelperMultiHostAndSubgroups(t *testing.T) {
	soon := time.Now().Add(2 * time.Minute).Unix()
	later := time.Now().Add(50 * time.Minute).Unix()
	cases := []struct {
		name, op, input, file, renewed string
		repos                          string
		want, wantErr                  string
		wantRenewals                   int
	}{
		{
			name:  "gitlab subgroup picks longest prefix over parent and ignores partial segment",
			op:    "get",
			input: "protocol=https\nhost=gitlab.example.com\npath=acme/platform/api.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='gitlab.example.com'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_USERNAME='oauth2'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='tok_primary'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_TOKENS='acme=tok_a acme/plat=tok_b acme/platform=tok_c'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_EXPIRES='%d'\n", later),
			want: "username=oauth2\npassword=tok_c\n",
		},
		{
			name:  "gitlab parent group matches when subgroup has no specific token",
			op:    "get",
			input: "protocol=https\nhost=gitlab.example.com\npath=acme/other/repo.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='gitlab.example.com'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_USERNAME='oauth2'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='tok_primary'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_TOKENS='acme=tok_a acme/platform=tok_c'\n"+
				"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_EXPIRES='%d'\n", later),
			want: "username=oauth2\npassword=tok_a\n",
		},
		{
			name:  "ghes host renews near expiry",
			op:    "get",
			input: "protocol=https\nhost=github.corp.internal\npath=corp/service.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.corp.internal'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_PRIMARY='ghs_old'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_EXPIRES='%d'\n", soon),
			renewed: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.corp.internal'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_PRIMARY='ghs_new'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_CORP_INTERNAL_EXPIRES='%d'\n", later),
			want:         "username=x-access-token\npassword=ghs_new\n",
			wantRenewals: 1,
		},
		{
			name:  "a repo outside the listed ones re-mints fresh once; listed, wildcard and unlisted hosts do not",
			op:    "get",
			input: "protocol=https\nhost=github.com\npath=org/new.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com'\nexport POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY='ghs_o'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='org=ghs_o'\nexport POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES='%d'\n", later),
			renewed: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com'\nexport POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY='ghs_n'\n"+
				"export POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='org=ghs_n'\nexport POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES='%d'\n", later),
			repos:        "github.com/org/old\ngithub.com/team/*\n",
			want:         "username=x-access-token\npassword=ghs_n\n",
			wantRenewals: 1,
		},
		{
			name:  "unconfigured host returns empty",
			op:    "get",
			input: "protocol=https\nhost=bitbucket.org\npath=team/repo.git\n",
			file:  "export POSEIDON_VCS_HOSTS='github.com gitlab.example.com'\n",
		},
		{
			name:  "non-https protocol returns empty without renewing",
			op:    "get",
			input: "protocol=http\nhost=gitlab.example.com\npath=acme/api.git\n",
			file:  "export POSEIDON_VCS_HOSTS='gitlab.example.com'\nexport POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='glpat_1'\n",
		},
		{
			name:  "missing protocol returns empty without renewing",
			op:    "get",
			input: "host=gitlab.example.com\npath=acme/api.git\n",
			file:  "export POSEIDON_VCS_HOSTS='gitlab.example.com'\nexport POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='glpat_1'\n",
		},
		{
			name:         "erase sets fresh env vars and throttles repeats",
			op:           "erase",
			input:        "protocol=https\nhost=gitlab.example.com\npath=acme/api.git\n",
			file:         "export POSEIDON_VCS_HOSTS='gitlab.example.com'\nexport POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='glpat_old'\n",
			renewed:      "export POSEIDON_VCS_HOSTS='gitlab.example.com'\nexport POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='glpat_new'\n",
			wantRenewals: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleanVCSEnv(t)
			dir := t.TempDir()
			file := filepath.Join(dir, "vcs.env")
			if err := os.WriteFile(file, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			count := filepath.Join(dir, "renewals")
			freshLog := filepath.Join(dir, "fresh")
			renewed := filepath.Join(dir, "renewed")
			_ = os.WriteFile(renewed, []byte(tc.renewed), 0o600)
			if tc.repos != "" {
				_ = os.WriteFile(filepath.Join(dir, "vcs.repos"), []byte(tc.repos), 0o600)
			}
			fakeInit := filepath.Join(dir, "poseidon-init")
			script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho \"$POSEIDON_VCS_FRESH\" > %q\ncp %q %q\n", count, freshLog, renewed, file)
			if err := os.WriteFile(fakeInit, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			run := func() (string, string) {
				cmd := exec.Command("bash", helperPath(t), tc.op)
				cmd.Env = append(os.Environ(), "POSEIDON_VCS_ENV_FILE="+file, "POSEIDON_INIT="+fakeInit,
					"POSEIDON_VCS_HOST=", "POSEIDON_VCS_HOSTS=", "GITHUB_TOKEN=")
				cmd.Stdin = strings.NewReader(tc.input)
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("helper: %v (%s)", err, stderr.String())
				}
				return string(out), stderr.String()
			}
			out, stderr := run()
			if out != tc.want {
				t.Errorf("stdout = %q, want %q", out, tc.want)
			}
			if !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.wantErr)
			}
			if tc.op == "erase" || tc.repos != "" {
				run()
				gotFresh, _ := os.ReadFile(freshLog)
				if strings.TrimSpace(string(gotFresh)) != "1" {
					t.Errorf("fresh env = %q, want 1", strings.TrimSpace(string(gotFresh)))
				}
			}
			b, _ := os.ReadFile(count)
			if got := strings.Count(string(b), "x"); got != tc.wantRenewals {
				t.Errorf("renewals = %d, want %d", got, tc.wantRenewals)
			}
		})
	}
}

func TestGitAsksHelperForGitLabSubgroup(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "vcs.env")
	body := "export POSEIDON_VCS_HOSTS='gitlab.example.com'\n" +
		"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_USERNAME='oauth2'\n" +
		"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_PRIMARY='tok_default'\n" +
		"export POSEIDON_VCS_HOST_GITLAB_EXAMPLE_COM_TOKENS='acme=tok_a acme/platform=tok_c'\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "POSEIDON_VCS_ENV_FILE="+file)
	for _, args := range [][]string{
		{"config", "--global", "credential.https://gitlab.example.com.helper", "!bash " + helperPath(t)},
		{"config", "--global", "credential.https://gitlab.example.com.useHttpPath", "true"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cmd := exec.Command("git", "credential", "fill")
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader("url=https://gitlab.example.com/acme/platform/api.git\n\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "username=oauth2\n") || !strings.Contains(string(out), "password=tok_c\n") {
		t.Errorf("git credential fill = %q, want oauth2 + tok_c", out)
	}
}

func TestVCSEnvAllowlist(t *testing.T) {
	allowed := []string{
		"GITHUB_TOKEN", "GH_TOKEN", "GH_HOST", "GH_ENTERPRISE_TOKEN",
		"GITLAB_TOKEN", "GITLAB_HOST", "GL_TOKEN", "GL_HOST",
		"GITEA_TOKEN", "FORGEJO_TOKEN", "VCS_TOKEN", "VCS_HOST",
		"POSEIDON_VCS_PROVIDER_CUSTOM", "POSEIDON_VCS_PROVIDER_1",
		"POSEIDON_VCS_LOGIN", "POSEIDON_VCS_COAUTHOR_EMAIL",
	}
	for _, name := range allowed {
		t.Run("allows_"+name, func(t *testing.T) {
			env, known := vcsEnv([]vcsCreds{{
				Provider: "gitlab",
				Host:     "gitlab.example.com",
				Primary:  "glpat_1",
				Env:      map[string]string{name: "val"},
			}})
			if env[name] != "val" {
				t.Fatalf("allowed env var %s = %q, want val", name, env[name])
			}
			if !slices.Contains(known, name) {
				t.Fatalf("allowed env var %s missing from known: %v", name, known)
			}
		})
	}

	denied := []string{
		"PATH", "HOME", "SHELL", "IFS", "ENV", "BASH_ENV",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "DYLD_INSERT_LIBRARIES",
		"GIT_ASKPASS", "GIT_SSH_COMMAND", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_GLOBAL",
		"ANTHROPIC_BASE_URL", "HTTP_PROXY", "HTTPS_PROXY",
		"POSEIDON_AUTH_TOKEN", "POSEIDON_GATEWAY_URL", "POSEIDON_VESSEL_NAME",
		"POSEIDON_SESSION_URL",
		"POSEIDON_VCS_HOSTS", "POSEIDON_VCS_HOST_SPOOF", "POSEIDON_VCS_TOKEN_EXPIRES",
		"POSEIDON_VCS_PROVIDER_", "POSEIDON_VCS_PROVIDER_bad",
		"NODE_OPTIONS", "PYTHONPATH", "ARBITRARY_VAR",
	}
	for _, name := range denied {
		t.Run("blocks_"+name, func(t *testing.T) {
			env, known := vcsEnv([]vcsCreds{{
				Provider: "gitlab",
				Host:     "gitlab.example.com",
				Primary:  "glpat_1",
				Env:      map[string]string{name: "pwned", "GITLAB_TOKEN": "glpat_1"},
			}})
			if env[name] == "pwned" {
				t.Fatalf("denied env var %s leaked into env: %v", name, env)
			}
			if name != "POSEIDON_VCS_HOSTS" && name != "POSEIDON_VCS_TOKEN_EXPIRES" {
				for _, k := range known {
					if k == name {
						t.Fatalf("denied env var %s leaked into known: %v", name, known)
					}
				}
			}
			if env["GITLAB_TOKEN"] != "glpat_1" {
				t.Fatalf("allowed var GITLAB_TOKEN = %q, want glpat_1", env["GITLAB_TOKEN"])
			}
		})
	}
}
