package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// moduleHookTimeout bounds one hook that declares no timeout.
const moduleHookTimeout = 60 * time.Second

type moduleHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"` // seconds
}

// hookGroup is one entry of a module's hooks file: a matcher over the tool's canonical name and its commands.
type hookGroup struct {
	Matcher string       `json:"matcher"`
	Hooks   []moduleHook `json:"hooks"`
}

// hookRun is one event handed to the modules' hooks: in is its stdin, tool the harness's own tool name.
type hookRun struct {
	event     harness.Event
	tool, cwd string
	in        []byte
	env       []string
}

// runModuleHooks runs each module's command hooks for the event whose group matcher takes the tool, in module
// order, and returns what the successful ones printed, one per line; a failure is reported on log, its output dropped.
func runModuleHooks(r hookRun, mods []ModuleDir, mcpToolName string, log io.Writer) []byte {
	names := canonicalToolNames(r.tool, mods, mcpToolName)
	var said [][]byte
	for _, m := range mods {
		for _, g := range m.Hooks[r.event] {
			if !matcherTakes(g.Matcher, names) {
				continue
			}
			for _, h := range g.Hooks {
				if h.Type != "command" || h.Command == "" {
					continue
				}
				var out bytes.Buffer
				if err := runModuleHook(h, r.in, r.cwd, r.env, &out); err != nil {
					fmt.Fprintf(log, "poseidon-event: module %s hook %s: %v\n", m.Spec.ID, h.Command, err)
					continue
				}
				if b := bytes.TrimRight(out.Bytes(), "\n"); len(b) > 0 {
					said = append(said, b)
				}
			}
		}
	}
	if len(said) == 0 {
		return nil
	}
	return append(bytes.Join(said, []byte("\n")), '\n')
}

// canonicalToolNames are the names a matcher may know a tool by: as the harness named it and, for a tool of a
// mounted module's MCP server spelled as harness.json's mcpToolName, mcp/<server>/<tool>.
func canonicalToolNames(tool string, mods []ModuleDir, mcpToolName string) []string {
	names := []string{tool}
	if tool == "" || !strings.Contains(mcpToolName, "{server}") {
		return names
	}
	for _, m := range mods {
		for _, s := range m.Servers {
			pre, post, ok := strings.Cut(strings.Replace(mcpToolName, "{server}", s.ID, 1), "{tool}")
			if !ok || len(tool) <= len(pre)+len(post) {
				continue
			}
			if strings.HasPrefix(tool, pre) && strings.HasSuffix(tool, post) {
				names = append(names, "mcp/"+s.ID+"/"+tool[len(pre):len(tool)-len(post)])
			}
		}
	}
	return names
}

// matcherTakes applies a hook group's matcher: empty or "*" takes every tool, otherwise an anchored regex.
func matcherTakes(matcher string, names []string) bool {
	if matcher == "" || matcher == "*" {
		return true
	}
	re, err := regexp.Compile("^(?:" + matcher + ")$")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(names, re.MatchString)
}

// runModuleHook runs one hook in the event's working directory with env, its stdout appended to out.
func runModuleHook(h moduleHook, in []byte, cwd string, env []string, out io.Writer) error {
	timeout := moduleHookTimeout
	if h.Timeout > 0 {
		timeout = time.Duration(h.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", h.Command)
	// A timeout kills the hook's whole process group, not just the shell that started it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(in)
	cmd.Env = env
	if st, err := os.Stat(cwd); err == nil && st.IsDir() {
		cmd.Dir = cwd
	}
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// parseModuleHooks reads an apiVersion 2 hooks file ({"hooks": {<canonical event>: [groups]}}). unknown are the
// keys this platform does not know.
func parseModuleHooks(b []byte) (hooks map[harness.Event][]hookGroup, unknown []string, err error) {
	var f struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, nil, err
	}
	hooks = map[harness.Event][]hookGroup{}
	for key, raws := range f.Hooks {
		event := harness.Event(key)
		if !event.Known() {
			unknown = append(unknown, key)
			continue
		}
		for _, raw := range raws {
			var g hookGroup
			gd := json.NewDecoder(bytes.NewReader(raw))
			gd.DisallowUnknownFields()
			if err := gd.Decode(&g); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", key, err)
			}
			for _, h := range g.Hooks {
				if h.Type != "command" {
					return nil, nil, fmt.Errorf("a module's hooks run commands only, not %q", cmp.Or(h.Type, "untyped"))
				}
			}
			hooks[event] = append(hooks[event], g)
		}
	}
	slices.Sort(unknown)
	return hooks, unknown, nil
}
