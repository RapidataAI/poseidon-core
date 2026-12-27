// Command poseidon-runner executes scripts a human has approved for a Vessel
// (docs/design/write-access.md). It runs as a sidecar in the vessel pod, or with --run in a
// pod of its own, sharing the session volume with the agent container at the same /data path — so an
// approved script sees the repo the agent just cloned and the CSV it just
// produced, at the paths the agent used.
//
// What makes it safe to hand this process a write credential when the agent
// beside it cannot be trusted with one:
//
//   - It holds NO credential at rest. Its own environment has a gateway URL, and its one token is a
//     pod-bound ServiceAccount token; every write credential arrives per-run in a claim response and
//     is gone when the child process exits.
//   - It executes only bytes the gateway hands it, and it re-hashes them against
//     the grant before running. A post-approval edit of the file in the PVC
//     yields a refusal, not a run.
//   - It runs from a copy under a tmpfs the agent cannot write, with a fixed PATH
//     that contains no PVC directory — so the script that runs is the script that
//     was reviewed, not something a $PATH shim replaced.
//   - Its one control input is a payload-less signal (SIGUSR1, the operator's nudge); it fetches
//     everything else from the gateway, and only a run's configured connectors listen, on loopback.
//   - It opens the run's log mirror on the session volume through no symlink and only as a
//     regular file, and creates every file it stages in its tmpfs exclusively.
//
// It holds live write credentials, so its dependencies are part of its threat model: anything
// that exports, listens or dials belongs in a separate configured connector binary.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const (
	// claimRetries bounds how often a FAILED claim call (a gateway hiccup, not a
	// 204) is retried before the drain gives up. Bounded, because an unclaimed
	// started run is already backstopped twice — the next nudge re-drains, and
	// the gateway sweeper fails any run whose report never comes — while an
	// unbounded retry here would just be the poll loop sneaking back in.
	claimRetries = 5

	// claimRetryDelay spaces those retries.
	claimRetryDelay = 2 * time.Second

	// flushInterval bounds how long output sits in the buffer before being
	// streamed. A long run must be observable while it runs, not a black box that
	// reveals everything at the end.
	flushInterval = 2 * time.Second

	// httpTimeout bounds one gateway call.
	httpTimeout = 30 * time.Second

	// claimPatience is how long a run pod keeps claiming through a gateway outage or restart.
	claimPatience = 2 * time.Minute

	// gatewayCAWait bounds the boot drain's wait for an https gateway's session CA, which
	// cert-manager and the kubelet may deliver after the pod starts; gatewayCAPoll spaces the checks.
	gatewayCAWait = 3 * time.Minute
	gatewayCAPoll = 250 * time.Millisecond

	// fixedPath is the PATH an approved script runs with. It deliberately excludes
	// every /data directory — a PVC entry would let the agent shadow `mongosh` (or
	// anything else the reviewer read) with its own executable after approval.
	// /opt/poseidon/bin is the read-only platform mount (poseidon-api).
	fixedPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/poseidon/bin"
)

// execDir is where an approved script is staged before execution. It MUST stay
// inside the runner's own container: that is what stops the agent swapping the
// bytes between the hash check and exec. Overridable via POSEIDON_RUN_EXEC_DIR
// only because the operator owns this container's environment (the agent cannot
// reach it) and a local run or a test needs a writable path — pointing it at the
// session volume would forfeit the guarantee.
var execDir = runspec.ExecDir

// The default CA files a run's trust bundle is built from.
const (
	sessionCAFile  = runspec.SessionCAFile
	orgCADir       = runspec.OrgCADir
	systemCABundle = "/etc/ssl/certs/ca-certificates.crt"
)

func main() {
	log := obs.Logger("poseidon-runner")
	logs, err := obs.SetupLogs(context.Background(), "poseidon-runner")
	if err != nil {
		log.Warn("runner: OTLP log export off", "err", err)
	}
	code := run(log)
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = logs.Shutdown(flushCtx)
	cancel()
	os.Exit(code)
}

func run(log *slog.Logger) int {
	runID := flag.Int64("run", 0, "execute this one run in its own pod, then exit")
	flag.Parse()
	cfg, err := loadConfig(*runID)
	if err != nil {
		log.Error("runner: refusing to start", "err", err)
		return 1
	}
	log.Info("poseidon runner started",
		"vessel", cfg.Vessel, "run", cfg.RunID, "gateway", cfg.GatewayURL)

	if dir := strings.TrimSpace(os.Getenv("POSEIDON_RUN_EXEC_DIR")); dir != "" {
		if !filepath.IsAbs(dir) {
			log.Error("runner: refusing to start", "err", fmt.Errorf("POSEIDON_RUN_EXEC_DIR must be an absolute path: %q", dir))
			return 1
		}
		execDir = dir
		log.Info("staging approved scripts in an overridden directory", "dir", dir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := newRunner(cfg, log)
	if cfg.RunID > 0 {
		if err := r.once(ctx); err != nil {
			log.Error("runner: the run did not execute", "err", err)
			return 1
		}
		return 0
	}
	r.loop(ctx)
	log.Info("poseidon runner stopped")
	return 0
}

// config is the runner's whole environment: where the gateway is, who it is, and
// the file holding the one token that authenticates it. Notably absent is anything
// a script could use to write — those arrive per run.
type config struct {
	GatewayURL string
	// RunID is the one run a run pod executes (--run); 0 for a vessel's runner sidecar.
	RunID int64
	// Vessel is the sidecar's own vessel. A run pod names none: its token alone says which run it is.
	Vessel    string
	TokenFile string
}

func loadConfig(runID int64) (config, error) {
	cfg := config{
		GatewayURL: strings.TrimRight(os.Getenv("POSEIDON_GATEWAY_URL"), "/"),
		RunID:      runID,
		TokenFile:  runspec.RunnerTokenFile,
	}
	if runID == 0 {
		cfg.Vessel = os.Getenv("POSEIDON_VESSEL_NAME")
	}
	var missing []string
	if cfg.GatewayURL == "" {
		missing = append(missing, "POSEIDON_GATEWAY_URL")
	}
	if cfg.Vessel == "" && runID == 0 {
		missing = append(missing, "POSEIDON_VESSEL_NAME")
	}
	if len(missing) > 0 {
		return cfg, fmt.Errorf("missing required env: %s", strings.Join(missing, ", "))
	}
	return cfg, nil
}

type runner struct {
	cfg config
	log *slog.Logger
	// httpMu guards http so claim and concurrent reporters can reload it on CA rotation.
	httpMu         sync.Mutex
	http           *http.Client
	heartbeat      time.Duration
	caWait         time.Duration
	caPoll         time.Duration
	claimPatience  time.Duration
	execDir        string
	sessionCAFile  string
	orgCADir       string
	systemCABundle string
}

func newRunner(cfg config, log *slog.Logger) *runner {
	return &runner{
		cfg:            cfg,
		log:            log,
		heartbeat:      runspec.HeartbeatInterval,
		caWait:         gatewayCAWait,
		caPoll:         gatewayCAPoll,
		claimPatience:  claimPatience,
		execDir:        execDir,
		sessionCAFile:  sessionCAFile,
		orgCADir:       orgCADir,
		systemCABundle: systemCABundle,
	}
}

func (r *runner) requireExecDir() (string, error) {
	if r.execDir == "" || !filepath.IsAbs(r.execDir) {
		return "", fmt.Errorf("invalid staging directory %q", r.execDir)
	}
	return r.execDir, nil
}

func (r *runner) gatewayHTTP() (*http.Client, error) {
	r.httpMu.Lock()
	defer r.httpMu.Unlock()
	if r.http == nil {
		c, err := r.gatewayClient()
		if err != nil {
			return nil, err
		}
		r.http = c
	}
	return r.http, nil
}

func (r *runner) reloadGatewayHTTP(stale *http.Client) (*http.Client, error) {
	r.httpMu.Lock()
	defer r.httpMu.Unlock()
	if r.http != nil && r.http != stale {
		return r.http, nil
	}
	c, err := r.gatewayClient()
	if err != nil {
		r.http = nil
		return nil, err
	}
	r.http = c
	return c, nil
}

// doGateway posts JSON to path, reloading the session CA once if TLS verification fails.
func (r *runner) doGateway(ctx context.Context, path string, body []byte) (*http.Response, error) {
	c, err := r.gatewayHTTP()
	if err != nil {
		return nil, err
	}
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.GatewayURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if err := r.authorize(req); err != nil {
			return nil, err
		}
		resp, err := c.Do(req)
		if err == nil {
			return resp, nil
		}
		if _, untrusted := errors.AsType[*tls.CertificateVerificationError](err); !untrusted || attempt == 1 {
			return nil, err
		}
		if c, err = r.reloadGatewayHTTP(c); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("unreachable")
}

// gatewayClient is the runner's client for gatewayURL. Over https it trusts the session CA alone,
// read here rather than at startup because cert-manager may write it after the pod starts.
func (r *runner) gatewayClient() (*http.Client, error) {
	if !strings.HasPrefix(r.cfg.GatewayURL, "https://") {
		return &http.Client{Timeout: httpTimeout}, nil
	}
	raw, err := os.ReadFile(r.sessionCAFile)
	if err != nil {
		return nil, fmt.Errorf("the gateway URL is https, but its CA is unreadable: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("the gateway URL is https, but %s holds no certificate", r.sessionCAFile)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
	return &http.Client{Timeout: httpTimeout, Transport: transport}, nil
}

// loop executes work on demand until the context is cancelled: one catch-up
// drain at boot, then one drain per SIGUSR1 nudge from the operator. There is
// no ticker — the poll it replaced burned a request every 2s per vessel to ask
// a question the operator already knows the answer to, and (because its claim
// was a plain read) would re-execute a run whose completion report never
// reached the gateway.
//
// The boot drain is the recovery path the nudge can't cover: a dispatch is
// dropped when this container wasn't up to hear it (pod recreation, a sidecar
// crash), and claiming once at startup collects exactly that work. The nudge
// channel is buffered, so a signal landing mid-drain starts another drain
// rather than being lost; a nudge with nothing behind it just hears 204,
// because the gateway's claim is consuming.
func (r *runner) loop(ctx context.Context) {
	nudge := make(chan os.Signal, 1)
	signal.Notify(nudge, syscall.SIGUSR1)
	defer signal.Stop(nudge)

	r.awaitGatewayClient(ctx)
	r.drain(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-nudge:
			r.drain(ctx)
		}
	}
}

// awaitGatewayClient builds the client before the boot drain, waiting up to caWait for the session
// CA; a nudge meanwhile stays buffered. On timeout the drain's claims report the missing CA.
func (r *runner) awaitGatewayClient(ctx context.Context) {
	poll := r.caPoll
	if poll <= 0 {
		poll = gatewayCAPoll
	}
	deadline := time.Now().Add(r.caWait)
	for {
		_, err := r.gatewayHTTP()
		if err == nil {
			return
		}
		if !time.Now().Before(deadline) {
			r.log.Warn("runner: no gateway client at boot", "err", err, "waited", r.caWait)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

// once claims the run of a run pod, executes and reports it. A claim the gateway refuses (4xx) is final;
// an unreachable or failing gateway is retried for claimPatience.
func (r *runner) once(ctx context.Context) error {
	r.awaitGatewayClient(ctx)
	deadline := time.Now().Add(r.claimPatience)
	for attempt := 1; ; attempt++ {
		claim, err := r.claim(ctx)
		switch {
		case err == nil && claim == nil:
			return errors.New("the gateway has no run to hand over")
		case err == nil:
			r.execute(ctx, claim)
			return nil
		}
		var refused *claimRefused
		if (errors.As(err, &refused) && refused.status < http.StatusInternalServerError) || !time.Now().Before(deadline) {
			return err
		}
		r.log.Warn("runner: claim failed", "err", err, "attempt", attempt)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(claimRetryDelay):
		}
	}
}

// claimRefused is a claim the gateway answered with an error status.
type claimRefused struct {
	status int
	msg    string
}

func (e *claimRefused) Error() string { return fmt.Sprintf("claim: %d: %s", e.status, e.msg) }

// drain claims and executes until the gateway reports nothing to do. One run at
// a time by construction: the next claim happens only after execute returns, so
// a slow script can never have a second one started underneath it by a racing
// trigger. A failed claim call is retried a few times (a gateway hiccup must
// not eat a dispatch), then abandoned to the next nudge or the sweeper.
func (r *runner) drain(ctx context.Context) {
	failures := 0
	for ctx.Err() == nil {
		claim, err := r.claim(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			failures++
			r.log.Warn("runner: claim failed", "err", err, "attempt", failures)
			if failures >= claimRetries {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(claimRetryDelay):
			}
			continue
		}
		if claim == nil {
			return // nothing (left) to do
		}
		failures = 0
		r.execute(ctx, claim)
	}
}

// claim asks the gateway for work. A 204 means idle, which is not an error.
func (r *runner) claim(ctx context.Context) (*runspec.ClaimResponse, error) {
	body, _ := json.Marshal(runspec.ClaimRequest{RunID: r.cfg.RunID, Vessel: r.cfg.Vessel})
	resp, err := r.doGateway(ctx, "/runner/claim", body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &claimRefused{status: resp.StatusCode, msg: strings.TrimSpace(string(msg))}
	}
	var claim runspec.ClaimResponse
	if err := json.NewDecoder(resp.Body).Decode(&claim); err != nil {
		return nil, fmt.Errorf("claim: decode: %w", err)
	}
	if claim.RunID <= 0 {
		return nil, errors.New("claim: response has no run id")
	}
	return &claim, nil
}

// execute verifies, runs, and reports one claimed run. Every exit path reports a
// terminal status: a run the gateway believes is executing must never be left
// hanging by this process, because the session is waiting on the answer.
func (r *runner) execute(ctx context.Context, claim *runspec.ClaimResponse) {
	log := r.log.With("run", claim.RunID)
	log.Info("executing approved run",
		"sha256", claim.SHA256, "capabilities", claim.Capabilities,
		"credentialKeys", len(claim.Env), "stallSeconds", claim.StallSeconds,
		"maxSeconds", claim.MaxSeconds, "deadlineSeconds", claim.DeadlineSeconds)

	rep := &reporter{runner: r, runID: claim.RunID, log: log, secrets: newSecretMask(claim.Env)}
	// Mirror output to the session volume so the agent reads the log as a file. Best-effort: losing
	// it, as to a planted symlink, must not fail the run; the gateway's copy is the audit record.
	if f, err := openMirror(claim.LogPath); err != nil {
		log.Warn("runner: could not open the session-volume log mirror", "path", claim.LogPath, "err", err)
	} else {
		rep.mirror = f
		defer func() { _ = f.Close() }()
	}

	if err := runspec.VerifyClaimHash(claim); err != nil {
		msg := fmt.Sprintf("refusing to run: %v. "+
			"The approval is bound to exact bytes; propose the current script for a fresh review.\n", err)
		log.Error("runner: hash verification failed — refusing", "granted", claim.SHA256, "err", err)
		rep.write(ctx, "stderr", msg)
		rep.finish(ctx, 125)
		return
	}

	// Re-run the structural lint in the process that actually executes. The
	// gateway linted at propose time; doing it again here means the guarantees
	// (bash, strict mode, no NUL) are enforced by the thing running the bytes.
	if err := runspec.Lint(claim.Script, claim.Args); err != nil {
		log.Error("runner: approved script failed lint — refusing", "err", err)
		rep.write(ctx, "stderr", "refusing to run: "+err.Error()+"\n")
		rep.finish(ctx, 126)
		return
	}

	path, err := r.stageScript(claim)
	if err != nil {
		log.Error("runner: staging failed", "err", err)
		rep.write(ctx, "stderr", "could not stage the approved script: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	defer func() { _ = os.Remove(path) }()
	// The cwd, also HOME, is an empty per-run dir in the runner's own /tmp: a planted json.py, .gitconfig or
	// ~/.local sitecustomize, from the agent or an earlier run, would run inside the approved script's tools.
	cwd, err := os.MkdirTemp("", fmt.Sprintf("run-%d-cwd-", claim.RunID))
	if err != nil {
		log.Error("runner: creating the run's working directory failed", "err", err)
		rep.write(ctx, "stderr", "could not create the run's working directory: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	defer func() { _ = os.RemoveAll(cwd) }()

	lim := limitsFor(claim)
	ceilingCtx, cancelCeiling := context.WithTimeout(ctx, lim.max)
	defer cancelCeiling()
	runCtx, cancel := context.WithCancelCause(ceilingCtx)
	defer cancel(nil)

	// A kubeconfig is credential material that kubectl can only consume as a FILE,
	// so materialize it before building the environment. Without this the granted
	// k8s:rollout credential would sit unused in an env var and kubectl would fall
	// through to whatever ambient config it finds — a script that looks authorized
	// and silently is not.
	kubeconfig, err := r.stageKubeconfig(claim)
	if err != nil {
		log.Error("runner: staging the kubeconfig failed", "err", err)
		rep.write(ctx, "stderr", "could not stage the approved kubeconfig: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	if kubeconfig != "" {
		defer func() { _ = os.Remove(kubeconfig) }()
	}

	// The agent shell trusts the private CAs via the entrypoint's bundle; a script must see the
	// same trust, or a TLS hop to a host on a private CA fails here alone.
	cas, err := r.stageCABundle(claim, log)
	if err != nil {
		log.Error("runner: staging the CA bundle failed", "err", err)
		rep.write(ctx, "stderr", "could not stage the internal CA bundle: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	if cas.bundle != "" {
		defer func() { _ = os.Remove(cas.bundle); _ = os.Remove(cas.extra) }()
	}

	// Start any data-driven connectors required by this run's connectorKeys or capabilities.
	conns, err := startConnectors(claim, cas, log)
	if err != nil {
		log.Error("runner: starting connectors failed", "err", err)
		rep.write(ctx, "stderr", "could not start the run's connector: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	defer conns.stop()
	rep.secrets = newSecretMask(mergeConnectorEnv(claim.Env, conns))

	cmd := exec.CommandContext(runCtx, "/bin/bash", append([]string{path}, claim.Args...)...)
	cmd.Dir = cwd
	cmd.Env = buildEnv(claim, cwd, kubeconfig, cas, conns)
	// Kill the whole process group on timeout: a script that backgrounded a child
	// must not outlive the deadline the grant was approved under.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		rep.write(ctx, "stderr", "could not attach stdout: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		rep.write(ctx, "stderr", "could not attach stderr: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}

	started := time.Now()
	if err := cmd.Start(); err != nil {
		rep.write(ctx, "stderr", "could not start the script: "+err.Error()+"\n")
		rep.finish(ctx, 127)
		return
	}
	rep.scriptStarted = true
	rep.touch()
	watchDone, watchExited := make(chan struct{}), make(chan struct{})
	go func() { defer close(watchExited); rep.watch(ctx, lim.stall, cancel, watchDone) }()

	// Keep flushing tail output for up to 10s if the pod receives SIGTERM mid-run.
	drainCtx, cancelDrain := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelDrain()
	stopDrain := context.AfterFunc(ctx, func() {
		t := time.AfterFunc(10*time.Second, cancelDrain)
		context.AfterFunc(drainCtx, func() { t.Stop() })
	})
	defer stopDrain()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); rep.pump(drainCtx, "stdout", stdout) }()
	go func() { defer wg.Done(); rep.pump(drainCtx, "stderr", stderr) }()
	wg.Wait()

	exitCode := 0
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			exitCode = ee.ExitCode()
			if exitCode < 0 {
				// Killed by a signal — the timeout path, most often.
				exitCode = 124
			}
		default:
			exitCode = 1
		}
	}
	close(watchDone)
	<-watchExited

	noteCtx, noteCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer noteCancel()
	switch cause := context.Cause(runCtx); {
	case errors.Is(cause, errStalled):
		rep.write(noteCtx, "stderr", fmt.Sprintf(
			"\nrun printed nothing for %s and was killed as wedged. Whatever it had already done is done — "+
				"check the log above and the data before re-running.\n", lim.stall))
		exitCode = 124
	case errors.Is(cause, context.DeadlineExceeded):
		rep.write(noteCtx, "stderr", fmt.Sprintf(
			"\nrun exceeded its %s wall clock and was killed. Whatever it had already done is done — "+
				"check the log above and the data before re-running.\n", lim.max))
		exitCode = 124
	}

	log.Info("run finished", "exit", exitCode, "duration", time.Since(started).Round(time.Millisecond))
	reportCtx, reportCancel := context.WithTimeout(context.WithoutCancel(ctx), httpTimeout)
	defer reportCancel()
	rep.finish(reportCtx, exitCode)
}

var errStalled = errors.New("no output within the stall timeout")

type limits struct {
	stall time.Duration // 0: no stall check
	max   time.Duration
}

func limitsFor(claim *runspec.ClaimResponse) limits {
	if claim.StallSeconds <= 0 {
		deadline := claim.DeadlineSeconds
		if deadline <= 0 {
			deadline = runspec.DefaultTimeoutSeconds
		}
		return limits{max: time.Duration(deadline) * time.Second}
	}
	maxSeconds := claim.MaxSeconds
	if maxSeconds <= 0 {
		maxSeconds = runspec.MaxRunSeconds
	}
	return limits{stall: time.Duration(claim.StallSeconds) * time.Second, max: time.Duration(maxSeconds) * time.Second}
}

// stageScript writes the approved bytes into a tmpfs the agent cannot reach and
// returns the path. Mode 0500: readable and executable by the runner alone.
func (r *runner) stageScript(claim *runspec.ClaimResponse) (string, error) {
	dir, err := r.requireExecDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("run-%d.sh", claim.RunID))
	if err := writeExclusive(path, []byte(claim.Script), 0o500); err != nil {
		return "", err
	}
	return path, nil
}

func isDeniedEnvKey(k string) bool {
	return runspec.IsForbiddenRunEnvKey(k)
}

// buildEnv assembles the script's environment: a fixed PATH, the per-run
// credentials, and enough context for a script to describe itself in its own
// output. Nothing is inherited from the runner's own environment.
func buildEnv(claim *runspec.ClaimResponse, home, kubeconfigPath string, cas caFiles, conns *connectorSet) []string {
	env := make([]string, 0, 8+len(claim.Env))
	env = append(env,
		"PATH="+fixedPath,
		"HOME="+home,
		"SHELL=/bin/bash",
		"LC_ALL=C.UTF-8",
		fmt.Sprintf("POSEIDON_RUN_ID=%d", claim.RunID),
		"POSEIDON_RUN_SHA256="+claim.SHA256,
		"POSEIDON_RUN_CAPABILITIES="+strings.Join(claim.Capabilities, ","),
		"DATA_DIR="+runspec.DataDir,
	)
	if kubeconfigPath != "" {
		env = append(env, "KUBECONFIG="+kubeconfigPath)
	}
	if cas.bundle != "" {
		env = append(env,
			"SSL_CERT_FILE="+cas.bundle,
			"CURL_CA_BUNDLE="+cas.bundle,
			"REQUESTS_CA_BUNDLE="+cas.bundle,
			"NODE_EXTRA_CA_CERTS="+cas.extra,
		)
	}
	for k, v := range claim.Env {
		if isDeniedEnvKey(k) || strings.EqualFold(k, "KUBECONFIG") || k == kubeconfigEnvKey {
			continue
		}
		if conns != nil && conns.stripKeys[k] {
			continue
		}
		env = append(env, k+"="+v)
	}
	if conns != nil {
		env = append(env, conns.env...)
	}
	return env
}

// kubeconfigEnvKey is the credential key the k8s:rollout capability declares (see
// gateway/modules/write-runs/runs/capabilities.go). Its value is a whole kubeconfig
// document, not a scalar.
const kubeconfigEnvKey = "POSEIDON_RUN_KUBECONFIG"

// stageKubeconfig writes a granted kubeconfig into the runner's own staging tmpfs
// and returns its path, or "" when the run was not granted one.
//
// Mode 0400 and inside the runner container: same posture as the script itself, so
// the agent can neither read the credential nor swap it for another cluster's.
func (r *runner) stageKubeconfig(claim *runspec.ClaimResponse) (string, error) {
	raw, ok := claim.Env[kubeconfigEnvKey]
	if !ok || strings.TrimSpace(raw) == "" {
		return "", nil
	}
	dir, err := r.requireExecDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("kubeconfig-%d.yaml", claim.RunID))
	if err := writeExclusive(path, []byte(raw), 0o400); err != nil {
		return "", err
	}
	return path, nil
}

// caFiles are a run's staged trust: bundle is the system roots plus extra, extra the private CAs
// alone (NODE_EXTRA_CA_CERTS adds to Node's own roots). Both empty when no private CA is usable.
type caFiles struct{ bundle, extra string }

// stageCABundle trusts the session CA and every file in orgCADir, as the entrypoint does for the
// agent. A malformed PEM stops openssl loading every cert after it, so only re-encoded certs go in.
func (r *runner) stageCABundle(claim *runspec.ClaimResponse, log *slog.Logger) (caFiles, error) {
	sources := []string{r.sessionCAFile}
	entries, err := os.ReadDir(r.orgCADir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return caFiles{}, err
	}
	for _, e := range entries {
		// A Secret volume's ..data and timestamped dirs; the keys are symlinks into them.
		if !strings.HasPrefix(e.Name(), ".") {
			sources = append(sources, filepath.Join(r.orgCADir, e.Name()))
		}
	}

	var extra []byte
	for _, src := range sources {
		raw, err := os.ReadFile(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return caFiles{}, err
		}
		certs := pemCertificates(raw)
		if len(certs) == 0 {
			log.Warn("runner: CA file is empty or not a PEM certificate; not trusting it", "path", src)
			continue
		}
		extra = append(extra, certs...)
	}
	if len(extra) == 0 {
		return caFiles{}, nil
	}

	system, err := os.ReadFile(r.systemCABundle)
	if err != nil {
		return caFiles{}, err
	}
	dir, err := r.requireExecDir()
	if err != nil {
		return caFiles{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return caFiles{}, err
	}
	bundle := make([]byte, 0, len(system)+len(extra)+1)
	bundle = append(bundle, system...)
	if len(system) > 0 && system[len(system)-1] != '\n' {
		bundle = append(bundle, '\n')
	}
	bundle = append(bundle, extra...)
	files := caFiles{
		bundle: filepath.Join(dir, fmt.Sprintf("ca-bundle-%d.crt", claim.RunID)),
		extra:  filepath.Join(dir, fmt.Sprintf("ca-extra-%d.crt", claim.RunID)),
	}
	if err := writeExclusive(files.bundle, bundle, 0o400); err != nil {
		return caFiles{}, err
	}
	if err := writeExclusive(files.extra, extra, 0o400); err != nil {
		_ = os.Remove(files.bundle)
		return caFiles{}, err
	}
	return files, nil
}

// pemCertificates re-encodes every CERTIFICATE block in raw that parses as X.509.
func pemCertificates(raw []byte) []byte {
	var out []byte
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return out
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err == nil {
			out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})...)
		}
	}
}

// authorize attaches the runner's token as the kubelet last wrote it: the token is what lets the
// runner, and not the agent, obtain write credentials.
func (r *runner) authorize(req *http.Request) error {
	raw, err := os.ReadFile(r.cfg.TokenFile)
	if err != nil {
		return fmt.Errorf("read the runner token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return fmt.Errorf("the runner token %s is empty", r.cfg.TokenFile)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if r.cfg.Vessel != "" {
		req.Header.Set("X-Poseidon-Vessel", r.cfg.Vessel)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(runspec.RunnerProtoHeader, strconv.Itoa(runspec.RunnerProto))
	return nil
}

// reporter streams one run's output to the gateway (the audit record) and mirrors
// it into the session volume (the agent's convenience copy).
type reporter struct {
	runner  *runner
	runID   int64
	log     *slog.Logger
	mirror  *os.File
	secrets *secretMask
	// scriptStarted is false until the approved script's process starts; a finish before then is setup's.
	scriptStarted bool

	mu      sync.Mutex
	written int
	// stopped is set once the gateway declines a chunk (the run already
	// terminated), so the runner stops streaming instead of retrying forever.
	stopped bool
	// truncated is set once the per-run log budget is spent; the process keeps
	// running but output is no longer forwarded, and the log says so.
	truncated bool

	// lastOutput is when the script last printed, counted before truncation so a
	// run past its log budget is not mistaken for a wedged one.
	lastOutput atomic.Int64
}

func (rp *reporter) touch() { rp.lastOutput.Store(time.Now().UnixNano()) }

// watch heartbeats the gateway while the script runs and kills it once it has
// been silent for stall. It returns when done closes.
func (rp *reporter) watch(
	ctx context.Context, stall time.Duration, kill context.CancelCauseFunc, done <-chan struct{},
) {
	check := time.Second
	if stall > 0 && stall/4 < check {
		check = stall / 4
	}
	ticker := time.NewTicker(check)
	defer ticker.Stop()
	rp.heartbeat(ctx)
	lastBeat := time.Now()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if stall > 0 && now.Sub(time.Unix(0, rp.lastOutput.Load())) >= stall {
				kill(errStalled)
			}
			if now.Sub(lastBeat) >= rp.runner.heartbeat {
				rp.heartbeat(ctx)
				lastBeat = now
			}
		}
	}
}

func (rp *reporter) heartbeat(ctx context.Context) {
	rp.postReport(ctx, runspec.ReportRequest{RunID: rp.runID, Vessel: rp.runner.cfg.Vessel, Heartbeat: true})
}

// pump reads one stream and forwards it in chunks, flushing on size or on the
// flush interval so a long-running script stays observable.
func (rp *reporter) pump(ctx context.Context, stream string, src io.Reader) {
	reader := bufio.NewReader(src)
	buf := make([]byte, 8*1024)
	var pending []byte
	lastFlush := time.Now()

	flush := func(final bool) {
		out, n := rp.secrets.split(pending, final)
		pending = append(pending[:0], pending[n:]...)
		if out == "" {
			return
		}
		rp.write(ctx, stream, out)
		lastFlush = time.Now()
	}

	for {
		n, err := reader.Read(buf)
		if n > 0 {
			rp.touch()
			pending = append(pending, buf[:n]...)
			if len(pending) >= runspec.MaxLogChunkBytes || time.Since(lastFlush) >= flushInterval {
				flush(false)
			}
		}
		if err != nil {
			flush(true)
			return
		}
	}
}

// secretMask hides the claim's credential values in what a run prints: its output is mirrored
// to the agent-readable volume and shown to reviewers.
type secretMask struct {
	values []string // longest first, so a value containing another is masked whole
	hide   *strings.Replacer
}

// mergeConnectorEnv adds what the run's connectors emitted, which the script also sees, to the claim's
// env for masking; keys are prefixed so a connector's key never replaces a claim value.
func mergeConnectorEnv(env map[string]string, conns *connectorSet) map[string]string {
	if conns == nil || len(conns.env) == 0 {
		return env
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	for _, kv := range conns.env {
		if k, v, _ := strings.Cut(kv, "="); looksSecret(k, v) {
			out["connector:"+k] = v
		}
	}
	return out
}

// minUnnamedSecretLen is the shortest connector value masked without a secret-sounding key, so a
// port or loopback host the script prints stays readable.
const minUnnamedSecretLen = 16

func looksSecret(key, value string) bool {
	key = strings.ToUpper(key)
	for _, word := range []string{"PASS", "TOKEN", "SECRET", "KEY", "CREDENTIAL"} {
		if strings.Contains(key, word) {
			return true
		}
	}
	if u, err := url.Parse(value); err == nil && u.User != nil {
		return true
	}
	return len(value) >= minUnnamedSecretLen || strings.Contains(strings.ToLower(value), "password=")
}

// minMaskedLen skips values too short to be a credential, which masking would only garble.
const minMaskedLen = 4

func newSecretMask(env map[string]string) *secretMask {
	m := &secretMask{}
	add := func(s string) {
		if len(s) >= minMaskedLen && !slices.Contains(m.values, s) {
			m.values = append(m.values, s)
		}
	}
	for k, v := range env {
		if strings.HasPrefix(k, "POSEIDON_RUN_SCOPE_") || k == runspec.RunnerConnectorsEnv {
			continue // the granted scope names what the run touched, which reviewers must read
		}
		add(v)
		for _, sub := range extractSubSecrets(v) {
			add(sub)
		}
	}
	slices.SortFunc(m.values, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(m.values))
	for _, v := range m.values {
		pairs = append(pairs, v, "[masked]")
	}
	m.hide = strings.NewReplacer(pairs...)
	return m
}

func extractSubSecrets(v string) []string {
	var out []string
	if u, err := url.Parse(strings.TrimSpace(v)); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && len(pw) >= minMaskedLen {
			out = append(out, pw)
		}
	}
	for line := range strings.SplitSeq(v, "\n") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
		for _, prefix := range []string{"token:", "password:", "client-key-data:"} {
			if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
				val := strings.Trim(strings.TrimSpace(rest), `"'`)
				if len(val) >= 8 {
					out = append(out, val)
				}
			}
		}
	}
	return out
}

// split masks the part of b that can be emitted now and says how many bytes of b it covers. Unless
// final, it holds back a tail where a value may still be completing, so no value is cut in two.
func (m *secretMask) split(b []byte, final bool) (string, int) {
	if m == nil || len(m.values) == 0 {
		return string(b), len(b)
	}
	cut := len(b)
	if !final {
		cut = max(0, len(b)-(len(m.values[0])-1))
		for moved := true; moved; {
			moved = false
			for _, v := range m.values {
				from := max(0, cut-len(v)+1)
				if i := bytes.Index(b[from:], []byte(v)); i >= 0 && from+i < cut {
					cut, moved = from+i, true
				}
			}
		}
	}
	return m.hide.Replace(string(b[:cut])), cut
}

// write forwards one chunk to the gateway and mirrors it locally.
func (rp *reporter) write(ctx context.Context, stream, body string) {
	if body == "" {
		return
	}
	rp.mu.Lock()
	if rp.mirror != nil {
		_, _ = rp.mirror.WriteString(body)
	}
	stopped := rp.stopped
	if rp.written >= runspec.MaxRunLogBytes {
		if !rp.truncated {
			rp.truncated = true
			rp.mu.Unlock()
			rp.postReport(ctx, runspec.ReportRequest{
				RunID: rp.runID, Vessel: rp.runner.cfg.Vessel, Stream: "stderr",
				Body: fmt.Sprintf("\n[poseidon] output exceeded %d bytes; the script keeps running but "+
					"further output is not being recorded. The full stream is in the session log file.\n",
					runspec.MaxRunLogBytes),
			})
			return
		}
		rp.mu.Unlock()
		return
	}
	rp.written += len(body)
	rp.mu.Unlock()

	if stopped {
		return
	}
	rp.postReport(ctx, runspec.ReportRequest{
		RunID: rp.runID, Vessel: rp.runner.cfg.Vessel, Stream: stream, Body: body,
	})
}

// finish closes the run with its exit code, retrying briefly — this is the one
// call that must land, since the session's next turn depends on it.
func (rp *reporter) finish(ctx context.Context, exitCode int) {
	req := runspec.ReportRequest{
		RunID: rp.runID, Vessel: rp.runner.cfg.Vessel, Done: true, ExitCode: exitCode, Setup: !rp.scriptStarted,
	}
	for attempt := range 3 {
		if rp.postReport(ctx, req) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	rp.log.Error("runner: could not report completion; the gateway sweeper will time this run out",
		"exit", exitCode)
}

// postReport sends one report, returning whether the gateway accepted it.
func (rp *reporter) postReport(ctx context.Context, body runspec.ReportRequest) bool {
	payload, err := json.Marshal(body)
	if err != nil {
		return false
	}
	resp, err := rp.runner.doGateway(ctx, "/runner/report", payload)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			rp.log.Warn("runner: report failed", "err", err)
		}
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		rp.log.Warn("runner: report rejected",
			"status", resp.Status, "body", strings.TrimSpace(string(msg)))
		return false
	}
	var ack runspec.ReportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ack); err == nil && !ack.Accepted {
		// The run is already terminal gateway-side. Stop streaming; the exit
		// report has nowhere useful to go either.
		rp.mu.Lock()
		rp.stopped = true
		rp.mu.Unlock()
		rp.log.Info("runner: gateway declined further output", "status", ack.Status)
	}
	return true
}
