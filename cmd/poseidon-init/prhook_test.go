package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGH knows PRs o/r#5 (draft), o/r#6 (ready), and GHES acme/api#42 (ready).
const fakeGH = `#!/bin/bash
declare -A open=([github.com:o/r#5]=true [github.com:o/r#6]=false [github.corp.internal:acme/api#42]=false)
declare -A head=([github.com:o/r#b5]=5 [github.com:o/r#b6]=6 [github.corp.internal:acme/api#feat]=42)
host="${GH_HOST:-github.com}"
if [[ "$1 $2" == "pr view" ]]; then d="${open[$host:$5#$3]:-}"; [[ -n "$d" ]] && echo "$d"; fi
if [[ "$1" == api ]]; then for a in "$@"; do [[ "$a" == body=@* ]] && cat "${a#body=@}" >> "$HOOK_LOG.body"; done; fi
if [[ "$1 $2" == "pr list" ]]; then n="${head[$host:$4#$6]:-}"; [[ -n "$n" ]] && echo "$n https://$host/$4/pull/$n ${open[$host:$4#$n]}"; fi
exit 0
`

// fakeGlab knows MR acme/platform/api!17 (draft) on gitlab.example.com, branch b7.
const fakeGlab = `#!/bin/bash
host="${GITLAB_HOST:-gitlab.com}"
if [[ "$1 $2" == "mr view" && "$host" == "gitlab.example.com" && "$5" == "acme/platform/api" && "$3" == "17" ]]; then
  echo '{"state":"opened","draft":true}'
fi
if [[ "$1 $2" == "mr list" && "$host" == "gitlab.example.com" && "$4" == "acme/platform/api" && "$6" == "b7" ]]; then
  echo '[{"iid":17,"web_url":"https://gitlab.example.com/acme/platform/api/-/merge_requests/17","draft":true}]'
fi
exit 0
`

const fakeCurl = `#!/bin/bash
if [[ -n "${FAIL_PR_LINK:-}" && "$*" == *"/agent/pr "* ]]; then
  exit 22
fi
echo "${@: -1}" >> "$HOOK_LOG"
`

// runPRHook feeds the hook one PostToolUse event and returns each PR it linked as "repo#n draft branch".
func runPRHook(t *testing.T, command any, stdout, stderr string, extraEnv ...string) []string {
	t.Helper()
	return runPRHookAt(t, t.TempDir(), command, stdout, stderr, extraEnv...)
}

// runPRHookIn runs the hook with dir as its DATA_DIR and log directory.
func runPRHookIn(t *testing.T, dir string, command any, stdout string, extraEnv ...string) {
	t.Helper()
	runPRHookAt(t, dir, command, stdout, "", extraEnv...)
}

func runPRHookAt(t *testing.T, dir string, command any, stdout, stderr string, extraEnv ...string) []string {
	t.Helper()
	for name, body := range map[string]string{"gh": fakeGH, "glab": fakeGlab, "curl": fakeCurl} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "log")
	ev, _ := json.Marshal(map[string]any{
		"tool_input":    map[string]any{"command": command},
		"tool_response": map[string]string{"stdout": stdout, "stderr": stderr},
	})
	cmd := exec.Command("bash", "../../vessel/poseidon-pr-hook.sh")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOOK_LOG="+log, "DATA_DIR="+dir,
		"POSEIDON_GATEWAY_URL=http://gw", "POSEIDON_AUTH_TOKEN=t", "POSEIDON_VESSEL_NAME=ves-1", "POSEIDON_SESSION_KEY=k")
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = strings.NewReader(string(ev))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook failed: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(log)
	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var req struct {
			Repo   string `json:"repo"`
			Number int    `json:"number"`
			Draft  bool   `json:"draft"`
			Branch string `json:"branch"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatalf("bad body %q: %v", line, err)
		}
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s#%d %t %s", req.Repo, req.Number, req.Draft, req.Branch)))
	}
	return got
}

func TestPRHookLinksOnlyRealPRs(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	const opened = "gh pr " + "create"
	const openedMR = "glab mr " + "create"
	pushErr := "To https://github.com/o/r.git\n + 1...2 b5 -> b5 (forced update)\n * [new tag] v1 -> v1\n ! [rejected] b6 -> b6 (fetch first)\n"
	gitlabPushErr := "To https://gitlab.example.com/acme/platform/api.git\n   1...2 b7 -> b7\n"
	gitlabSSHPushErr := "To git@gitlab.example.com:acme/platform/api.git\n   1...2 b7 -> b7\n"
	cases := []struct {
		name           string
		command        any
		stdout, stderr string
		env            []string
		want           []string
	}{
		{"grep of the hook prints URLs", `grep -n "` + opened + `" vessel/poseidon-pr-hook.sh`,
			"57: # https://github.com/owner/repo/pull/123\n60: https://github.com/o/r/pull/5\n", "", nil, nil},
		{"opened PR, unrelated URLs ignored", "git push -u origin b5 && " + opened + " --draft --title x",
			"https://github.com/o/r/pull/5\nsee https://github.com/o/r/pull/7\n", "", nil, []string{"o/r#5 true"}},
		{"a non-Claude argv", []string{"bash", "-lc", "GH_TOKEN=x " + opened + " --title x"},
			"https://github.com/o/r/pull/6\n", "", nil, []string{"o/r#6 false"}},
		{"push onto an open PR's branch", "cd r && git push --force-with-lease", "", pushErr, nil, []string{"o/r#5 true b5"}},
		{"push onto another session's PR falls back to watch", "cd r && git push", "", pushErr,
			[]string{"FAIL_PR_LINK=1"}, []string{"o/r#5 false"}},
		{"cat of a push log", "cat push.log", pushErr, "", nil, nil},
		{"gateway open links server-side", "jq -n '{}' | poseidon-api /agent/pr/open -X POST",
			`{"url":"https://github.com/o/r/pull/5"}`, "", nil, nil},
		{"GHES PR create links with host", opened + " --title x",
			"https://github.corp.internal/acme/api/pull/42\n", "",
			[]string{"POSEIDON_VCS_HOSTS=github.corp.internal"}, []string{"acme/api#42 false"}},
		{"GitLab subgroup MR create links", openedMR + " --draft --title x",
			"https://gitlab.example.com/acme/platform/api/-/merge_requests/17\n", "",
			[]string{"POSEIDON_VCS_HOSTS=gitlab.example.com"}, []string{"acme/platform/api#17 true"}},
		{"GitLab subgroup HTTPS push links open MR", "git push -u origin b7", "", gitlabPushErr,
			[]string{"POSEIDON_VCS_HOST=gitlab.example.com"}, []string{"acme/platform/api#17 true b7"}},
		{"GitLab subgroup SSH push links open MR", "git push -u origin b7", "", gitlabSSHPushErr,
			[]string{"POSEIDON_VCS_HOSTS=gitlab.example.com"}, []string{"acme/platform/api#17 true b7"}},
		{"unconfigured host URL ignored", openedMR + " --title x",
			"https://gitlab.example.com/acme/platform/api/-/merge_requests/17\n", "",
			[]string{"POSEIDON_VCS_HOSTS=github.com"}, nil},
		{"gateway open Forgejo pulls URL links server-side", "jq -n '{}' | poseidon-api /agent/pr/open -X POST",
			`{"url":"https://forge.internal/team/svc/pulls/9"}`, "",
			[]string{"POSEIDON_VCS_HOSTS=forge.internal"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runPRHook(t, c.command, c.stdout, c.stderr, c.env...)
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Fatalf("linked %q, want %q", got, c.want)
			}
		})
	}
}

// An opened PR's body gets what each mounted module's pr-body.d prints: the browser module's recording
// link once this session drove the browser, nothing otherwise; a failing script is skipped.
func TestPRHookAppendsModuleFragments(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	browser, _ := filepath.Abs("../../gateway/modules/browser/image")
	for _, tc := range []struct {
		name    string
		drove   bool
		broken  bool
		want    []string
		wantNot []string
	}{
		{"browser driven", true, false, []string{"<!-- poseidon-recording -->", "https://rec.example/tok/"}, nil},
		{"browser never driven", false, false, nil, []string{"poseidon-recording"}},
		{"a failing module is skipped", true, true, []string{"https://rec.example/tok/"}, []string{"broken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modules, data := t.TempDir(), t.TempDir()
			if err := os.Symlink(browser, filepath.Join(modules, "browser")); err != nil {
				t.Fatal(err)
			}
			if tc.broken {
				put(t, filepath.Join(modules, "aaa", "pr-body.d", "broken"), "#!/bin/sh\necho '<!-- broken -->'\nexit 3\n")
			}
			put(t, filepath.Join(data, "recordings", ".token"), "tok")
			if tc.drove {
				put(t, filepath.Join(data, "recordings", ".used"), "")
			}
			runPRHookIn(t, data, "gh pr "+"create --title x", "https://github.com/o/r/pull/6\n",
				"POSEIDON_MODULES_ROOT="+modules, "POSEIDON_MODULES=aaa,browser", "POSEIDON_EXPOSED_URL_RECORDING=https://rec.example", "POSEIDON_RUNTIME_DIR="+data)
			body, _ := os.ReadFile(filepath.Join(data, "log.body"))
			for _, w := range tc.want {
				if !strings.Contains(string(body), w) {
					t.Errorf("body %q lacks %q", body, w)
				}
			}
			for _, w := range tc.wantNot {
				if strings.Contains(string(body), w) {
					t.Errorf("body %q has %q", body, w)
				}
			}
		})
	}
}

// The prepare-commit-msg hook adds the owner's trailer, then runs every mounted module's prepare-commit-msg.d
// with git's arguments in module order; a failing script's edit is undone and a profiled vessel runs none.
func TestPrepareCommitMsgRunsModuleHooks(t *testing.T) {
	const trailer = "#!/bin/sh\nprintf 'Chat: %s %s\\n' \"$(basename \"$0\")\" \"$2\" >> \"$1\"\n"
	for _, tc := range []struct {
		name, source string
		env          []string
		want         string
	}{
		{"modules run in order with the hook's args", "message", nil,
			"subject\n\nCo-Authored-By: Ada <ada@example.com>\nChat: z message\nChat: a message\n"},
		{"a merge gets no owner trailer but still the modules'", "merge", nil, "subject\nChat: z merge\nChat: a merge\n"},
		{"a profiled vessel runs no module", "message", []string{"POSEIDON_VESSEL_PROFILE=p"},
			"subject\n\nCo-Authored-By: Ada <ada@example.com>\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			modules := filepath.Join(dir, "modules")
			put(t, filepath.Join(modules, "bbb", "prepare-commit-msg.d", "z"), trailer)
			put(t, filepath.Join(modules, "aaa", "prepare-commit-msg.d", "0broken"), "#!/bin/sh\necho half >> \"$1\"\nexit 3\n")
			put(t, filepath.Join(modules, "aaa", "prepare-commit-msg.d", "a"), trailer)
			put(t, filepath.Join(dir, "coauthor"), "name=Ada\nemail=ada@example.com\n")
			msg := filepath.Join(dir, "MSG")
			put(t, msg, "subject\n")
			cmd := exec.Command("bash", "../../vessel/git-hooks/prepare-commit-msg", msg, tc.source)
			cmd.Env = append(os.Environ(), "POSEIDON_COAUTHOR_FILE="+filepath.Join(dir, "coauthor"),
				"POSEIDON_MODULES_ROOT="+modules, "POSEIDON_MODULES=bbb,aaa", "POSEIDON_VCS_LOGIN=", "POSEIDON_VCS_COAUTHOR_EMAIL=")
			cmd.Env = append(cmd.Env, tc.env...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("hook failed: %v\n%s", err, out)
			}
			got, _ := os.ReadFile(msg)
			if string(got) != tc.want {
				t.Fatalf("message %q, want %q", got, tc.want)
			}
		})
	}
}

// The co-author trailer is public on a public repo, so its name is never the owner's email, whether the
// linked account is known at boot, arrives after it, or never does.
func TestCoAuthorTrailerNamesNoEmail(t *testing.T) {
	const linked = "export POSEIDON_VCS_LOGIN='ada-dev'\nexport POSEIDON_VCS_COAUTHOR_EMAIL='7+ada-dev@users.noreply.example.com'\n"
	for _, tc := range []struct {
		name, userName, atBoot, atCommit, want string
	}{
		{"the linked login beats the display name", "Ada Lovelace", linked, "", "ada-dev <7+ada-dev@users.noreply.example.com>"},
		{"an account that arrives after boot", "ada@example.com", "", linked, "ada-dev <7+ada-dev@users.noreply.example.com>"},
		{"no account keeps the display name", "Ada Lovelace", "", "", "Ada Lovelace <ada@example.com>"},
		{"no account and an email as display name", "ada@example.com", "", "", "ada <ada@example.com>"},
		{"no account and an email inside the display name", "Ada (ada@example.com)", "", "", "ada <ada@example.com>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			vcs, msg := filepath.Join(dir, "vcs.env"), filepath.Join(dir, "MSG")
			put(t, vcs, tc.atBoot)
			put(t, msg, "subject\n")
			put(t, filepath.Join(dir, "late.env"), tc.atCommit)
			cmd := exec.Command("bash", "-euc", `. ../../vessel/poseidon-git-identity.sh; poseidon_setup_git_identity
				. "$1/late.env"; bash ../../vessel/git-hooks/prepare-commit-msg "$1/MSG" message`, "_", dir)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DATA_DIR=" + dir, "POSEIDON_VCS_ENV_FILE=" + vcs,
				"POSEIDON_MODULES=", "POSEIDON_USER_NAME=" + tc.userName, "POSEIDON_USER_EMAIL=ada@example.com"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got, _ := os.ReadFile(msg)
			if want := "subject\n\nCo-Authored-By: " + tc.want + "\n"; string(got) != want {
				t.Fatalf("message %q, want %q", got, want)
			}
		})
	}
}
