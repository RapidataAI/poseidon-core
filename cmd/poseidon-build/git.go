package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The read token reaches git only as a command-line header for its own host, never .git/config.
const (
	envGitToken = "POSEIDON_BUILD_GIT_TOKEN"
	envGitHosts = "POSEIDON_BUILD_GIT_HOSTS"
)

// gitArgs are the options every git call takes: no hooks, no protocol but https, and the token for its host.
func gitArgs(repo string) []string {
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "submodule.recurse=false", "-c", "credential.helper="}
	if u, err := url.Parse(repo); err == nil {
		for _, h := range gitAuth() {
			if h.host == u.Host {
				args = append(args, "-c", h.key+"="+h.value)
			}
		}
	}
	return args
}

// gitHeader is the git setting that hands the read token to one host.
type gitHeader struct{ host, key, value string }

func gitAuth() []gitHeader {
	tok := os.Getenv(envGitToken)
	if tok == "" {
		return nil
	}
	var out []gitHeader
	for h := range strings.SplitSeq(cmp.Or(os.Getenv(envGitHosts), "github.com"), ",") {
		h = strings.TrimSpace(h)
		out = append(out, gitHeader{h, "http.https://" + h + "/.extraHeader",
			"Authorization: Basic " + basicAuth(tok)})
	}
	return out
}

func basicAuth(tok string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
}

func runGit(dir, repo string, args ...string) (string, error) {
	cmd := exec.Command("git", append(gitArgs(repo), args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s %s: %w: %s", args[0], redact(repo), err, redact(strings.TrimSpace(errb.String())))
	}
	return strings.TrimSpace(out.String()), nil
}

func redact(s string) string {
	if tok := os.Getenv(envGitToken); tok != "" {
		s = strings.NewReplacer(tok, "***", basicAuth(tok), "***").Replace(s)
	}
	return s
}

// resolveRef is the commit a tag, branch or full commit names, and whether ref is a tag (which must not move).
func resolveRef(repo, ref string) (string, bool, error) {
	if fullCommit.MatchString(ref) {
		return ref, false, nil
	}
	out, err := runGit("", repo, "ls-remote", "--", repo, ref, ref+"^{}")
	if err != nil {
		return "", false, err
	}
	var commit string
	tag := false
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if strings.HasSuffix(f[1], "^{}") || commit == "" {
			commit = f[0]
		}
		tag = tag || strings.HasPrefix(f[1], "refs/tags/")
	}
	if !fullCommit.MatchString(commit) {
		return "", false, fmt.Errorf("%s has no ref %q (a short commit cannot be resolved remotely; give all 40 characters)",
			repo, ref)
	}
	return commit, tag, nil
}

// cloneAt fetches exactly commit of repo into dir and refuses a tree whose symlinks leave it.
func cloneAt(repo, commit, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", "1", "--no-tags", "--", repo, commit},
		{"checkout", "-q", "--detach", "FETCH_HEAD"},
	} {
		if _, err := runGit(dir, repo, args...); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git", "hooks")); err != nil {
		return err
	}
	return checkContained(dir)
}

// checkClean refuses a local source whose checkout differs from its commit: the build would not be the tag's.
func checkClean(dir string) error {
	out, err := runGit(dir, "", "status", "--porcelain", "--untracked-files=normal", "--", ".")
	if err != nil {
		return err
	}
	if out != "" {
		return fmt.Errorf("%s has uncommitted changes (keep -work outside it or gitignored); a release builds only "+
			"what its tag names:\n%s", dir, out)
	}
	return nil
}

// treeHash is the git tree object of rel (relative to dir) at HEAD, "" when it does not exist in the checkout.
func treeHash(dir, rel string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, rel)); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return runGit(dir, "", "rev-parse", "HEAD:./"+filepath.ToSlash(filepath.Clean(rel)))
}

// headCommit is the commit a clone has checked out.
func headCommit(dir string) (string, error) {
	return runGit(dir, "", "rev-parse", "HEAD")
}

// checkContained refuses a symlink whose target leaves root, so a planted link copies nothing from the runner.
// Every link is judged by its text, so a chain of links stays inside too, and a dangling one is harmless.
func checkContained(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Join(filepath.Dir(p), target))
		if filepath.IsAbs(target) || err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("%s: a symlink that leaves its repository (%s)", p, target)
		}
		return nil
	})
}
