package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const connectorReadySentinel = "READY"

var (
	connectorReadyTimeout = 10 * time.Second
	allowedConnectorDirs  = []string{"/usr/local/bin/", "/opt/poseidon/bin/"}
	requireRootOwned      = true
)

type activeConnector struct {
	name      string
	cmd       *exec.Cmd
	exited    chan error
	files     []string
	env       []string
	stripKeys map[string]bool
}

type connectorSet struct {
	items     []*activeConnector
	env       []string
	stripKeys map[string]bool
}

func (s *connectorSet) stop() {
	if s == nil {
		return
	}
	for _, item := range slices.Backward(s.items) {
		item.stop()
	}
}

func (c *activeConnector) stop() {
	if c == nil {
		return
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		<-c.exited
	}
	for _, f := range c.files {
		_ = os.RemoveAll(f)
	}
}

func loadConnectors(raw string) ([]runspec.Connector, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []runspec.Connector
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("parse %s: %w", runspec.RunnerConnectorsEnv, err)
	}
	return out, nil
}

func capabilityMatches(pattern, capStr string) bool {
	if pattern == "" || capStr == "" {
		return false
	}
	if pattern == capStr {
		return true
	}
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(capStr, prefix)
	}
	name, _, ok := strings.Cut(capStr, "->")
	return ok && name == pattern
}

func matchConnector(c runspec.Connector, claim *runspec.ClaimResponse) (matchedCap string, ok bool) {
	for _, pat := range c.Capabilities {
		for _, capStr := range claim.Capabilities {
			if capabilityMatches(pat, capStr) {
				return capStr, true
			}
		}
	}
	return "", false
}

func validateConnectorBinary(binary string) (string, error) {
	if binary == "" || !filepath.IsAbs(binary) {
		return "", fmt.Errorf("connector binary %q must be an absolute path", binary)
	}
	cleaned := filepath.Clean(binary)
	if !inAllowedDir(cleaned) {
		return "", fmt.Errorf("connector binary %q is outside allowed directories", binary)
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve connector binary %q: %w", binary, err)
	}
	if !inAllowedDir(resolved) {
		return "", fmt.Errorf("connector binary %q resolves outside allowed directories (%q)", binary, resolved)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat connector binary %q: %w", binary, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("connector binary %q is not a regular file", binary)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("connector binary %q is not executable", binary)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("connector binary %q must not be group- or world-writable", binary)
	}
	if requireRootOwned {
		st, ok := info.Sys().(*syscall.Stat_t)
		inOptBin := strings.HasPrefix(resolved, "/opt/poseidon/bin/")
		allowedOwner := ok && (st.Uid == 0 || (inOptBin && int(st.Uid) == os.Getuid()))
		if !allowedOwner {
			return "", fmt.Errorf("connector binary %q must be root-owned", binary)
		}
	}
	return resolved, nil
}

func inAllowedDir(p string) bool {
	for _, dir := range allowedConnectorDirs {
		if strings.HasPrefix(p, dir) {
			return true
		}
	}
	return false
}

func startConnectors(claim *runspec.ClaimResponse, cas caFiles, log *slog.Logger) (*connectorSet, error) {
	defs, err := loadConnectors(os.Getenv(runspec.RunnerConnectorsEnv))
	if err != nil {
		return nil, err
	}
	allStrip := map[string]bool{}
	for _, c := range defs {
		if c.TokenEnvKey != "" {
			allStrip[c.TokenEnvKey] = true
		}
	}
	type launch struct {
		def        runspec.Connector
		capability string
	}
	var planned []launch
	seen := map[string]bool{}

	// 1. Every key in ClaimResponse.ConnectorKeys MUST match a configured connector (fail closed).
	for _, key := range claim.ConnectorKeys {
		var matched *runspec.Connector
		matchedCap := ""
		for i := range defs {
			c := defs[i]
			if c.Name == key {
				matched = &defs[i]
				if capStr, ok := matchConnector(c, claim); ok {
					matchedCap = capStr
				}
				break
			}
			if slices.ContainsFunc(c.Capabilities, func(pat string) bool { return capabilityMatches(pat, key) }) {
				matched = &defs[i]
				matchedCap = key
				break
			}
		}
		if matched == nil {
			return nil, fmt.Errorf("required connector key %q has no matching connector configured", key)
		}
		if !seen[matched.Name] {
			seen[matched.Name] = true
			planned = append(planned, launch{def: *matched, capability: matchedCap})
		}
	}

	// 2. Also start any configured connector matching claim.Capabilities (with token if required).
	for _, c := range defs {
		if seen[c.Name] {
			continue
		}
		capStr, ok := matchConnector(c, claim)
		if !ok {
			continue
		}
		if c.TokenEnvKey != "" && claim.Env[c.TokenEnvKey] == "" {
			return nil, fmt.Errorf(
				"connector %q: the run is granted %s but its claim carries no %s", c.Name, capStr, c.TokenEnvKey,
			)
		}
		seen[c.Name] = true
		planned = append(planned, launch{def: c, capability: capStr})
	}

	if len(planned) == 0 {
		if len(allStrip) == 0 {
			return nil, nil
		}
		return &connectorSet{stripKeys: allStrip}, nil
	}

	set := &connectorSet{stripKeys: allStrip}
	for _, p := range planned {
		ac, err := startOneConnector(p.def, p.capability, claim, cas, log)
		if err != nil {
			set.stop()
			return nil, err
		}
		set.items = append(set.items, ac)
		set.env = append(set.env, ac.env...)
		for k := range ac.stripKeys {
			set.stripKeys[k] = true
		}
	}
	return set, nil
}

type connectorReadResult struct {
	env []string
	err error
}

func stageConnectorFiles(
	ac *activeConnector, def runspec.Connector, claim *runspec.ClaimResponse, cas caFiles,
) (tokenFile, caFile, cacheDir string, err error) {
	safeName := strings.NewReplacer("/", "_", ":", "_", " ", "_").Replace(def.Name)
	if safeName == "" {
		safeName = "conn"
	}
	prefix := fmt.Sprintf("conn-%d-%s", claim.RunID, safeName)
	tokenFile = filepath.Join(execDir, prefix+".token")
	tokVal := ""
	if def.TokenEnvKey != "" {
		tokVal = claim.Env[def.TokenEnvKey]
	}
	if err = writeExclusive(tokenFile, []byte(tokVal), 0o400); err != nil {
		return "", "", "", fmt.Errorf("stage token: %w", err)
	}
	ac.files = append(ac.files, tokenFile)

	caFile = cas.bundle
	if caFile == "" {
		caFile = filepath.Join(execDir, prefix+".ca")
		if err = writeExclusive(caFile, nil, 0o400); err != nil {
			return "", "", "", fmt.Errorf("stage ca: %w", err)
		}
		ac.files = append(ac.files, caFile)
	}

	cacheDir = filepath.Join(execDir, prefix+".cache")
	if err = os.Mkdir(cacheDir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("mkdir cache: %w", err)
	}
	ac.files = append(ac.files, cacheDir)
	return tokenFile, caFile, cacheDir, nil
}

// runnerSetEnvKeys are the keys buildEnv writes itself; no connector may replace them.
var runnerSetEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "SHELL": true, "LC_ALL": true, "DATA_DIR": true, "KUBECONFIG": true,
	"POSEIDON_RUN_ID": true, "POSEIDON_RUN_SHA256": true, "POSEIDON_RUN_CAPABILITIES": true,
	"SSL_CERT_FILE": true, "CURL_CA_BUNDLE": true, "REQUESTS_CA_BUNDLE": true, "NODE_EXTRA_CA_CERTS": true,
}

// connectorMayEmit says whether a connector may hand the script key k: a key the run env policy
// forbids passes only when the connector's own stripEnvKeys declare it, as a Postgres proxy's PGHOST.
func connectorMayEmit(k string, declared map[string]bool) bool {
	upper := strings.ToUpper(k)
	if runnerSetEnvKeys[upper] {
		return false
	}
	return !isDeniedEnvKey(k) || declared[k]
}

func readConnectorStdout(
	stdout io.Reader, name string, declared map[string]bool, log *slog.Logger, done chan<- connectorReadResult,
) {
	var emitted []string
	sc := bufio.NewScanner(stdout)
	ready := false
	for sc.Scan() {
		if ready {
			if log != nil {
				log.Debug("runner: connector stdout", "connector", name, "line", sc.Text())
			}
			continue
		}
		line := strings.TrimSpace(sc.Text())
		if line == connectorReadySentinel {
			ready = true
			done <- connectorReadResult{env: emitted}
			continue
		}
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			err := fmt.Errorf("invalid output line %q (expected KEY=VALUE or %s)", line, connectorReadySentinel)
			done <- connectorReadResult{err: err}
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
		if !connectorMayEmit(k, declared) {
			err := fmt.Errorf(
				"emitted %s, which the runner sets itself or the run env policy forbids undeclared in stripEnvKeys", k,
			)
			done <- connectorReadResult{err: err}
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
		emitted = append(emitted, k+"="+v)
	}
	_, _ = io.Copy(io.Discard, stdout)
	if !ready {
		if err := sc.Err(); err != nil {
			done <- connectorReadResult{err: fmt.Errorf("read stdout: %w", err)}
			return
		}
		done <- connectorReadResult{err: fmt.Errorf("exited before %s sentinel", connectorReadySentinel)}
	}
}

func startOneConnector(
	def runspec.Connector, capability string, claim *runspec.ClaimResponse, cas caFiles, log *slog.Logger,
) (*activeConnector, error) {
	bin, err := validateConnectorBinary(def.Binary)
	if err != nil {
		return nil, fmt.Errorf("connector %q: %w", def.Name, err)
	}
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		return nil, fmt.Errorf("connector %q: mkdir execDir: %w", def.Name, err)
	}
	ac := &activeConnector{name: def.Name, stripKeys: map[string]bool{}}
	for _, k := range def.StripEnvKeys {
		if k != "" {
			ac.stripKeys[k] = true
		}
	}
	if def.TokenEnvKey != "" {
		ac.stripKeys[def.TokenEnvKey] = true
	}

	tokenFile, caFile, cacheDir, err := stageConnectorFiles(ac, def, claim, cas)
	if err != nil {
		ac.stop()
		return nil, fmt.Errorf("connector %q: %w", def.Name, err)
	}

	args := []string{
		"--capability", capability,
		"--token-file", tokenFile,
		"--ca-file", caFile,
		"--cache-dir", cacheDir,
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{"PATH=" + fixedPath, "HOME=/tmp"}
	if cas.bundle != "" {
		cmd.Env = append(cmd.Env, "SSL_CERT_FILE="+cas.bundle)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		ac.stop()
		return nil, fmt.Errorf("connector %q: stdout pipe: %w", def.Name, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		ac.stop()
		return nil, fmt.Errorf("connector %q: stderr pipe: %w", def.Name, err)
	}
	if err := cmd.Start(); err != nil {
		ac.stop()
		return nil, fmt.Errorf("connector %q: start: %w", def.Name, err)
	}
	ac.cmd = cmd
	ac.exited = make(chan error, 1)

	done := make(chan connectorReadResult, 1)
	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if log != nil {
				log.Warn("runner: connector stderr", "connector", def.Name, "line", sc.Text())
			}
		}
		_, _ = io.Copy(io.Discard, stderr)
	}()
	go func() {
		defer pipeWG.Done()
		readConnectorStdout(stdout, def.Name, ac.stripKeys, log, done)
	}()
	go func() {
		pipeWG.Wait()
		ac.exited <- cmd.Wait()
	}()

	select {
	case res := <-done:
		if res.err != nil {
			ac.stop()
			return nil, fmt.Errorf("connector %q: %w", def.Name, res.err)
		}
		ac.env = res.env
		return ac, nil
	case <-time.After(connectorReadyTimeout):
		ac.stop()
		return nil, fmt.Errorf(
			"connector %q: timed out after %s waiting for %s",
			def.Name, connectorReadyTimeout, connectorReadySentinel,
		)
	}
}
