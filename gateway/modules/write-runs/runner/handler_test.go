package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/internal/runstest"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

const (
	testScript = "#!/usr/bin/env bash\nset -euo pipefail\necho replaying\n"
	canary     = "s3cr3t-canary-credential"
)

// owners maps a vessel to its current owner; unlisted vessels work for the runs' author.
type owners map[string]string

func (o owners) Vessel(_ context.Context, name string) (moduleapi.VesselInfo, bool, error) {
	return moduleapi.VesselInfo{Name: name, OwnerID: cmp.Or(o[name], "riley@example.com")}, true, nil
}

type harness struct {
	owners   owners
	pool     *pgxpool.Pool
	runners  *moduletest.Runners
	handler  *Handler
	store    *runs.Store
	decider  *runs.Decider
	credsDir string
	// oldRunner sends claims without the runner protocol header, as a sidecar on an older binary does.
	oldRunner bool
}

// newHarness wires a live store plus core's runner seam, faked: tokens maps each runner-enabled
// vessel to its runner token. Skips without a test database, matching the other live-DB suites.
func newHarness(t *testing.T, tokens map[string]string) *harness {
	t.Helper()
	pool := moduletest.Database(t, runstest.SchemaModule())
	runstest.ResetTables(t, pool)

	// Mount a credential for noop so the claim has something real to hand over —
	// otherwise a leak test could pass simply because nothing was ever resolved.
	dir := t.TempDir()
	noop := filepath.Join(dir, "noop")
	if err := os.MkdirAll(noop, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noop, "CLICKHOUSE_PASSWORD"), []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := runs.NewRegistry(func(k string) string {
		if k == "POSEIDON_RUN_CREDENTIALS_DIR" {
			return dir
		}
		return ""
	})
	store := runs.New(pool)
	decider := runs.NewDecider(store, registry, nil, nil)
	own := owners{}
	return &harness{
		owners:   own,
		pool:     pool,
		runners:  &moduletest.Runners{Tokens: tokens},
		handler:  &Handler{Decider: decider, Vessels: own},
		store:    store,
		decider:  decider,
		credsDir: dir,
	}
}

func (h *harness) call(t *testing.T, path, vesselName, token, body string, fn http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	mux := moduleapi.SidecarHandler(h.runners.Authenticate, fn)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-Poseidon-Vessel", vesselName)
	r.Header.Set("Content-Type", "application/json")
	if !h.oldRunner {
		r.Header.Set(runspec.RunnerProtoHeader, strconv.Itoa(runspec.RunnerProto))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// proposedRun proposes a noop run awaiting approval.
func (h *harness) proposedRun(t *testing.T, vesselName string) *runs.Run {
	t.Helper()
	refs := []runs.Ref{{Name: runs.CapNoop}}
	run, err := h.store.Propose(context.Background(), runs.Proposal{
		VesselName: vesselName,
		AuthorID:   "riley@example.com", AuthorEmail: "riley@example.com", Intent: "replay",
		BlastRadius: "812 messages", Script: testScript, Capabilities: refs,
	})
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	return run
}

// approvedRun proposes, approves and starts a run so it is claimable.
func (h *harness) approvedRun(t *testing.T, vesselName string) *runs.Run {
	t.Helper()
	ctx := context.Background()
	run := h.proposedRun(t, vesselName)
	if _, derr := h.decider.Approve(ctx, run.ID, runs.ApproveRequest{
		Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true,
	}); derr != nil {
		t.Fatalf("approve+start: %v", derr)
	}
	got, err := h.store.Get(ctx, run.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	return got
}

// TestAgentTokenIsRejectedOnTheRunnerSurfaceIntegration is THE test for this
// package. The agent has a full shell in its own container and holds a valid
// POSEIDON_AUTH_TOKEN; if that token worked here, the whole design would collapse
// into "the model is trusted with write credentials".
func TestAgentTokenIsRejectedOnTheRunnerSurfaceIntegration(t *testing.T) {
	// The vessel holds both tokens, as in production; core's seam knows only the runner's...
	h := newHarness(t, map[string]string{"session-a": "runner-token"})
	h.approvedRun(t, "session-a")

	// ...and the agent's token is refused on the surface that returns credentials.
	w := h.call(t, "/runner/claim", "session-a", "agent-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("claim with the AGENT token = %d, want 401; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), canary) {
		t.Fatal("a rejected claim must not leak credential material")
	}

	// A runner too old to speak the claim protocol gets no credentials, and a run started for it fails.
	h.oldRunner = true
	w = h.call(t, "/runner/claim", "session-a", "runner-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusUpgradeRequired || strings.Contains(w.Body.String(), canary) {
		t.Fatalf("claim from an outdated runner = %d, want 426 without credentials; body=%s", w.Code, w.Body.String())
	}
	h.oldRunner = false
	h.approvedRun(t, "session-a")

	// The runner's own token works.
	w = h.call(t, "/runner/claim", "session-a", "runner-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusOK {
		t.Fatalf("claim with the RUNNER token = %d, want 200; body=%s", w.Code, w.Body.String())
	}
}

// TestClaimHandsOverOnlyGrantedCredentialsIntegration: the claim is the one place
// credentials cross, and it must carry exactly the approved set.
func TestClaimHandsOverOnlyGrantedCredentialsIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-b": "runner-token"})
	run := h.approvedRun(t, "session-b")

	w := h.call(t, "/runner/claim", "session-b", "runner-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusOK {
		t.Fatalf("claim = %d; body=%s", w.Code, w.Body.String())
	}
	var claim runspec.ClaimResponse
	if err := json.Unmarshal(w.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if claim.RunID != run.ID {
		t.Fatalf("claimed run %d, want %d", claim.RunID, run.ID)
	}
	if claim.Script != testScript {
		t.Fatal("the claim must carry the approved bytes verbatim")
	}
	if claim.SHA256 != runspec.Hash(testScript, nil) {
		t.Fatal("the claim must carry the content address the runner re-verifies against")
	}
	if claim.Env["CLICKHOUSE_PASSWORD"] != canary {
		t.Fatalf("the granted credential must be handed over, got %v", claim.Env)
	}
	if claim.LogPath == "" || claim.DeadlineSeconds <= 0 ||
		claim.StallSeconds <= 0 || claim.MaxSeconds < claim.StallSeconds {
		t.Fatalf("claim is missing execution context: %+v", claim)
	}
}

// TestClaimRefusesUnapprovedAndForeignRunsIntegration: claiming must never be a
// way to promote a proposal into a running run, and never cross vessels.
func TestClaimRefusesUnapprovedAndForeignRunsIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-owner": "owner-runner-token", "session-other": "other-runner-token"})

	ctx := context.Background()
	refs := []runs.Ref{{Name: runs.CapNoop}}
	// A merely-proposed run: no human has approved it.
	proposed, err := h.store.Propose(ctx, runs.Proposal{
		VesselName: "session-owner",
		AuthorID:   "riley@example.com", AuthorEmail: "riley@example.com", Intent: "x", BlastRadius: "y",
		Script: testScript, Capabilities: refs,
	})
	if err != nil {
		t.Fatalf("propose: %v", err)
	}

	body, _ := json.Marshal(runspec.ClaimRequest{RunID: proposed.ID, Vessel: "session-owner"})
	w := h.call(t, "/runner/claim", "session-owner", "owner-runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusConflict {
		t.Fatalf("claiming an unapproved run = %d, want 409 — a claim must not confer approval", w.Code)
	}
	if strings.Contains(w.Body.String(), canary) {
		t.Fatal("a refused claim must not leak credentials")
	}

	// Now approve+start it, and have the OTHER vessel's runner try to claim it.
	if _, derr := h.decider.Approve(ctx, proposed.ID, runs.ApproveRequest{
		Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true,
	}); derr != nil {
		t.Fatalf("approve: %v", derr)
	}
	w = h.call(t, "/runner/claim", "session-other", "other-runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-vessel claim = %d, want 403; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), canary) {
		t.Fatal("a cross-vessel claim must not leak credentials")
	}

	// The session was reassigned after approval: its runner must not get the author's credentials.
	h.owners["session-owner"] = "mallory@example.com"
	w = h.call(t, "/runner/claim", "session-owner", "owner-runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), canary) {
		t.Fatalf("claim after reassign = %d, want 503 without credentials; body=%s", w.Code, w.Body.String())
	}

	// A run a teammate approved before only the author could, already started, hands over nothing.
	delete(h.owners, "session-owner")
	teammates := h.approvedRun(t, "session-owner")
	if _, err := h.pool.Exec(ctx, "UPDATE write_runs.agent_runs SET approver_email = 'teammate@example.com', approver_id = 'teammate@example.com' WHERE id = $1",
		teammates.ID); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(runspec.ClaimRequest{RunID: teammates.ID, Vessel: "session-owner"})
	w = h.call(t, "/runner/claim", "session-owner", "owner-runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), canary) {
		t.Fatalf("claim of a teammate-approved run = %d, want 503 without credentials; body=%s", w.Code, w.Body.String())
	}
}

// TestIdleClaimIsCheapIntegration: the boot-time catch-up claim returns 204
// when there is nothing to do, which is the common case for a fresh sidecar.
func TestIdleClaimIsCheapIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-idle": "runner-token"})
	w := h.call(t, "/runner/claim", "session-idle", "runner-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusNoContent {
		t.Fatalf("idle claim = %d, want 204; body=%s", w.Code, w.Body.String())
	}
}

// TestClaimIsConsumingOnTheWireIntegration: one started execution is handed out
// exactly once. The second targeted claim gets a 409 naming the reason and the
// next-up claim gets a 204 — never a second copy of script and credentials,
// which is what makes execution at-most-once even when a completion report is
// lost.
func TestClaimIsConsumingOnTheWireIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-once": "runner-token"})
	run := h.approvedRun(t, "session-once")

	body, _ := json.Marshal(runspec.ClaimRequest{RunID: run.ID, Vessel: "session-once"})
	w := h.call(t, "/runner/claim", "session-once", "runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusOK {
		t.Fatalf("first claim = %d; body=%s", w.Code, w.Body.String())
	}

	w = h.call(t, "/runner/claim", "session-once", "runner-token", string(body), h.handler.HandleClaim)
	if w.Code != http.StatusConflict {
		t.Fatalf("second targeted claim = %d, want 409; body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), canary) {
		t.Fatal("a refused duplicate claim must not leak credentials")
	}

	w = h.call(t, "/runner/claim", "session-once", "runner-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusNoContent {
		t.Fatalf("next-up claim after consumption = %d, want 204; body=%s", w.Code, w.Body.String())
	}
}

// TestReportStreamsThenClosesIntegration walks the report path: chunks append to
// the audit trail, and the terminal report sets the outcome.
func TestReportStreamsThenClosesIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-r": "runner-token"})
	run := h.approvedRun(t, "session-r")
	ctx := context.Background()

	for _, chunk := range []string{"replaying 806\n", "quarantining 6\n"} {
		body, _ := json.Marshal(runspec.ReportRequest{
			RunID: run.ID, Vessel: "session-r", Stream: "stdout", Body: chunk,
		})
		w := h.call(t, "/runner/report", "session-r", "runner-token", string(body), h.handler.HandleReport)
		if w.Code != http.StatusOK {
			t.Fatalf("report = %d; body=%s", w.Code, w.Body.String())
		}
		var ack runspec.ReportResponse
		_ = json.Unmarshal(w.Body.Bytes(), &ack)
		if !ack.Accepted {
			t.Fatal("a chunk on a running run must be accepted")
		}
	}

	body, _ := json.Marshal(runspec.ReportRequest{RunID: run.ID, Vessel: "session-r", Done: true, ExitCode: 0})
	w := h.call(t, "/runner/report", "session-r", "runner-token", string(body), h.handler.HandleReport)
	if w.Code != http.StatusOK {
		t.Fatalf("final report = %d; body=%s", w.Code, w.Body.String())
	}

	final, err := h.store.Get(ctx, run.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if final.Status != runspec.StatusSucceeded || final.ExitCode == nil || *final.ExitCode != 0 {
		t.Fatalf("final run = %+v, want succeeded exit 0", final)
	}
	log, err := h.store.Log(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if !strings.Contains(log, "replaying 806") || !strings.Contains(log, "quarantining 6") {
		t.Fatalf("audit log lost output: %q", log)
	}

	// A duplicate terminal report (a retrying runner) is idempotent, not an error.
	w = h.call(t, "/runner/report", "session-r", "runner-token", string(body), h.handler.HandleReport)
	if w.Code != http.StatusOK {
		t.Fatalf("duplicate final report = %d, want 200 (idempotent)", w.Code)
	}
}

// TestReportRefusesForeignRunIntegration: a runner may only report on its own
// vessel's runs, or it could corrupt another session's audit record.
func TestReportRefusesForeignRunIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-mine": "mine-token", "session-yours": "yours-token"})
	run := h.approvedRun(t, "session-mine")

	body, _ := json.Marshal(runspec.ReportRequest{
		RunID: run.ID, Vessel: "session-yours", Stream: "stdout", Body: "forged\n",
	})
	w := h.call(t, "/runner/report", "session-yours", "yours-token", string(body), h.handler.HandleReport)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign report = %d, want 403", w.Code)
	}
	log, _ := h.store.Log(context.Background(), run.ID, 0)
	if strings.Contains(log, "forged") {
		t.Fatal("a foreign report must not reach another run's audit log")
	}
}

// TestUnauthenticatedClaimIntegration covers the plain failures: no token, wrong
// token, unknown vessel.
func TestUnauthenticatedClaimIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-u": "runner-token"})
	cases := []struct{ name, vessel, token string }{
		{"no token", "session-u", ""},
		{"wrong token", "session-u", "guessed"},
		{"unknown vessel", "session-absent", "runner-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := h.call(t, "/runner/claim", tc.vessel, tc.token, "{}", h.handler.HandleClaim)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s = %d, want 401", tc.name, w.Code)
			}
		})
	}
}

// TestVesselWithoutRunnerTokenCannotAuthenticate: a vessel that never opted in
// has no runner secret, so there is no credential path at all.
func TestVesselWithoutRunnerTokenCannotAuthenticateIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{})
	w := h.call(t, "/runner/claim", "session-noopt", "any-token", "{}", h.handler.HandleClaim)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("claim on a vessel with no runner token = %d, want 401", w.Code)
	}
}

// TestHeartbeatKeepsTheVesselLiveIntegration: a heartbeat stamps the run and the
// vessel, finishing clears the vessel's stamp, and a finished run's heartbeat is
// declined so the runner stops.
func TestHeartbeatKeepsTheVesselLiveIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-hb": "runner-token"})
	h.handler.Liveness = h.runners
	run := h.approvedRun(t, "session-hb")
	if w := h.call(t, "/runner/claim", "session-hb", "runner-token", "{}", h.handler.HandleClaim); w.Code != http.StatusOK {
		t.Fatalf("claim = %d; body=%s", w.Code, w.Body.String())
	}

	report := func(req runspec.ReportRequest) runspec.ReportResponse {
		t.Helper()
		body, _ := json.Marshal(req)
		w := h.call(t, "/runner/report", "session-hb", "runner-token", string(body), h.handler.HandleReport)
		if w.Code != http.StatusOK {
			t.Fatalf("report = %d; body=%s", w.Code, w.Body.String())
		}
		var ack runspec.ReportResponse
		_ = json.Unmarshal(w.Body.Bytes(), &ack)
		return ack
	}

	if ack := report(runspec.ReportRequest{RunID: run.ID, Heartbeat: true}); !ack.Accepted {
		t.Fatalf("heartbeat on a running run declined: %+v", ack)
	}
	got, _ := h.store.Get(context.Background(), run.ID)
	if got.HeartbeatAt == nil {
		t.Fatal("the heartbeat was not recorded on the run")
	}
	report(runspec.ReportRequest{RunID: run.ID, Done: true, ExitCode: 0})
	if ack := report(runspec.ReportRequest{RunID: run.ID, Heartbeat: true}); ack.Accepted {
		t.Fatal("a heartbeat for a finished run must be declined")
	}

	beats := h.runners.Heartbeats()
	if len(beats) != 2 || beats[0].At == nil || beats[0].Vessel != "session-hb" || beats[1].At != nil {
		t.Fatalf("vessel heartbeats = %v, want one stamp then one clear", beats)
	}
}

type fakeRunnerGrantProvider struct {
	writerunsapi.BaseProvider
}

func (fakeRunnerGrantProvider) Catalog() []writerunsapi.ProviderCapability {
	return []writerunsapi.ProviderCapability{{
		Definition: writerunsapi.Definition{Name: "demo:write", Phase: 1, GrantKinds: []string{"demo:table"}},
		Available:  true,
	}}
}

func (fakeRunnerGrantProvider) ValidateAccess(
	_ context.Context, _ moduleapi.Person, _ []writerunsapi.Ref, grants []runspec.AccessGrant,
) ([]runspec.AccessGrant, error) {
	return grants, nil
}

func (fakeRunnerGrantProvider) Resolve(_ context.Context, _ moduleapi.Person, _ []writerunsapi.Ref, _ []runspec.AccessGrant) (writerunsapi.Resolved, error) {
	return writerunsapi.Resolved{Env: map[string]string{"DEMO_SECRET": canary}}, nil
}

func TestClaimAccessGrantsEndToEndIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-g": "runner-g", "session-other": "runner-other"})
	if err := h.decider.Registry().Register("demo", fakeRunnerGrantProvider{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx := context.Background()
	spec, err := runspec.CanonicalJSON(json.RawMessage(`{"table":"a<b&c>d","actions":["x"],"n":1e30}`))
	if err != nil {
		t.Fatalf("canonical: %v", err)
	}
	run, err := h.store.Propose(ctx, runs.Proposal{
		VesselName: "session-g",
		AuthorID:   "riley@example.com", AuthorEmail: "riley@example.com",
		Intent:       "update table",
		BlastRadius:  "1 table",
		Script:       testScript,
		Capabilities: []runs.Ref{{Name: "demo:write"}},
		AccessGrants: []runspec.AccessGrant{{Kind: "demo:table", Spec: spec, Meta: json.RawMessage(`{"rows":42}`)}},
	})
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	if _, derr := h.decider.Approve(ctx, run.ID, runs.ApproveRequest{
		Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"},
		SHA256:   run.SHA256,
		StartNow: true,
	}); derr != nil {
		t.Fatalf("approve: %v", derr)
	}

	// Cross-vessel targeted claim must return 403 and NOT refund.
	foreignReq, _ := json.Marshal(runspec.ClaimRequest{RunID: run.ID, Vessel: "session-other"})
	w := h.call(t, "/runner/claim", "session-other", "runner-other", string(foreignReq), h.handler.HandleClaim)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign targeted claim = %d, want 403; body=%s", w.Code, w.Body)
	}
	stillRunning, _ := h.store.Get(ctx, run.ID)
	if stillRunning.Status != runspec.StatusRunning || stillRunning.RunsUsed != 1 {
		t.Fatalf("foreign claim mutated run: %+v", stillRunning)
	}

	// Claim: Meta is stripped, canonical Spec survives verbatim, VerifyClaimHash passes.
	w = h.call(t, "/runner/claim", "session-g", "runner-g", `{}`, h.handler.HandleClaim)
	if w.Code != http.StatusOK {
		t.Fatalf("claim = %d %s, want 200", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), `\u003c`) || strings.Contains(w.Body.String(), `\u0026`) {
		t.Fatalf("claim response HTML-escaped canonical spec: %s", w.Body.String())
	}
	var claim runspec.ClaimResponse
	if err := json.Unmarshal(w.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if len(claim.AccessGrants) != 1 || len(claim.AccessGrants[0].Meta) != 0 {
		t.Fatalf("claim accessGrants = %+v, want 1 grant with Meta stripped", claim.AccessGrants)
	}
	if err := runspec.VerifyClaimHash(&claim); err != nil {
		t.Fatalf("VerifyClaimHash failed after full store -> claim round-trip: %v", err)
	}
	if _, err := h.store.Finish(ctx, run.ID, 0); err != nil {
		t.Fatalf("finish run: %v", err)
	}

	// Corrupt stored access_grants fail closed on claim (503, exit 78, no credentials leaked).
	badRun, err := h.store.Propose(ctx, runs.Proposal{
		VesselName: "session-g",
		AuthorID:   "riley@example.com", AuthorEmail: "riley@example.com",
		Intent:       "corrupt test",
		BlastRadius:  "1 table",
		Script:       testScript,
		Capabilities: []runs.Ref{{Name: "demo:write"}},
		AccessGrants: []runspec.AccessGrant{{Kind: "demo:table", Spec: spec}},
	})
	if err != nil {
		t.Fatalf("propose badRun: %v", err)
	}
	if _, derr := h.decider.Approve(ctx, badRun.ID, runs.ApproveRequest{
		Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"},
		SHA256:   badRun.SHA256,
		StartNow: true,
	}); derr != nil {
		t.Fatalf("approve badRun: %v", derr)
	}
	if _, err := h.pool.Exec(ctx,
		`UPDATE write_runs.agent_runs SET access_grants = '{}'::json WHERE id = $1`, badRun.ID); err != nil {
		t.Fatalf("corrupt badRun: %v", err)
	}
	w = h.call(t, "/runner/claim", "session-g", "runner-g", `{}`, h.handler.HandleClaim)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupt grant claim = %d %s, want 503", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), canary) {
		t.Fatal("corrupt grant claim must not leak credentials")
	}
	afterBad, _ := h.store.Get(ctx, badRun.ID)
	if afterBad.Status != runspec.StatusFailed || afterBad.ExitCode == nil || *afterBad.ExitCode != 78 {
		t.Fatalf("corrupt grant run after claim = %+v, want failed exit 78", afterBad)
	}
}

func TestTruncateUTF8(t *testing.T) {
	// "a" (1 byte) + "€" (3 bytes) + "b" (1 byte) = 5 bytes; cutting at 2 or 3 backs up to 1.
	const s = "a€b"
	for _, limit := range []int{1, 2, 3, 4, 5, 10} {
		got := truncateUTF8(s, limit)
		if !utf8.ValidString(got) || len(got) > limit {
			t.Fatalf("truncateUTF8(%q, %d) = %q (len %d, valid=%v)", s, limit, got, len(got), utf8.ValidString(got))
		}
	}
	if got := truncateUTF8(s, 3); got != "a" {
		t.Fatalf("truncateUTF8(%q, 3) = %q, want %q", s, got, "a")
	}
}

func TestRunnerBodyLimitsIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-lim": "runner-token"})
	oversized := `{"body":"` + strings.Repeat("a", 300<<10) + `"}`
	if w := h.call(t, "/runner/claim", "session-lim", "runner-token", oversized, h.handler.HandleClaim); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized claim = %d, want 413", w.Code)
	}
	if w := h.call(t, "/runner/report", "session-lim", "runner-token", oversized, h.handler.HandleReport); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized report = %d, want 413", w.Code)
	}
}
