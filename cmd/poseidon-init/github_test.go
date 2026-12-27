package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApplyVCSGitHub(t *testing.T) {
	exp := time.Unix(1900000000, 0).UTC().Format(time.RFC3339)
	cases := []struct {
		name      string
		entries   []vcsCreds
		inherited []string
		want      string // GITHUB_TOKEN|GH_TOKEN|TOKENS|EXPIRES|ERROR as a sourcing shell sees them
		noFile    bool
	}{
		{
			name: "tokens",
			entries: []vcsCreds{{
				Provider:  "github",
				Host:      "github.com",
				Primary:   "ghs_a",
				Tokens:    map[string]string{"example-org": "ghs_a", "Octocat": "ghs_b", "bad owner": "x"},
				ExpiresAt: exp,
			}},
			want: "ghs_a|ghs_a|Octocat=ghs_b example-org=ghs_a|1900000000|-",
		},
		{
			name:      "no token unsets what the pod inherited",
			entries:   []vcsCreds{{Provider: "github", Host: "github.com", Error: "GitHub isn't connected for a@b; connect it in Settings → Connected accounts"}},
			inherited: []string{"GITHUB_TOKEN=ghp_static", "GH_TOKEN=ghp_static"},
			want:      "-|-|-|-|GitHub isn't connected for a@b; connect it in Settings → Connected accounts",
		},
		{
			name:      "app off leaves the pod as booted",
			entries:   nil,
			inherited: []string{"GITHUB_TOKEN=ghp_static"},
			noFile:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cleanVCSEnv(t)
			vcsPath := filepath.Join(t.TempDir(), "run", "vcs.env")
			withEnv(t, map[string]string{"POSEIDON_VCS_ENV_FILE": vcsPath, "HOME": t.TempDir(),
				"GITHUB_TOKEN": "", "GH_TOKEN": ""})
			if err := os.MkdirAll(filepath.Dir(vcsPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(vcsPath, []byte("export GITHUB_TOKEN='stale'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := applyVCS(tc.entries); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(vcsPath)
			if tc.noFile {
				if !os.IsNotExist(err) {
					t.Fatalf("file still there with the App off: %v", err)
				}
				return
			}
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("vcs.env mode = %v, %v", fi, err)
			}
			cmd := exec.Command("bash", "-c", `. "$1"; printf '%s|%s|%s|%s|%s' "${GITHUB_TOKEN:--}" "${GH_TOKEN:--}" \
				"${POSEIDON_VCS_HOST_GITHUB_COM_TOKENS:--}" "${POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES:--}" "${POSEIDON_VCS_HOST_GITHUB_COM_ERROR:--}"`, "_", vcsPath)
			cmd.Env = append(os.Environ(), tc.inherited...)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != tc.want {
				t.Errorf("sourced = %q, want %q", out, tc.want)
			}
			if got, want := os.Getenv("GITHUB_TOKEN"), strings.TrimPrefix(strings.Split(tc.want, "|")[0], "-"); got != want {
				t.Errorf("process GITHUB_TOKEN = %q, want %q", got, want)
			}
		})
	}
}

// helperPath is the credential helper as the platform image installs it.
func helperPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../../vessel/poseidon-git-credential.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGitCredentialHelper(t *testing.T) {
	soon := time.Now().Add(2 * time.Minute).Unix()
	later := time.Now().Add(50 * time.Minute).Unix()
	cases := []struct {
		name, op, input, file string
		renewed               string // what a renewal (the fake poseidon-init env) writes
		want, wantErr         string
		wantRenewals          int
		failFirst             bool // the first renewal times out, as a slow gateway does
	}{
		{name: "owner's token", op: "get", input: "protocol=https\nhost=github.com\npath=octocat/hello-world.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_a POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='example-org=ghs_a Octocat=ghs_b' POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES=%d\n", later),
			want: "username=x-access-token\npassword=ghs_b\n"},
		{name: "unknown owner falls back to the primary", op: "get", input: "protocol=https\nhost=github.com\npath=other/x.git\n",
			file: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_a POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='example-org=ghs_a' POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES=%d\n", later),
			want: "username=x-access-token\npassword=ghs_a\n"},
		{name: "near expiry renews first", op: "get", input: "protocol=https\nhost=github.com\npath=example-org/poseidon\n",
			file:    fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_old POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='example-org=ghs_old' POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES=%d\n", soon),
			renewed: fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_new POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='example-org=ghs_new' POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES=%d\n", later),
			want:    "username=x-access-token\npassword=ghs_new\n", wantRenewals: 1},
		{name: "no token says why", op: "get", input: "protocol=https\nhost=github.com\npath=example-org/poseidon\n",
			file:    "export POSEIDON_VCS_HOSTS='github.com'\nunset POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY\nexport POSEIDON_VCS_HOST_GITHUB_COM_ERROR='GitHub isn'\\''t connected for a@b'\n",
			wantErr: "poseidon: GitHub isn't connected for a@b", wantRenewals: 3},
		{name: "a missing token renews and answers", op: "get", input: "protocol=https\nhost=github.com\npath=example-org/poseidon\n",
			file: "export POSEIDON_VCS_HOSTS='github.com'\nunset POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY\n", renewed: "export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_b\n", wantRenewals: 1, want: "username=x-access-token\npassword=ghs_b\n"},
		{name: "a mint that timed out at boot retries until the token arrives", op: "get", input: "protocol=https\nhost=github.com\npath=example-org/poseidon\n",
			file:    "export POSEIDON_VCS_HOSTS='github.com'\nexport POSEIDON_VCS_HOST_GITHUB_COM_ERROR='VCS provider answered too slowly'\n",
			renewed: "export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_b\n", failFirst: true,
			want: "username=x-access-token\npassword=ghs_b\n", wantRenewals: 2},
		{name: "erase renews", op: "erase", input: "protocol=https\nhost=github.com\npath=example-org/poseidon\n",
			file: "export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_a\n", renewed: "export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_b\n", wantRenewals: 1},
		{name: "other hosts are not ours", op: "get", input: "protocol=https\nhost=gitlab.com\npath=a/b\n",
			file: "export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_a\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "vcs.env")
			if err := os.WriteFile(file, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			count := filepath.Join(dir, "renewals")
			renewed := filepath.Join(dir, "renewed")
			_ = os.WriteFile(renewed, []byte(tc.renewed), 0o600)
			fakeInit := filepath.Join(dir, "poseidon-init")
			script := fmt.Sprintf("#!/bin/sh\necho x >> %q\ncp %q %q\n", count, renewed, file)
			if tc.failFirst {
				script = fmt.Sprintf("#!/bin/sh\necho x >> %q\n[ \"$(wc -l < %q)\" -gt 1 ] || exit 1\ncp %q %q\n", count, count, renewed, file)
			}
			if err := os.WriteFile(fakeInit, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			run := func() (string, string) {
				cmd := exec.Command("bash", helperPath(t), tc.op)
				cmd.Env = append(os.Environ(), "POSEIDON_VCS_ENV_FILE="+file, "POSEIDON_INIT="+fakeInit,
					"POSEIDON_VCS_HOSTS=", "POSEIDON_VCS_HOST=", "GITHUB_TOKEN=", "POSEIDON_VCS_RETRY_DELAYS=0 0")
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
			if tc.op == "erase" {
				run() // a second erase inside the minute must not renew again
			}
			b, _ := os.ReadFile(count)
			if got := strings.Count(string(b), "x"); got != tc.wantRenewals {
				t.Errorf("renewals = %d, want %d", got, tc.wantRenewals)
			}
		})
	}
}

// gh goes through the wrapper, so a GH_TOKEN frozen in a harness's env never reaches GitHub and an
// agent never sees gh's `gh event listen` hint.
func TestGhWrapper(t *testing.T) {
	soon := time.Now().Add(2 * time.Minute).Unix()
	later := time.Now().Add(50 * time.Minute).Unix()
	file := func(tok string, exp int64) string {
		return fmt.Sprintf("export POSEIDON_VCS_HOSTS='github.com' GITHUB_TOKEN=%s GH_TOKEN=%s POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=%s POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES=%d\n", tok, tok, tok, exp)
	}
	octocat := func(tok string) string {
		return fmt.Sprintf("export POSEIDON_VCS_HOST_GITHUB_COM_TOKENS=Octocat=%s\n", tok)
	}
	cases := []struct {
		name, file, renewed string
		repos               string
		args, env           []string
		want                string
		wantRenewals        int
	}{
		{name: "the file wins over a stale env", file: file("ghs_fresh", later), want: "ghs_fresh"},
		{name: "near expiry renews first", file: file("ghs_fresh", soon), renewed: file("ghs_new", later), want: "ghs_new", wantRenewals: 1},
		{name: "a refused token renews and retries", file: file("ghs_revoked", later), renewed: file("ghs_new", later), want: "ghs_new", wantRenewals: 1},
		{name: "a 404 on a repo outside the tokens renews for it and retries without the failed output",
			file: file("ghs_scoped", later) + octocat("ghs_scoped"), renewed: file("ghs_new", later) + octocat("ghs_new"),
			repos: "github.com/Octocat/dotfiles\n", want: "ghs_new", wantRenewals: 1},
		{name: "a repo outside the primary installation gets its owner's token up front",
			file: file("ghs_scoped", later) + octocat("ghs_octocat"), args: []string{"pr", "list", "-R", "Octocat/new"}, want: "ghs_octocat"},
		{name: "a token the caller set is used as is", file: file("ghs_fresh", later) + octocat("ghs_octocat"),
			args: []string{"pr", "list", "-R", "Octocat/new"}, env: []string{"GH_TOKEN=ghs_mine"}, want: "ghs_mine"},
	}
	wrapper, err := filepath.Abs("../../vessel/poseidon-gh.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			envFile := filepath.Join(dir, "vcs.env")
			count := filepath.Join(dir, "renewals")
			renewed := filepath.Join(dir, "renewed")
			for path, body := range map[string]string{
				envFile:                             tc.file,
				renewed:                             tc.renewed,
				filepath.Join(dir, "poseidon-init"): fmt.Sprintf("#!/bin/sh\necho x >> %q\ncp %q %q\n", count, renewed, envFile),
				filepath.Join(dir, "helper"):        fmt.Sprintf("#!/bin/sh\nexec bash %q \"$@\"\n", helperPath(t)),
				filepath.Join(dir, "vcs.repos"):     tc.repos,
				filepath.Join(dir, "gh"): "#!/bin/sh\ncase $GH_TOKEN in ghs_revoked|ghs_stale) echo 'HTTP 401: Bad credentials' >&2; exit 1;;\n" +
					"ghs_scoped) echo '{\"message\":\"Not Found\"}'; echo 'gh: Not Found (HTTP 404)' >&2; exit 1;; esac\n" +
					"printf 'warning\\nhint: if you need to wait, use this instead of polling:\\n    gh event listen --resource x\\n  - Events carry no details.\\n' >&2\n" +
					"printf %s \"$GH_TOKEN\"\n",
			} {
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			args := tc.args
			if args == nil {
				args = []string{"api", "repos/Octocat/new"}
			}
			cmd := exec.Command("bash", append([]string{wrapper}, args...)...)
			cmd.Env = append(os.Environ(), "BASH_ENV=", "GH_TOKEN=ghs_stale", "GITHUB_TOKEN=ghs_stale", "POSEIDON_ENV_WAS_GH_TOKEN=ghs_stale",
				"POSEIDON_VCS_ENV_FILE="+envFile,
				"POSEIDON_VCS_HOSTS=", "POSEIDON_VCS_HOST=", "GH_HOST=",
				"POSEIDON_INIT="+filepath.Join(dir, "poseidon-init"), "POSEIDON_GIT_CREDENTIAL="+filepath.Join(dir, "helper"),
				"POSEIDON_GH="+filepath.Join(dir, "gh"))
			cmd.Env = append(cmd.Env, tc.env...)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("gh wrapper: %v", err)
			}
			if string(out) != tc.want {
				t.Errorf("token gh saw = %q, want %q", out, tc.want)
			}
			if got := strings.NewReplacer("HTTP 401: Bad credentials\n", "", "gh: Not Found (HTTP 404)\n", "").Replace(stderr.String()); got != "warning\n" {
				t.Errorf("stderr = %q, want only gh's other output", got)
			}
			b, _ := os.ReadFile(count)
			if got := strings.Count(string(b), "x"); got != tc.wantRenewals {
				t.Errorf("renewals = %d, want %d", got, tc.wantRenewals)
			}
		})
	}
}

// git itself hands the helper the repo path, so it can pick the owner's token.
func TestGitAsksTheHelperWithThePath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "vcs.env")
	if err := os.WriteFile(file, []byte("export POSEIDON_VCS_HOSTS='github.com' POSEIDON_VCS_HOST_GITHUB_COM_PRIMARY=ghs_a POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='Octocat=ghs_b'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_NOSYSTEM=1",
		"POSEIDON_VCS_ENV_FILE="+file, "POSEIDON_VCS_HOSTS=", "POSEIDON_VCS_HOST=", "GITHUB_TOKEN=")
	for _, args := range [][]string{
		{"config", "--global", "credential.https://github.com.helper", "!bash " + helperPath(t)},
		{"config", "--global", "credential.https://github.com.useHttpPath", "true"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cmd := exec.Command("git", "credential", "fill")
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader("url=https://github.com/Octocat/hello-world.git\n\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "password=ghs_b") {
		t.Errorf("git credential fill = %q, want Octocat's token", out)
	}
}

// The exact wire shape the gateway's /agent/secrets sends.
func TestRefreshEnvWritesGitHubVCSBlock(t *testing.T) {
	cleanVCSEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"env":{},"vcs":[{"provider":"github","host":"github.com","primary":"ghs_a","tokens":{"example-org":"ghs_a"},` +
			`"expiresAt":"2030-01-01T00:00:00Z","author":{"name":"app[bot]","email":"1+app[bot]@users.noreply.github.com"}}]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	vcsPath := filepath.Join(dir, "vcs.env")
	withEnv(t, map[string]string{"POSEIDON_GATEWAY_URL": srv.URL, "POSEIDON_AUTH_TOKEN": "tok", "POSEIDON_VESSEL_NAME": "ves",
		"POSEIDON_ENV_FILE": filepath.Join(dir, "env"), "POSEIDON_VCS_ENV_FILE": vcsPath, "HOME": dir})
	if _, err := refreshEnv(srv.Client()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(vcsPath)
	for _, want := range []string{"export GITHUB_TOKEN='ghs_a'", "export POSEIDON_VCS_HOST_GITHUB_COM_TOKENS='example-org=ghs_a'", "export POSEIDON_VCS_HOST_GITHUB_COM_EXPIRES='1893456000'"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("vcs.env lacks %q:\n%s", want, b)
		}
	}
	if out, _ := exec.Command("git", "config", "--global", "user.name").Output(); strings.TrimSpace(string(out)) != "app[bot]" {
		t.Errorf("git user.name = %q", out)
	}
}
