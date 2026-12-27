package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// repoDocNames are the agent docs a repo root may carry: AGENTS.md first, then each installed harness's own.
func repoDocNames() []string {
	names := []string{"AGENTS.md"}
	for _, m := range readHarnessManifests() {
		for _, n := range m.ContextFiles {
			if n == filepath.Base(n) && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	return names
}

// repoDocScreen bounds what the loader injects: the first screen, where a doc's must-knows sit.
const (
	repoDocScreenLines = 40
	repoDocScreenBytes = 4 << 10
)

var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// seen is the file that lists what one harness session was already told of a kind, one entry a line.
type seen string

// seenBy is session's list under .poseidon/<kind>; sessions with no usable id share the vessel's.
func seenBy(kind, session string) seen {
	if !sessionIDRe.MatchString(session) {
		session = "vessel"
	}
	return seen(filepath.Join(getenvDefault("DATA_DIR", "/data"), ".poseidon", kind, session))
}

func (s seen) list() []string {
	b, _ := os.ReadFile(string(s))
	return strings.Fields(string(b))
}

// add reports whether entry is on the list now.
func (s seen) add(entry string) bool {
	if slices.Contains(s.list(), entry) {
		return true
	}
	if os.MkdirAll(filepath.Dir(string(s)), 0o755) != nil {
		return false
	}
	f, err := os.OpenFile(string(s), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	_, err = fmt.Fprintln(f, entry)
	return errors.Join(err, f.Close()) == nil
}

// repoDocsSeen lists the repo roots whose agent doc session has seen.
func repoDocsSeen(session string) seen { return seenBy("repo-docs", session) }

func workspaceDir() string {
	workspace := getenvDefault("DATA_DIR", "/data") + "/workspace"
	if real, err := filepath.EvalSymlinks(workspace); err == nil {
		return real
	}
	return workspace
}

// repoRootOf is the git work tree p sits in, below workspace and not workspace itself; "" otherwise.
func repoRootOf(p, workspace string) string {
	for d := p; strings.HasPrefix(d, workspace+"/"); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return ""
}

// reposTouched are the repo roots a command's cwd and path-like words land in, in order of appearance.
func reposTouched(cmd, cwd, workspace string) []string {
	var out []string
	add := func(p string) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if root := repoRootOf(filepath.Clean(p), workspace); root != "" && !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	if cwd != "" {
		add(cwd)
	}
	words := shellWords(cmd)
	for _, w := range words[:min(len(words), 200)] {
		if w == "" || strings.HasPrefix(w, "-") || strings.ContainsAny(w, "$*?=`") {
			continue
		}
		if !filepath.IsAbs(w) {
			if cwd == "" {
				continue
			}
			w = filepath.Join(cwd, w)
		}
		if _, err := os.Stat(w); err == nil {
			add(w)
		}
	}
	return out
}

// repoDocContext is what to inject before a command that reaches a repo whose agent doc this session has
// not seen: its path and first screen. Each repo is announced once per session.
func repoDocContext(cmd, cwd, session string) string {
	docs, names := repoDocsSeen(session), repoDocNames()
	told := docs.list()
	var parts []string
	for _, root := range reposTouched(cmd, cwd, workspaceDir()) {
		if slices.Contains(told, root) {
			continue
		}
		doc := ""
		for _, n := range names {
			if isFile(filepath.Join(root, n)) {
				doc = filepath.Join(root, n)
				break
			}
		}
		docs.add(root)
		if doc == "" {
			continue
		}
		screen, more := firstScreen(doc)
		msg := doc + " is this repository's agent doc, and it is not in your context yet. Read it before you change " +
			"the repo; its first screen:\n\n" + screen
		if more {
			msg += "\n\n[… the rest: `cat " + doc + "`]"
		}
		parts = append(parts, msg)
	}
	return strings.Join(parts, "\n\n")
}

func firstScreen(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	var b strings.Builder
	sc := bufio.NewScanner(io.LimitReader(f, repoDocScreenBytes+1))
	for n := 0; sc.Scan(); n++ {
		if n == repoDocScreenLines || b.Len()+len(sc.Text()) > repoDocScreenBytes {
			return strings.TrimRight(b.String(), "\n"), true
		}
		b.WriteString(sc.Text() + "\n")
	}
	st, _ := f.Stat()
	return strings.TrimRight(b.String(), "\n"), st != nil && st.Size() > int64(b.Len())
}

// runDocLoadedCmd is poseidon-init doc-loaded < {"path","session"}: a harness that loaded an agent doc
// itself reports it, so the loader does not inject it again.
func runDocLoadedCmd(in io.Reader) {
	var ev struct {
		Path    string `json:"path"`
		Session string `json:"session"`
	}
	err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&ev)
	if err != nil || !slices.Contains(repoDocNames(), filepath.Base(ev.Path)) {
		return
	}
	root := filepath.Dir(ev.Path)
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		repoDocsSeen(ev.Session).add(root)
	}
}
