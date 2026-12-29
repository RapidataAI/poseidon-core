package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VCS env file sits beside /run/poseidon/env, outside poseidon-launch-mark's hash so token
// renewals do not respawn the agent pane.
const (
	defaultVCSEnvFile  = "/run/poseidon/vcs.env"
	defaultVCSHost     = "github.com"
	defaultVCSUsername = "x-access-token"
)

// allowedProviderVCSEnv lists the safe VCS CLI env vars a provider Env map may set.
var allowedProviderVCSEnv = map[string]bool{
	"GITHUB_TOKEN":        true,
	"GH_TOKEN":            true,
	"GH_HOST":             true,
	"GH_ENTERPRISE_TOKEN": true,
	"GITLAB_TOKEN":        true,
	"GITLAB_HOST":         true,
	"GL_TOKEN":            true,
	"GL_HOST":             true,
	// The owner's linked VCS account as a commit co-author: its login and e.g. a github.com noreply address.
	"POSEIDON_VCS_LOGIN":          true,
	"POSEIDON_VCS_COAUTHOR_EMAIL": true,
	"GITEA_TOKEN":                 true,
	"FORGEJO_TOKEN":               true,
	"VCS_TOKEN":                   true,
	"VCS_HOST":                    true,
}

var (
	vcsProviderEnvRe = regexp.MustCompile(`^POSEIDON_VCS_PROVIDER_[A-Z0-9_]+$`)
	vcsHostEnvRe     = regexp.MustCompile(`^POSEIDON_VCS_HOST_[A-Z0-9_]+$`)
)

func isAllowedProviderVCSEnv(name string) bool {
	return allowedProviderVCSEnv[name] || vcsProviderEnvRe.MatchString(name)
}

func isAllowedVCSEnv(name string) bool {
	if isAllowedProviderVCSEnv(name) || vcsHostEnvRe.MatchString(name) {
		return true
	}
	switch name {
	case "POSEIDON_VCS_HOSTS", "POSEIDON_VCS_TOKEN_EXPIRES":
		return true
	}
	return false
}

var (
	vcsHostRe      = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]+)?$`)
	vcsNamespaceRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	vcsTokenRe     = regexp.MustCompile(`^[A-Za-z0-9_.:/+~=-]+$`)
	vcsUsernameRe  = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)
)

type vcsAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// vcsCreds is one host entry of the `vcs` array returned by GET /agent/secrets.
type vcsCreds struct {
	Provider  string            `json:"provider"`
	Host      string            `json:"host"`
	Username  string            `json:"username"`
	Primary   string            `json:"primary"`
	Tokens    map[string]string `json:"tokens"`
	ExpiresAt string            `json:"expiresAt"` // RFC3339
	Author    vcsAuthor         `json:"author"`
	Env       map[string]string `json:"env"`
	Error     string            `json:"error"`
	Repos     []string          `json:"repos"`
}

func vcsEnvFilePath() string {
	return getenvDefault("POSEIDON_VCS_ENV_FILE", defaultVCSEnvFile)
}

// vcsReposFilePath lists "host/namespace/name" (or "host/namespace/*") per line, for the credential
// helper to spot a repo made after the mint.
func vcsReposFilePath() string {
	return filepath.Join(filepath.Dir(vcsEnvFilePath()), "vcs.repos")
}

var vcsRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*/([A-Za-z0-9_.-]+|\*)$`)

// renderVCSRepos is every listed repo of the entries holding a token, nil when none lists any.
func renderVCSRepos(entries []vcsCreds) []byte {
	var b strings.Builder
	listed := false
	for _, c := range entries {
		e, ok := buildVCSEntry(c)
		if !ok || e.primary == "" || c.Repos == nil {
			continue
		}
		listed = true
		for _, r := range c.Repos {
			if vcsRepoRe.MatchString(r) && !strings.Contains(r, "..") {
				b.WriteString(e.host + "/" + r + "\n")
			}
		}
	}
	if !listed {
		return nil
	}
	return []byte(b.String())
}

func validVCSHost(host string) bool {
	return host != "" && !strings.Contains(host, "..") && vcsHostRe.MatchString(host)
}

func validVCSNamespace(ns string) bool {
	if !vcsNamespaceRe.MatchString(ns) {
		return false
	}
	for seg := range strings.SplitSeq(ns, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func hostSlug(host string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(host) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func normalizeVCSHost(raw string) string {
	h := strings.TrimSpace(raw)
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimRight(h, "/")
	return strings.ToLower(h)
}

type builtVCSEntry struct {
	provider  string
	host      string
	username  string
	primary   string
	pairs     []string
	expiresAt int64
	errMsg    string
	env       map[string]string
}

func buildVCSEntry(c vcsCreds) (builtVCSEntry, bool) {
	host := normalizeVCSHost(c.Host)
	if host == "" && (c.Provider == "" || strings.EqualFold(c.Provider, "github")) {
		host = defaultVCSHost
	}
	if !validVCSHost(host) {
		return builtVCSEntry{}, false
	}
	username := strings.TrimSpace(c.Username)
	if !vcsUsernameRe.MatchString(username) {
		username = defaultVCSUsername
	}
	namespaces := make([]string, 0, len(c.Tokens))
	for ns, tok := range c.Tokens {
		if validVCSNamespace(ns) && vcsTokenRe.MatchString(tok) {
			namespaces = append(namespaces, ns)
		}
	}
	sort.Strings(namespaces)
	pairs := make([]string, 0, len(namespaces))
	for _, ns := range namespaces {
		pairs = append(pairs, ns+"="+c.Tokens[ns])
	}
	primary := c.Primary
	if !vcsTokenRe.MatchString(primary) {
		primary = ""
	}
	if primary == "" && len(pairs) > 0 {
		_, primary, _ = strings.Cut(pairs[0], "=")
	}
	var expUnix int64
	if primary != "" {
		if exp, err := time.Parse(time.RFC3339, c.ExpiresAt); err == nil {
			expUnix = exp.Unix()
		}
	}
	errMsg := strings.TrimSpace(c.Error)
	if primary == "" && errMsg == "" {
		if strings.EqualFold(c.Provider, "github") || host == defaultVCSHost {
			errMsg = "no GitHub credential reached this session"
		} else {
			errMsg = "no VCS credential reached this session"
		}
	}
	return builtVCSEntry{
		provider:  strings.ToLower(strings.TrimSpace(c.Provider)),
		host:      host,
		username:  username,
		primary:   primary,
		pairs:     pairs,
		expiresAt: expUnix,
		errMsg:    errMsg,
		env:       c.Env,
	}, true
}

// vcsEnv computes exported VCS variables and all owned variable names (for unsetting).
func vcsEnv(entries []vcsCreds) (env map[string]string, known []string) {
	env = map[string]string{}
	known = append(known, "POSEIDON_VCS_HOSTS", "POSEIDON_VCS_TOKEN_EXPIRES")
	var hosts []string
	seenHost := map[string]bool{}
	var earliestExp int64
	var ghEntry *builtVCSEntry
	var built []builtVCSEntry

	for _, c := range entries {
		e, ok := buildVCSEntry(c)
		if !ok {
			continue
		}
		built = append(built, e)
		if !seenHost[e.host] {
			seenHost[e.host] = true
			hosts = append(hosts, e.host)
		}
		prefix := "POSEIDON_VCS_HOST_" + hostSlug(e.host) + "_"
		known = append(known, prefix+"USERNAME", prefix+"PRIMARY", prefix+"TOKENS", prefix+"EXPIRES", prefix+"ERROR")
		if e.primary != "" {
			env[prefix+"USERNAME"] = e.username
			env[prefix+"PRIMARY"] = e.primary
			env[prefix+"TOKENS"] = strings.Join(e.pairs, " ")
			if e.expiresAt > 0 {
				env[prefix+"EXPIRES"] = strconv.FormatInt(e.expiresAt, 10)
				if earliestExp == 0 || e.expiresAt < earliestExp {
					earliestExp = e.expiresAt
				}
			}
		} else {
			env[prefix+"ERROR"] = e.errMsg
		}
		if e.host == defaultVCSHost {
			ec := e
			ghEntry = &ec
		} else if ghEntry == nil && e.provider == "github" {
			ec := e
			ghEntry = &ec
		}
	}

	if len(hosts) > 0 {
		env["POSEIDON_VCS_HOSTS"] = strings.Join(hosts, " ")
	}
	if earliestExp > 0 {
		env["POSEIDON_VCS_TOKEN_EXPIRES"] = strconv.FormatInt(earliestExp, 10)
	}
	if ghEntry != nil {
		known = append(known, "GITHUB_TOKEN", "GH_TOKEN")
		if ghEntry.primary != "" {
			env["GITHUB_TOKEN"] = ghEntry.primary
			env["GH_TOKEN"] = ghEntry.primary
			if ghEntry.host != defaultVCSHost {
				env["GH_HOST"] = ghEntry.host
				known = append(known, "GH_HOST")
			}
		}
	}
	for _, e := range built {
		for k, v := range e.env {
			if !isAllowedProviderVCSEnv(k) {
				continue
			}
			env[k] = v
			known = append(known, k)
		}
	}
	return env, known
}

func renderVCSEnv(env map[string]string, known, delivered []string) ([]byte, []string) {
	var all []string
	for _, k := range delivered {
		if isAllowedVCSEnv(k) {
			all = append(all, k)
		}
	}
	for _, k := range known {
		if isAllowedVCSEnv(k) {
			all = append(all, k)
		}
	}
	names := make([]string, 0, len(env))
	for k := range env {
		if isAllowedVCSEnv(k) {
			names = append(names, k)
			all = append(all, k)
		}
	}
	sort.Strings(names)
	sort.Strings(all)
	all = slices.Compact(all)

	var b strings.Builder
	b.WriteString(deliveredHeader + strings.Join(all, " ") + "\n")
	b.WriteString("# VCS credentials from the gateway; rewritten by poseidon-init env.\n")
	for _, k := range all {
		if _, ok := env[k]; !ok {
			b.WriteString("unset " + k + "\n")
		}
	}
	for _, k := range names {
		b.WriteString("export " + k + "='" + strings.ReplaceAll(env[k], "'", `'\''`) + "'\n")
	}
	return []byte(b.String()), all
}

// applyVCS writes vcs.env, updates this process's env, and sets git author from the first entry
// carrying one. Empty entries remove vcs.env.
func applyVCS(entries []vcsCreds) error {
	vcsPath := vcsEnvFilePath()
	if len(entries) == 0 {
		for _, p := range []string{vcsPath, vcsReposFilePath()} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	if repos := renderVCSRepos(entries); repos != nil {
		if err := writePrivateFile(vcsReposFilePath(), repos); err != nil {
			return err
		}
	} else if err := os.Remove(vcsReposFilePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	env, known := vcsEnv(entries)
	content, all := renderVCSEnv(env, known, deliveredNames(vcsPath))
	if err := writePrivateFile(vcsPath, content); err != nil {
		return err
	}
	for _, k := range all {
		if v, ok := env[k]; ok {
			_ = os.Setenv(k, v)
		} else {
			_ = os.Unsetenv(k)
		}
	}
	for _, c := range entries {
		if c.Author.Name != "" && c.Author.Email != "" {
			setGitAuthor(c.Author.Name, c.Author.Email)
			break
		}
	}
	return nil
}

// setGitAuthor points the global git identity at the configured bot; best-effort on missing git/HOME.
func setGitAuthor(name, email string) {
	if name == "" || email == "" {
		return
	}
	for k, v := range map[string]string{"user.name": name, "user.email": email} {
		cur, _ := exec.Command("git", "config", "--global", "--get", k).Output()
		if strings.TrimSpace(string(cur)) == v {
			continue
		}
		if out, err := exec.Command("git", "config", "--global", k, v).CombinedOutput(); err != nil {
			slog.Warn("poseidon-init: git identity not set", "key", k, "error", err, "output", strings.TrimSpace(string(out)))
		}
	}
}

// writePrivateFile replaces path with b at mode 0600, so a reader never sees half a file.
func writePrivateFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".vcs-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
