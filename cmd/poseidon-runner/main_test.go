package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// fakeGateway stands in for the gateway's /runner/* surface so the runner's real
// execution path — hash verification, staging, exec, streaming, the terminal
// report — is exercised for real rather than mocked out.
type fakeGateway struct {
	t      *testing.T
	server *httptest.Server

	mu         sync.Mutex
	token      string
	claim      *runspec.ClaimResponse
	claimed    bool
	logs       strings.Builder
	exitCode   int
	done       bool
	heartbeats int
	// claimedAs is the last claim's X-Poseidon-Vessel and runId.
	claimedAs runspec.ClaimRequest
	// declineChunks makes the gateway refuse log chunks, as it does for a run that
	// already went terminal.
	declineChunks bool
}

func newFakeGateway(t *testing.T, claim *runspec.ClaimResponse) *fakeGateway {
	g := &fakeGateway{t: t, token: "runner-token", claim: claim, exitCode: -1}
	mux := http.NewServeMux()
	mux.HandleFunc("/runner/claim", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+g.token {
			t.Errorf("claim presented %q, want the runner token %q", got, g.token)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get(runspec.RunnerProtoHeader); got != strconv.Itoa(runspec.RunnerProto) {
			t.Errorf("claim spoke runner protocol %q, want %d", got, runspec.RunnerProto)
		}
		_ = json.NewDecoder(r.Body).Decode(&g.claimedAs)
		g.claimedAs.Vessel = r.Header.Get("X-Poseidon-Vessel")
		if g.claimed || g.claim == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		g.claimed = true
		w.Header().Set("Content-Type", "application/json")
		_ = runspec.EncodeNoEscape(w, g.claim)
	})
	mux.HandleFunc("/runner/report", func(w http.ResponseWriter, r *http.Request) {
		var req runspec.ReportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if req.Done {
			g.exitCode = req.ExitCode
			g.done = true
		} else if req.Heartbeat {
			g.heartbeats++
		} else if g.declineChunks {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: false, Status: "failed"})
			return
		} else {
			g.logs.WriteString(req.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: "running"})
	})
	g.server = httptest.NewServer(mux)
	t.Cleanup(g.server.Close)
	return g
}

func (g *fakeGateway) result() (log string, exit int, done bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.logs.String(), g.exitCode, g.done
}

// runnerFor builds a runner pointed at the fake gateway, with its own isolated staging dir.
func runnerFor(t *testing.T, g *fakeGateway) *runner {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRunner(config{GatewayURL: g.server.URL, Vessel: "session-test", TokenFile: tokenFile}, testLogger(t))
	r.http = &http.Client{Timeout: 5 * time.Second}
	r.heartbeat = time.Minute
	r.execDir = filepath.Join(t.TempDir(), "exec")
	return r
}

// claimFor builds a well-formed claim whose hash matches its script.
func claimFor(t *testing.T, script string, args []string) *runspec.ClaimResponse {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &runspec.ClaimResponse{
		RunID:           41,
		Script:          script,
		Args:            args,
		SHA256:          runspec.Hash(script, args),
		LogPath:         filepath.Join(dir, "out.log"),
		DeadlineSeconds: 30,
		Capabilities:    []string{"noop"},
	}
}

// TestExecuteRunsApprovedScript is the happy path end to end: the runner claims,
// verifies, executes, streams and reports.
func TestExecuteRunsApprovedScript(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho \"replayed 806\"\necho \"quarantined 6\" >&2\n"
	claim := claimFor(t, script, nil)
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)

	r.execute(context.Background(), claim)

	log, exit, done := g.result()
	if !done || exit != 0 {
		t.Fatalf("report: done=%v exit=%d, want done exit 0", done, exit)
	}
	if !strings.Contains(log, "replayed 806") {
		t.Fatalf("stdout did not reach the audit log: %q", log)
	}
	if !strings.Contains(log, "quarantined 6") {
		t.Fatalf("stderr did not reach the audit log: %q", log)
	}
	// The session-volume mirror is what the agent reads as an ordinary file.
	mirror, err := os.ReadFile(claim.LogPath)
	if err != nil {
		t.Fatalf("read mirror: %v", err)
	}
	if !strings.Contains(string(mirror), "replayed 806") {
		t.Fatalf("mirror missing output: %q", mirror)
	}
}

// A run pod's runner claims its one run by id, naming no vessel, executes it and is done; with
// nothing to hand over it fails.
func TestOnceExecutesItsRun(t *testing.T) {
	t.Parallel()
	claim := claimFor(t, "#!/usr/bin/env bash\nset -euo pipefail\necho once\n", nil)
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)
	r.cfg.Vessel, r.cfg.RunID = "", claim.RunID
	if err := r.once(context.Background()); err != nil {
		t.Fatal(err)
	}
	log, exit, done := g.result()
	g.mu.Lock()
	as := g.claimedAs
	g.mu.Unlock()
	if !done || exit != 0 || !strings.Contains(log, "once") || as != (runspec.ClaimRequest{RunID: claim.RunID}) {
		t.Fatalf("once: done=%v exit=%d log=%q claimed as %+v", done, exit, log, as)
	}
	if err := r.once(context.Background()); err == nil {
		t.Fatal("a second once with nothing to claim succeeded")
	}
}

// once keeps claiming through a failing gateway, and stops at the first refusal.
func TestOnceRetriesOnlyAFailingGateway(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	r := runnerFor(t, &fakeGateway{server: srv})
	r.cfg.Vessel, r.cfg.RunID, r.claimPatience = "", 41, time.Minute
	if err := r.once(context.Background()); err == nil || calls.Load() != 2 {
		t.Fatalf("once = %v after %d claims; want the 401 on the second", err, calls.Load())
	}
}

// TestExecuteRefusesHashMismatch is the runner's half of content addressing: even
// if the gateway handed it different bytes, it refuses rather than running them.
func TestExecuteRefusesHashMismatch(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho SHOULD-NOT-RUN\n"
	claim := claimFor(t, script, nil)
	claim.SHA256 = runspec.Hash("#!/usr/bin/env bash\nset -euo pipefail\necho something-else\n", nil)
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)

	r.execute(context.Background(), claim)

	log, exit, done := g.result()
	if !done || exit == 0 {
		t.Fatalf("a hash mismatch must fail the run: done=%v exit=%d", done, exit)
	}
	if strings.Contains(log, "SHOULD-NOT-RUN") {
		t.Fatal("the script executed despite a hash mismatch")
	}

	// Valid canonical AccessGrants (including <, >, &, 1e30) pass verification and execute.
	grant, err := runspec.CanonicalizeGrant(runspec.AccessGrant{
		Kind: "postgres",
		Spec: json.RawMessage(`{"table":"a<b&c>d","actions":["x"],"n":1e30}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	okClaim := claimFor(t, "#!/usr/bin/env bash\nset -euo pipefail\necho grants-ok\n", nil)
	okClaim.AccessGrants = []runspec.AccessGrant{grant}
	okClaim.SHA256, err = runspec.ApprovalHash(okClaim.Script, okClaim.Args, okClaim.AccessGrants)
	if err != nil {
		t.Fatal(err)
	}
	g2 := newFakeGateway(t, okClaim)
	r2 := runnerFor(t, g2)
	r2.drain(context.Background())
	log2, exit2, done2 := g2.result()
	if !done2 || exit2 != 0 || !strings.Contains(log2, "grants-ok") {
		t.Fatalf("canonical AccessGrants claim failed: done=%v exit=%d log=%q", done2, exit2, log2)
	}
	if !strings.Contains(log, "does not match the approved") {
		t.Fatalf("the refusal must say why: %q", log)
	}
}

// TestExecuteRefusesUnlintableScript: the process that runs the bytes re-checks
// them, so the bash/strict-mode guarantees do not rest on the gateway alone.
func TestExecuteRefusesUnlintableScript(t *testing.T) {
	t.Parallel()
	script := "echo no shebang and no strict mode\n"
	claim := claimFor(t, script, nil)
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)

	r.execute(context.Background(), claim)

	log, exit, done := g.result()
	if !done || exit == 0 {
		t.Fatalf("an unlintable script must fail: done=%v exit=%d", done, exit)
	}
	if !strings.Contains(log, "refusing to run") {
		t.Fatalf("expected a refusal, got %q", log)
	}
}

// TestExecuteNonZeroExitIsReported: a failing script must surface its code, not be
// swallowed.
func TestExecuteNonZeroExitIsReported(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho about to fail\nexit 3\n"
	claim := claimFor(t, script, nil)
	g := newFakeGateway(t, claim)

	runnerFor(t, g).execute(context.Background(), claim)

	log, exit, done := g.result()
	if !done || exit != 3 {
		t.Fatalf("exit code = %d (done=%v), want 3", exit, done)
	}
	if !strings.Contains(log, "about to fail") {
		t.Fatalf("output before the failure must still be recorded: %q", log)
	}
}

// TestExecuteEnforcesItsDeadline: a wedged script must not hold a grant open
// forever, and the timeout has to be reported rather than left hanging.
func TestExecuteEnforcesItsDeadline(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho starting\nsleep 30\n"
	claim := claimFor(t, script, nil)
	claim.DeadlineSeconds = 1
	g := newFakeGateway(t, claim)

	start := time.Now()
	runnerFor(t, g).execute(context.Background(), claim)
	elapsed := time.Since(start)

	if elapsed > 15*time.Second {
		t.Fatalf("the deadline was not enforced (took %s)", elapsed)
	}
	log, exit, done := g.result()
	if !done || exit != 124 {
		t.Fatalf("a timeout should report exit 124, got %d (done=%v)", exit, done)
	}
	if !strings.Contains(log, "exceeded its 1s wall clock") {
		t.Fatalf("the timeout must be explained in the log: %q", log)
	}
}

// TestExecuteKillsAStalledScript: with a stall timeout, going quiet is what gets
// a script killed.
func TestExecuteKillsAStalledScript(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho starting\nsleep 30\n"
	claim := claimFor(t, script, nil)
	claim.StallSeconds = 1
	claim.MaxSeconds = 60
	g := newFakeGateway(t, claim)

	start := time.Now()
	runnerFor(t, g).execute(context.Background(), claim)

	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("the stall timeout was not enforced (took %s)", elapsed)
	}
	log, exit, done := g.result()
	if !done || exit != 124 {
		t.Fatalf("a stall should report exit 124, got %d (done=%v)", exit, done)
	}
	if !strings.Contains(log, "printed nothing for 1s") {
		t.Fatalf("the stall must be explained in the log: %q", log)
	}
}

// TestExecuteLetsAChattyScriptOutliveTheStallTimeout: a script that keeps
// printing runs well past its stall timeout, heartbeating as it goes.
func TestExecuteLetsAChattyScriptOutliveTheStallTimeout(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\nfor i in 1 2 3 4 5; do echo \"batch $i\"; sleep 0.4; done\n"
	claim := claimFor(t, script, nil)
	claim.StallSeconds = 1
	claim.MaxSeconds = 60
	g := newFakeGateway(t, claim)

	r := runnerFor(t, g)
	r.heartbeat = 150 * time.Millisecond
	r.execute(context.Background(), claim)

	log, exit, done := g.result()
	if !done || exit != 0 {
		t.Fatalf("a printing script was killed: exit %d (done=%v), log %q", exit, done, log)
	}
	if !strings.Contains(log, "batch 5") {
		t.Fatalf("the script did not finish: %q", log)
	}
	g.mu.Lock()
	beats := g.heartbeats
	g.mu.Unlock()
	if beats < 2 {
		t.Fatalf("heartbeats = %d, want the runner to report a live script", beats)
	}
}

// TestScriptRunsWithArgsAndFixedEnv covers the execution environment: args reach
// the script, the approved capability/scope context is exported, and nothing of the
// runner's own environment is inherited.
func TestScriptRunsWithArgsAndFixedEnv(t *testing.T) {
	script := "#!/usr/bin/env bash\nset -euo pipefail\n" +
		"echo \"arg1=$1\"\n" +
		"echo \"path=$PATH\"\n" +
		"echo \"runid=$POSEIDON_RUN_ID\"\n" +
		"echo \"cred=${MONGODB_URI:-unset}\"\n" +
		"[[ $MONGODB_URI == mongodb://writer/ordersDb ]] && echo cred-reached\n" +
		"echo \"cwd=$PWD\"\n" +
		"[[ $HOME == \"$PWD\" ]] && echo home-is-cwd\n" +
		"echo \"gateway=${POSEIDON_GATEWAY_URL:-unset}\"\n" +
		"echo \"kc=${KUBECONFIG:-absent}\"\n"
	claim := claimFor(t, script, []string{"ordersDb"})
	claim.Env = map[string]string{
		"MONGODB_URI": "mongodb://writer/ordersDb",
		// A hostile credential key must not be able to redefine PATH and shim a tool
		// the reviewer read.
		"PATH": "/attacker/bin",
	}
	claim.SHA256 = runspec.Hash(script, claim.Args)
	g := newFakeGateway(t, claim)

	t.Setenv("POSEIDON_GATEWAY_URL", g.server.URL)
	t.Setenv("KUBECONFIG", "/ambient/kubeconfig")

	r := runnerFor(t, g)
	r.execute(context.Background(), claim)

	log, exit, _ := g.result()
	if exit != 0 {
		t.Fatalf("script failed (%d): %q", exit, log)
	}
	// The agent reads the mirror and teammates the log: a printed credential is masked in both.
	mirror, _ := os.ReadFile(claim.LogPath)
	if !strings.Contains(log, "cred=[masked]") || strings.Contains(log+string(mirror), "writer/ordersDb") {
		t.Fatalf("a printed credential was not masked: %q / %q", log, mirror)
	}
	if !strings.Contains(log, "cwd="+filepath.Join(os.TempDir(), "run-41-cwd-")) {
		t.Fatalf("the run must start in an empty runner-only dir, not the agent's workspace: %q", log)
	}
	if !strings.Contains(log, "home-is-cwd") {
		t.Fatalf("HOME must be the run's own dir, not one shared with earlier runs: %q", log)
	}
	if !strings.Contains(log, "arg1=ordersDb") {
		t.Fatalf("args did not reach the script: %q", log)
	}
	if !strings.Contains(log, "runid=41") {
		t.Fatalf("run context missing: %q", log)
	}
	if !strings.Contains(log, "cred-reached") {
		t.Fatalf("the granted credential did not reach the script: %q", log)
	}
	if !strings.Contains(log, "path="+fixedPath) {
		t.Fatalf("PATH must be the fixed one, not a credential-supplied override: %q", log)
	}
	if !strings.Contains(log, "gateway=unset") {
		t.Fatal("the runner's environment must NOT be inherited by an approved script")
	}
	if !strings.Contains(log, "kc=absent") {
		t.Fatalf("KUBECONFIG must be unset when the run was not granted one: %q", log)
	}
}

// TestKubeconfigIsDeliveredAsAFile covers the k8s:rollout credential shape: a
// kubeconfig is only usable by kubectl as a FILE, so the runner materializes it
// and points KUBECONFIG at it. Without this the granted credential would sit
// unread in an env var while kubectl fell through to whatever ambient config it
// found — a script that looks authorized and silently is not.
func TestKubeconfigIsDeliveredAsAFile(t *testing.T) {
	t.Parallel()
	const kubeconfig = "apiVersion: v1\nkind: Config\nclusters: []\n"
	script := "#!/usr/bin/env bash\nset -euo pipefail\n" +
		"echo \"kubeconfig_path=$KUBECONFIG\"\n" +
		"echo \"contents=$(cat \"$KUBECONFIG\" | head -1)\"\n" +
		"echo \"raw=${POSEIDON_RUN_KUBECONFIG:-absent}\"\n"
	claim := claimFor(t, script, nil)
	claim.Env = map[string]string{"POSEIDON_RUN_KUBECONFIG": kubeconfig}
	claim.Capabilities = []string{"k8s:rollout"}
	claim.SHA256 = runspec.Hash(script, claim.Args)
	g := newFakeGateway(t, claim)

	runnerFor(t, g).execute(context.Background(), claim)

	log, exit, _ := g.result()
	if exit != 0 {
		t.Fatalf("script failed (%d): %q", exit, log)
	}
	if !strings.Contains(log, "contents=apiVersion: v1") {
		t.Fatalf("KUBECONFIG did not point at the granted kubeconfig: %q", log)
	}
	// The multi-KiB document buys nothing in the environment once the file exists.
	if !strings.Contains(log, "raw=absent") {
		t.Fatalf("the raw kubeconfig should not also be passed as an env var: %q", log)
	}
}

// TestClaimHandlesIdleAndErrors: an idle poll is not an error, and a refusal does
// not look like work.
func TestClaimHandlesIdleAndErrors(t *testing.T) {
	t.Parallel()
	g := newFakeGateway(t, nil) // nothing to claim → 204
	r := runnerFor(t, g)

	claim, err := r.claim(context.Background())
	if err != nil {
		t.Fatalf("an idle poll must not error: %v", err)
	}
	if claim != nil {
		t.Fatal("an idle poll must return no work")
	}
}

// TestClaimPresentsTheTokenFileAsItIsNow: the kubelet rewrites the projected token before it expires,
// so every request reads the file again, and a missing or empty one sends nothing.
func TestClaimPresentsTheTokenFileAsItIsNow(t *testing.T) {
	t.Parallel()
	g := newFakeGateway(t, nil)
	r := runnerFor(t, g)
	for _, tc := range []struct {
		name, file string
		remove, ok bool
	}{
		{name: "as mounted", file: "runner-token\n", ok: true},
		{name: "after the kubelet refreshed it", file: "refreshed-token", ok: true},
		{name: "empty", file: " \n"},
		{name: "missing", remove: true},
	} {
		if tc.remove {
			if err := os.Remove(r.cfg.TokenFile); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(r.cfg.TokenFile, []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.token = strings.TrimSpace(tc.file)
		g.mu.Unlock()
		if _, err := r.claim(context.Background()); (err == nil) != tc.ok {
			t.Errorf("%s: claim error = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// TestReporterStopsWhenGatewayDeclines: once the gateway says a run is terminal,
// the runner must stop streaming rather than retry forever.
func TestReporterStopsWhenGatewayDeclines(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\necho hello\n"
	claim := claimFor(t, script, nil)
	g := newFakeGateway(t, claim)
	g.declineChunks = true

	runnerFor(t, g).execute(context.Background(), claim)

	// The run still closes out — the terminal report is what the session waits on.
	_, _, done := g.result()
	if !done {
		t.Fatal("the runner must still report completion after chunks are declined")
	}
}

// TestLoadConfigRequiresEverything: the runner refuses to start half-configured
// rather than polling a gateway it cannot authenticate to.
func TestLoadConfigRequiresEverything(t *testing.T) {
	for _, missing := range []string{"POSEIDON_GATEWAY_URL", "POSEIDON_VESSEL_NAME"} {
		t.Run("missing "+missing, func(t *testing.T) {
			t.Setenv("POSEIDON_GATEWAY_URL", "http://gateway")
			t.Setenv("POSEIDON_VESSEL_NAME", "session-x")
			t.Setenv(missing, "")
			if _, err := loadConfig(0); err == nil {
				t.Fatalf("expected an error when %s is unset", missing)
			} else if !strings.Contains(err.Error(), missing) {
				t.Fatalf("the error should name %s, got %v", missing, err)
			}
		})
	}
}

// testLogger sends runner logs into the test output.
func testLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// testCA returns a self-signed CA certificate as PEM.
func testCA(t *testing.T, cn string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// applyCAFixtures points r's CA sources and staging dir at an isolated temp dir: the system
// bundle, the session CA and the org-CA dir laid out as a Secret volume (keys symlinked into ..data).
func applyCAFixtures(t *testing.T, r *runner, session string, org map[string]string) {
	t.Helper()
	dir := t.TempDir()
	r.sessionCAFile = filepath.Join(dir, "ca.crt")
	r.orgCADir = filepath.Join(dir, "org-ca")
	r.systemCABundle = filepath.Join(dir, "system.crt")
	r.execDir = filepath.Join(dir, "exec")
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(r.systemCABundle, "SYSTEM-ROOTS")
	if session != "" {
		write(r.sessionCAFile, session)
	}
	if org == nil {
		return
	}
	data := filepath.Join(r.orgCADir, "..data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	for key, body := range org {
		write(filepath.Join(data, key), body)
		if err := os.Symlink(filepath.Join("..data", key), filepath.Join(r.orgCADir, key)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStageCABundle(t *testing.T) {
	t.Parallel()
	session, prod, test := testCA(t, "session"), testCA(t, "example.internal"), testCA(t, "example-test.internal")
	cases := []struct {
		name    string
		session string
		org     map[string]string
		want    []string // the private CAs, in bundle order; nil means no bundle
		skipped []string // files logged as not trusted
	}{
		{name: "nothing mounted"},
		{name: "session CA only", session: session, want: []string{session}},
		{
			name: "org CAs only, sorted by key",
			org:  map[string]string{"POSEIDON_CA_CERT_TEST": test, "POSEIDON_CA_CERT_PROD": prod},
			want: []string{prod, test},
		},
		{
			name:    "session CA first, then org CAs, bad files skipped",
			session: session,
			org: map[string]string{
				"POSEIDON_CA_CERT_PROD":  prod,
				"POSEIDON_CA_CERT_EMPTY": " \n",
				"POSEIDON_CA_CERT_JUNK":  "not a certificate",
				"POSEIDON_CA_CERT_TEST":  "-----BEGIN CERTIFICATE-----\nZm9v\n-----END CERTIFICATE-----\n" + test,
			},
			want:    []string{session, prod, test},
			skipped: []string{"POSEIDON_CA_CERT_EMPTY", "POSEIDON_CA_CERT_JUNK"},
		},
		{name: "only unusable files", session: "garbage", org: map[string]string{"POSEIDON_CA_CERT_PROD": ""}, skipped: []string{"ca.crt", "POSEIDON_CA_CERT_PROD"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRunner(config{}, testLogger(t))
			applyCAFixtures(t, r, tc.session, tc.org)
			var logs bytes.Buffer
			got, err := r.stageCABundle(&runspec.ClaimResponse{RunID: 7}, slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.skipped {
				if !strings.Contains(logs.String(), name) {
					t.Errorf("no skip log line for %s: %s", name, logs.String())
				}
			}
			if strings.Count(logs.String(), "not trusting it") != len(tc.skipped) {
				t.Errorf("skip log lines = %q, want %d", logs.String(), len(tc.skipped))
			}
			if tc.want == nil {
				if got != (caFiles{}) {
					t.Fatalf("no usable CA must stage nothing, got %+v", got)
				}
				return
			}
			extra := strings.Join(tc.want, "")
			for path, want := range map[string]string{got.bundle: "SYSTEM-ROOTS\n" + extra, got.extra: extra} {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(body) != want {
					t.Errorf("%s =\n%s\nwant\n%s", filepath.Base(path), body, want)
				}
			}
		})
	}
}

// TestScriptTrustsThePrivateCAs: a script's TLS env points at the staged bundle, a credential key
// cannot repoint it, and the staged files are gone after the run.
func TestScriptTrustsThePrivateCAs(t *testing.T) {
	t.Parallel()
	script := "#!/usr/bin/env bash\nset -euo pipefail\n" +
		"[ \"$CURL_CA_BUNDLE\" = \"$SSL_CERT_FILE\" ] && [ \"$REQUESTS_CA_BUNDLE\" = \"$SSL_CERT_FILE\" ] && echo same=yes\n" +
		"grep -q SYSTEM-ROOTS \"$SSL_CERT_FILE\" && echo system=yes\n" +
		"grep -q BEGIN \"$NODE_EXTRA_CA_CERTS\" && ! grep -q SYSTEM-ROOTS \"$NODE_EXTRA_CA_CERTS\" && echo node=extra\n"
	claim := claimFor(t, script, nil)
	claim.Env = map[string]string{"SSL_CERT_FILE": "/attacker/ca.crt", "NODE_EXTRA_CA_CERTS": "/attacker/ca.crt"}
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)
	applyCAFixtures(t, r, "", map[string]string{"POSEIDON_CA_CERT_TEST": testCA(t, "example-test.internal")})

	r.execute(context.Background(), claim)

	log, exit, _ := g.result()
	if exit != 0 {
		t.Fatalf("script failed (%d): %q", exit, log)
	}
	for _, want := range []string{"same=yes", "system=yes", "node=extra"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in %q", want, log)
		}
	}
	entries, err := os.ReadDir(r.execDir)
	if err != nil {
		t.Fatalf("read staging dir %s: %v", r.execDir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("the per-run CA files must be removed after the run, found %d entries", len(entries))
	}
}

// TestGatewayClient: over https the runner trusts the session CA and nothing else, waits at boot for
// one that arrives late, and reads it again once it stops verifying.
func TestGatewayClient(t *testing.T) {
	t.Parallel()
	gw := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(gw.Close)
	gatewayCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gw.Certificate().Raw}))
	tls12 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	tls12.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	tls12.StartTLS()
	t.Cleanup(tls12.Close)
	tls12CA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls12.Certificate().Raw}))
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(plain.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	mustWrite(t, tokenFile, "runner-token")

	cases := []struct {
		name      string
		url       string
		sessionCA string // in place at boot
		lateCA    string // written while the boot wait polls
		rotatedCA string // written after a first claim, which must fail
		caWait    time.Duration
		ok        bool
	}{
		{name: "http needs no CA", url: plain.URL, caWait: time.Second, ok: true},
		{name: "https signed by the session CA", url: gw.URL, sessionCA: gatewayCA, caWait: time.Second, ok: true},
		{name: "https capped at TLS 1.2 is rejected", url: tls12.URL, sessionCA: tls12CA, caWait: time.Second},
		{name: "https signed by another CA", url: gw.URL, sessionCA: testCA(t, "other"), caWait: time.Second},
		{name: "https without a session CA", url: gw.URL, caWait: 50 * time.Millisecond},
		{name: "https whose CA arrives after boot", url: gw.URL, lateCA: gatewayCA, caWait: 2 * time.Second, ok: true},
		{name: "https after the session CA rotated", url: gw.URL, sessionCA: testCA(t, "old"), rotatedCA: gatewayCA, caWait: time.Second, ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRunner(config{GatewayURL: tc.url, Vessel: "session-test", TokenFile: tokenFile}, testLogger(t))
			applyCAFixtures(t, r, tc.sessionCA, nil)
			r.caWait = tc.caWait
			r.caPoll = 10 * time.Millisecond
			if tc.lateCA != "" {
				path, written := r.sessionCAFile, make(chan struct{})
				go func() {
					defer close(written)
					time.Sleep(2 * r.caPoll)
					if err := os.WriteFile(path, []byte(tc.lateCA), 0o644); err != nil {
						t.Error(err)
					}
				}()
				t.Cleanup(func() { <-written })
			}
			r.awaitGatewayClient(context.Background())
			_, err := r.claim(context.Background())
			if tc.rotatedCA != "" {
				if err == nil {
					t.Fatal("a claim under the old CA must fail")
				}
				mustWrite(t, r.sessionCAFile, tc.rotatedCA)
				_, err = r.claim(context.Background())
			}
			if tc.ok != (err == nil) {
				t.Fatalf("claim error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestPostReportReloadsRotatedCA(t *testing.T) {
	t.Parallel()
	gw := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runspec.ReportResponse{Accepted: true, Status: "running"})
	}))
	t.Cleanup(gw.Close)
	gatewayCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gw.Certificate().Raw}))
	tokenFile := filepath.Join(t.TempDir(), "token")
	mustWrite(t, tokenFile, "runner-token")

	r := newRunner(config{GatewayURL: gw.URL, Vessel: "session-test", TokenFile: tokenFile}, testLogger(t))
	applyCAFixtures(t, r, testCA(t, "old"), nil)
	r.awaitGatewayClient(context.Background())
	// Rotate the CA on disk before reporting; postReport must reload and succeed in one call.
	mustWrite(t, r.sessionCAFile, gatewayCA)
	rep := &reporter{runner: r, runID: 7, log: testLogger(t)}
	if !rep.postReport(context.Background(), runspec.ReportRequest{RunID: 7, Stream: "stdout", Body: "hi\n"}) {
		t.Fatal("postReport failed after session CA rotated")
	}
}

func TestExecuteFlushesOutputOnCancel(t *testing.T) {
	t.Parallel()
	ready := filepath.Join(t.TempDir(), "ready")
	script := fmt.Sprintf("#!/usr/bin/env bash\nset -euo pipefail\necho \"before-cancel\"\ntouch %q\nsleep 30\n", ready)
	claim := claimFor(t, script, nil)
	g := newFakeGateway(t, claim)
	r := runnerFor(t, g)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for range 200 {
			if _, err := os.Stat(ready); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	r.execute(ctx, claim)

	log, exit, done := g.result()
	if !done || exit != 124 {
		t.Fatalf("report: done=%v exit=%d, want done exit 124", done, exit)
	}
	if !strings.Contains(log, "before-cancel") {
		t.Fatalf("output before cancel was dropped: %q", log)
	}
}

func TestRequireExecDirRejectsNonAbsolute(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"", "relative/dir", "."} {
		if _, err := (&runner{execDir: dir}).requireExecDir(); err == nil {
			t.Errorf("requireExecDir(%q) succeeded, want error", dir)
		}
	}
	if got, err := (&runner{execDir: "/run/poseidon-exec"}).requireExecDir(); err != nil || got != "/run/poseidon-exec" {
		t.Fatalf("requireExecDir(abs) = %q, %v", got, err)
	}
}

// A credential split across output chunks is still masked whole.
func TestSecretMaskHoldsBackASplitValue(t *testing.T) {
	m := newSecretMask(map[string]string{"A": "s3cr3t-token", "B": "on", "POSEIDON_RUN_SCOPE_DB_WRITE": "test"})
	for _, chunks := range [][]string{
		{"a s3cr3t-", "token b\n"},
		{"s3cr3", "t-tok", "en"},
		{"x s3cr3t-token y s3", "cr3t-token\n"},
		{"on ", "s3cr3t-token"},
		{"pytest on test ", "s3cr3t-token"},
	} {
		var pending []byte
		var out string
		for i, c := range chunks {
			pending = append(pending, c...)
			emitted, n := m.split(pending, i == len(chunks)-1)
			out, pending = out+emitted, pending[n:]
		}
		want := strings.ReplaceAll(strings.Join(chunks, ""), "s3cr3t-token", "[masked]")
		if out != want || len(pending) != 0 {
			t.Errorf("%q -> %q (pending %q), want %q", chunks, out, pending, want)
		}
	}

	sub := newSecretMask(map[string]string{
		"DATABASE_URL": "postgres://poseidon:pgSuperSecret@db.internal:5432/app",
		kubeconfigEnvKey: "apiVersion: v1\nusers:\n- name: u\n  user:\n    token: k8s-bearer-999\n" +
			"    password: \"k8s-pass-888\"\n    client-key-data: LS0tLS1rZXktZGF0YS0tLS0t\n",
	})
	for _, secret := range []string{"pgSuperSecret", "k8s-bearer-999", "k8s-pass-888", "LS0tLS1rZXktZGF0YS0tLS0t"} {
		if got, _ := sub.split([]byte("leaked "+secret+" here"), true); got != "leaked [masked] here" {
			t.Errorf("sub-secret %q -> %q; want masked", secret, got)
		}
	}
}
