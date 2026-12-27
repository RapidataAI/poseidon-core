package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// repoRef mirrors the Vessel's spec.repos entry the operator serialises into POSEIDON_REPOS.
type repoRef struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
}

const repoCloneTimeout = 3 * time.Minute

// resolveRepo turns a spec.repos url (clone URL, multi-segment path like owner/repo or
// group/subgroup/repo, or bare repo in org) into a clone URL and workspace directory name.
func resolveRepo(raw, host, org string) (cloneURL, name string, err error) {
	raw = strings.TrimSpace(raw)
	host = normalizeVCSHost(host)
	if host == "" {
		host = defaultVCSHost
	}
	if !validVCSHost(host) {
		return "", "", fmt.Errorf("invalid VCS host %q", host)
	}
	org = strings.Trim(strings.TrimSpace(org), "/")
	if org != "" && !validVCSNamespace(org) {
		return "", "", fmt.Errorf("invalid VCS org %q", org)
	}
	switch {
	case raw == "" || strings.HasPrefix(raw, "-"):
		return "", "", fmt.Errorf("invalid repo %q", raw)
	case strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") ||
		strings.HasPrefix(raw, "ssh://") || strings.HasPrefix(raw, "git@"):
		cloneURL = raw
	case strings.Contains(raw, "://"):
		return "", "", fmt.Errorf("unsupported repo scheme in %q", raw)
	case strings.Contains(raw, "/"):
		trimmed := strings.TrimSuffix(raw, ".git")
		if !validVCSNamespace(trimmed) || !strings.Contains(trimmed, "/") {
			return "", "", fmt.Errorf("invalid repo %q", raw)
		}
		cloneURL = "https://" + host + "/" + trimmed + ".git"
	case org != "":
		trimmed := strings.TrimSuffix(raw, ".git")
		if !validVCSNamespace(trimmed) {
			return "", "", fmt.Errorf("invalid repo %q", raw)
		}
		cloneURL = "https://" + host + "/" + org + "/" + trimmed + ".git"
	default:
		return "", "", fmt.Errorf("repo %q names no namespace and POSEIDON_VCS_DEFAULT_NAMESPACE is unset", raw)
	}
	name = strings.TrimSuffix(path.Base(strings.TrimRight(strings.ReplaceAll(cloneURL, ":", "/"), "/")), ".git")
	if name == "" || strings.HasPrefix(name, ".") {
		return "", "", fmt.Errorf("invalid repo %q", raw)
	}
	return cloneURL, name, nil
}

// cloneRepos shallow-clones every POSEIDON_REPOS entry into the workspace, keeping a directory
// already there (a woken vessel's work). Fails open: a repo that won't clone is only logged.
func cloneRepos(workspace, spec string) {
	if strings.TrimSpace(spec) == "" {
		return
	}
	var refs []repoRef
	if err := json.Unmarshal([]byte(spec), &refs); err != nil {
		slog.Warn("poseidon-init: POSEIDON_REPOS unreadable; no repo cloned", "error", err)
		return
	}
	host := strings.TrimSpace(os.Getenv("POSEIDON_VCS_HOST"))
	ns := strings.TrimSpace(os.Getenv("POSEIDON_VCS_DEFAULT_NAMESPACE"))
	for _, ref := range refs {
		cloneURL, name, err := resolveRepo(ref.URL, host, ns)
		if err != nil {
			slog.Warn("poseidon-init: repo not cloned", "error", err)
			continue
		}
		dest := filepath.Join(workspace, name)
		if _, err := os.Stat(dest); err == nil {
			continue
		}
		args := []string{"clone", "--depth", "1", "--single-branch"}
		if b := strings.TrimSpace(ref.Branch); b != "" {
			args = append(args, "--branch="+b)
		}
		ctx, cancel := context.WithTimeout(context.Background(), repoCloneTimeout)
		cmd := exec.CommandContext(ctx, "git", append(args, "--", cloneURL, dest)...)
		cmd.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=https:ssh:http")
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			_ = os.RemoveAll(dest)
			slog.Warn("poseidon-init: repo not cloned; the session starts without it",
				"repo", ref.URL, "branch", ref.Branch, "error", err, "output", strings.TrimSpace(string(out)))
			continue
		}
		slog.Info("poseidon-init: repo cloned", "repo", ref.URL, "dir", dest)
	}
}
