package writeruns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/internal/runstest"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

const runTestScript = "#!/usr/bin/env bash\nset -euo pipefail\necho replaying the DLQ\n"

// testVessel is a session as core's agent auth knows it: its owner, its agent token, and
// whether it was created with a runner sidecar.
type testVessel struct {
	name, owner, agentToken string
	runner                  bool
}

// vesselWithRunner is a vessel the operator provisioned for an opted-in session.
func vesselWithRunner(name, agentToken string) testVessel {
	return testVessel{name: name, owner: "riley@example.com", agentToken: agentToken, runner: true}
}

// runHarness is the module on a live database. Skips when no test database is configured.
type runHarness struct {
	pool    *pgxpool.Pool
	host    *moduletest.Host
	store   *runs.Store
	runners *moduletest.Runners
	agents  map[string]testVessel
}

func newRunHarness(t *testing.T, opts []moduletest.Option, vessels ...testVessel) *runHarness {
	t.Helper()
	return newRunHarnessWithOptions(t, nil, opts, vessels...)
}

func newRunHarnessWithOptions(t *testing.T, modOpts []Option, opts []moduletest.Option, vessels ...testVessel) *runHarness {
	t.Helper()
	pool := moduletest.Database(t, New(modOpts...))
	runstest.ResetTables(t, pool)
	h := &runHarness{pool: pool, store: runs.New(pool), runners: &moduletest.Runners{Tokens: map[string]string{}},
		agents: map[string]testVessel{}}
	for _, v := range vessels {
		h.agents[v.agentToken] = v
		if v.runner {
			h.runners.Tokens[v.name] = "runner-" + v.name
		}
	}
	// No credentials directory unless opts set one: the Phase 0 posture, where only noop is grantable.
	opts = append([]moduletest.Option{moduletest.WithDB(pool), moduletest.WithRunners(h.runners)}, opts...)
	h.host = moduletest.New(t, New(modOpts...), opts...)
	return h
}

// post calls an /agent/run route as the vessel token authenticates, the way core's agent auth does.
func (h *runHarness) post(t *testing.T, path, vessel, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodPost
	if strings.Contains(path, "/status") || strings.HasSuffix(path, "/capabilities") {
		method = http.MethodGet
	}
	var viewer *moduleapi.Viewer
	if v, ok := h.agents[token]; ok && v.name == vessel {
		viewer = &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: v.name, VesselOwnerID: v.owner, VesselOwnerEmail: v.owner}
	}
	return h.host.Do(viewer, method, path, body)
}

// decide approves (StartNow optional) or rejects a run on the dashboard, as a signed-in person.
func (h *runHarness) decide(t *testing.T, id int64, verb, body string) {
	t.Helper()
	person := &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: "riley@example.com", Email: "riley@example.com"}
	if w := h.host.Do(person, http.MethodPost, fmt.Sprintf("/api/runs/%d/%s", id, verb), body); w.Code != http.StatusOK {
		t.Fatalf("%s run %d = %d; body=%s", verb, id, w.Code, w.Body)
	}
}

func proposeBody(t *testing.T, caps string) string {
	t.Helper()
	b, err := json.Marshal(ProposeRequest{
		Slug:         "replay-dlq",
		Intent:       "Replay 812 dead-lettered order events",
		Capabilities: []string{caps},
		BlastRadius:  "republishes <= 812 messages",
		Script:       runTestScript,
		DryRunOutput: "matched 806 replayable",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProposeParksForApprovalIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-p", "agent-token"))

	w := h.post(t, "/agent/run/propose", "session-p", "agent-token", proposeBody(t, "noop"))
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", w.Code, w.Body.String())
	}
	var resp ProposeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.RunID <= 0 {
		t.Fatal("no run id returned")
	}
	if resp.Status != "awaiting-approval" {
		t.Fatalf("status = %q, want awaiting-approval", resp.Status)
	}
	if resp.SHA256 != runspec.Hash(runTestScript, nil) {
		t.Fatal("the returned hash must be the content address the approval will bind to")
	}

	run, err := h.store.Get(context.Background(), resp.RunID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if run.Status != runspec.StatusProposed || run.VesselName != "session-p" {
		t.Fatalf("stored run = %+v", run)
	}
	if run.AuthorEmail != "riley@example.com" {
		t.Fatalf("author = %q, want the vessel owner (derived server-side)", run.AuthorEmail)
	}
}

// TestProposeRefusedWithoutRunnerIntegration: a vessel that never got the
// sidecar has nothing to execute an approved script, so the refusal has to happen
// at propose time. Approving such a proposal spends the reviewer's decision and
// the entire run budget on a run that can only time out fifteen minutes later
// with no log, which is indistinguishable from a script bug.
func TestProposeRefusedWithoutRunnerIntegration(t *testing.T) {
	noRunner := testVessel{name: "session-nr", owner: "riley@example.com", agentToken: "agent-token"}
	h := newRunHarness(t, nil, noRunner)

	w := h.post(t, "/agent/run/propose", "session-nr", "agent-token", proposeBody(t, "noop"))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "new session") {
		t.Fatalf("the refusal must say how to get a sidecar so the agent can report it; got %q", w.Body.String())
	}

	// Nothing may be parked: a stored proposal is what puts the card in front of a
	// human, and there is no point asking them about a run that cannot execute.
	list, err := h.store.ListForVessel(context.Background(), "session-nr", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("propose stored %d run(s) for a vessel with no runner; want none", len(list))
	}
}

// TestProposeValidation covers the gates that keep a proposal reviewable, and
// that every refusal explains itself well enough for the agent to fix it.
func TestProposeValidationIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-v", "agent-token"))

	cases := []struct {
		name, body string
		wantCode   int
		wantErr    string
	}{
		{"no intent", `{"capabilities":["noop"],"blastRadius":"none","script":"` + jsonEsc(runTestScript) + `"}`,
			http.StatusBadRequest, "intent is required"},
		{"no blast radius", `{"intent":"x","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) + `"}`,
			http.StatusBadRequest, "blastRadius is required"},
		{"no capabilities", `{"intent":"x","blastRadius":"none","script":"` + jsonEsc(runTestScript) + `"}`,
			http.StatusBadRequest, "capabilities is required"},
		{"bad script", `{"intent":"x","blastRadius":"none","capabilities":["noop"],"script":"echo hi"}`,
			http.StatusUnprocessableEntity, "must start with"},
		{"unknown capability", `{"intent":"x","blastRadius":"none","capabilities":["stripe:charge"],"script":"` + jsonEsc(runTestScript) + `"}`,
			http.StatusBadRequest, "unknown capability"},
		{"unprovisioned capability", `{"intent":"x","blastRadius":"none","capabilities":["k8s:rollout"],"script":"` + jsonEsc(runTestScript) + `"}`,
			http.StatusUnprocessableEntity, "not provisioned"},
		{"meta spoofed in accessGrants", `{"intent":"x","blastRadius":"none","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) +
			`","accessGrants":[{"kind":"demo:table","spec":{"table":"t"},"meta":{"rows":1}}]}`,
			http.StatusBadRequest, `unknown field "meta"`},
		{"duplicate key in accessGrants spec", `{"intent":"x","blastRadius":"none","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) +
			`","accessGrants":[{"kind":"demo:table","spec":{"table":"a","table":"b"}}]}`,
			http.StatusBadRequest, "duplicate JSON object key"},
		{"case-variant wrapper key in accessGrants", `{"intent":"x","blastRadius":"none","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) +
			`","accessGrants":[{"kind":"demo:table","Kind":"other","spec":{"table":"t"}}]}`,
			http.StatusBadRequest, `unknown field "Kind"`},
		{"unregistered accessGrant kind", `{"intent":"x","blastRadius":"none","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) +
			`","accessGrants":[{"kind":"demo:table","spec":{"table":"t"}}]}`,
			http.StatusBadRequest, "none of this run's capabilities accept"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := h.post(t, "/agent/run/propose", "session-v", "agent-token", tc.body)
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.wantErr) {
				t.Fatalf("body %q does not explain the refusal (%q)", w.Body.String(), tc.wantErr)
			}
		})
	}
}

// TestAgentCannotStartWithoutApprovalIntegration is the core gate on the agent
// surface: the model may trigger a run, but only one a human already approved.
func TestAgentCannotStartWithoutApprovalIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-s", "agent-token"))

	w := h.post(t, "/agent/run/propose", "session-s", "agent-token", proposeBody(t, "noop"))
	var resp ProposeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	body, _ := json.Marshal(StartRequest{RunID: resp.RunID})
	w = h.post(t, "/agent/run/start", "session-s", "agent-token", string(body))
	if w.Code != http.StatusConflict {
		t.Fatalf("start of an unapproved run = %d, want 409; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not_approved") {
		t.Fatalf("the refusal should name the reason, got %s", w.Body.String())
	}

	// Once a human approves, the same trigger works — and spends the budget.
	h.decide(t, resp.RunID, "approve", "{}")
	w = h.post(t, "/agent/run/start", "session-s", "agent-token", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("start after approval = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var started StartResponse
	_ = json.Unmarshal(w.Body.Bytes(), &started)
	if started.RunsUsed != 1 || started.MaxRuns != 1 {
		t.Fatalf("start response = %+v, want 1/1 spent", started)
	}

	// A second trigger is refused — "run it" is a trigger, not a permission, and
	// the budget is the bound that makes accepting it from the model defensible.
	w = h.post(t, "/agent/run/start", "session-s", "agent-token", string(body))
	if w.Code != http.StatusConflict {
		t.Fatalf("second start = %d, want 409", w.Code)
	}
}

// TestAgentCannotStartAnotherVesselsRunIntegration: the bearer binds the caller
// to one vessel; this closes the remaining gap of triggering a sibling's grant.
func TestAgentCannotStartAnotherVesselsRunIntegration(t *testing.T) {
	h := newRunHarness(t, []moduletest.Option{moduletest.WithAuthz(moduletest.Authz{
		AdminOnly: []moduleapi.Permission{runs.PermDecideAny}})},
		vesselWithRunner("session-owner", "owner-token"), vesselWithRunner("session-thief", "thief-token"))

	w := h.post(t, "/agent/run/propose", "session-owner", "owner-token", proposeBody(t, "noop"))
	var resp ProposeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	h.decide(t, resp.RunID, "approve", "{}")

	body, _ := json.Marshal(StartRequest{RunID: resp.RunID})
	w = h.post(t, "/agent/run/start", "session-thief", "thief-token", string(body))
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-vessel start = %d, want 403; body=%s", w.Code, w.Body.String())
	}

	// A grant approved by someone who is neither the author nor an admin never starts.
	setApprover := func(email string) {
		if _, err := h.pool.Exec(context.Background(),
			"UPDATE write_runs.agent_runs SET approver_email = $1, approver_id = $1 WHERE id = $2", email, resp.RunID); err != nil {
			t.Fatal(err)
		}
	}
	setApprover("teammate@example.com")
	if w = h.post(t, "/agent/run/start", "session-owner", "owner-token", string(body)); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "not_author_approved") {
		t.Fatalf("start of a teammate-approved run = %d, want 403 not_author_approved; body=%s", w.Code, w.Body.String())
	}
	setApprover("riley@example.com")

	// Its own vessel, reassigned after the approval, must not spend the old owner's grant.
	reassigned := h.agents["owner-token"]
	reassigned.owner = "mallory@example.com"
	h.agents["owner-token"] = reassigned
	w = h.post(t, "/agent/run/start", "session-owner", "owner-token", string(body))
	if w.Code != http.StatusForbidden {
		t.Fatalf("start after reassign = %d, want 403; body=%s", w.Code, w.Body.String())
	}

	// And it must not be visible either.
	w = h.post(t, "/agent/run/status?runId=1", "session-thief", "thief-token", "")
	if w.Code == http.StatusOK {
		t.Fatal("another vessel's run must not be readable")
	}
}

// TestAgentSurfaceNeverReturnsCredentialsIntegration is the property the whole
// design rests on: no response on /agent/* may carry credential material,
// whatever the run's state. A regression here is the feature failing silently.
//
// The check is on credential VALUES, not key names: the capability catalog names
// the keys an unprovisioned capability is missing on purpose (that is how an
// operator learns what to provision), and a key name grants nothing. So the test
// plants a canary value in a real mounted credential and asserts it never
// crosses to the agent — which is what would actually matter.
func TestAgentSurfaceNeverReturnsCredentialsIntegration(t *testing.T) {
	const canary = "s3cr3t-canary-value-do-not-leak"

	// Mount a credential for noop, the way ops points it at the read-only bundle.
	dir := t.TempDir()
	noopDir := filepath.Join(dir, "noop")
	if err := os.MkdirAll(noopDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noopDir, "CLICKHOUSE_PASSWORD"), []byte(canary), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newRunHarness(t, []moduletest.Option{moduletest.WithEnv("POSEIDON_RUN_CREDENTIALS_DIR", dir)},
		vesselWithRunner("session-c", "agent-token"))
	registry := runs.NewRegistry(func(k string) string {
		if k == "POSEIDON_RUN_CREDENTIALS_DIR" {
			return dir
		}
		return ""
	})

	// Sanity: the credential really is resolvable, so a silent empty bundle can't
	// make this test pass vacuously.
	refs, _ := registry.ParseCapabilities([]string{"noop"})
	res, err := registry.Resolve(context.Background(), moduleapi.Person{ID: "", Email: ""}, refs, nil)
	if err != nil || res.Env["CLICKHOUSE_PASSWORD"] != canary {
		t.Fatalf("precondition: the canary credential must resolve, got %v %v", res.Env, err)
	}

	w := h.post(t, "/agent/run/propose", "session-c", "agent-token", proposeBody(t, "noop"))
	var resp ProposeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	bodies := []string{w.Body.String()}

	h.decide(t, resp.RunID, "approve", `{"startNow":true}`)
	bodies = append(bodies,
		h.post(t, "/agent/run/status", "session-c", "agent-token", "").Body.String(),
		h.post(t, "/agent/run/capabilities", "session-c", "agent-token", "").Body.String())

	// The claim response (the runner surface) is where credentials legitimately
	// live; the agent's own surface must never echo a value, an env bundle, or a
	// token.
	forbidden := []string{canary, `"env"`, "POSEIDON_RUNNER_TOKEN", "agent-token"}
	for _, body := range bodies {
		for _, f := range forbidden {
			if strings.Contains(body, f) {
				t.Fatalf("an /agent/* response leaked %q: %s", f, body)
			}
		}
	}
}

// TestStatusReportsTheDecisionIntegration: the agent must be able to tell an
// approval from a rejection from a still-pending proposal without guessing.
func TestStatusReportsTheDecisionIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-st", "agent-token"))

	w := h.post(t, "/agent/run/propose", "session-st", "agent-token", proposeBody(t, "noop"))
	var resp ProposeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	// Pending.
	var st StatusResponse
	_ = json.Unmarshal(h.post(t, "/agent/run/status", "session-st", "agent-token", "").Body.Bytes(), &st)
	if st.Status != runspec.StatusProposed || st.Runnable {
		t.Fatalf("pending status = %+v", st)
	}

	// Rejected, with the reason readable by the agent.
	h.decide(t, resp.RunID, "reject", `{"reason":"the WHERE clause is too broad"}`)
	_ = json.Unmarshal(h.post(t, "/agent/run/status", "session-st", "agent-token", "").Body.Bytes(), &st)
	if st.Status != runspec.StatusRejected {
		t.Fatalf("status = %q, want rejected", st.Status)
	}
	if st.RejectReason != "the WHERE clause is too broad" {
		t.Fatalf("rejectReason = %q, want the reviewer's reason", st.RejectReason)
	}
}

// TestCatalogTellsTheAgentWhatIsGrantable lets the agent avoid spending a turn on
// a capability nobody has provisioned.
func TestCatalogTellsTheAgentWhatIsGrantableIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-cat", "agent-token"))

	w := h.post(t, "/agent/run/capabilities", "session-cat", "agent-token", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Capabilities []runs.CatalogEntry `json:"capabilities"`
		Limits       map[string]int      `json:"limits"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byName := map[string]runs.CatalogEntry{}
	for _, e := range payload.Capabilities {
		byName[e.Name] = e
	}
	if !byName["noop"].Available {
		t.Fatal("noop must be grantable in the Phase 0 posture")
	}
	if byName["k8s:rollout"].Available {
		t.Fatal("an unprovisioned write capability must report unavailable")
	}
	if payload.Limits["maxScriptLines"] != runspec.MaxScriptLines {
		t.Fatal("the catalog should publish the script caps the agent has to respect")
	}
}

// jsonEsc escapes a script for embedding in a JSON literal in these tests.
func jsonEsc(s string) string {
	b, _ := json.Marshal(s)
	return strings.Trim(string(b), `"`)
}

// TestAgentWithdrawsItsOwnRunIntegration: a session takes back a proposed or approved run of its own,
// never a sibling's nor one already decided, and a withdrawn grant cannot be started.
func TestCorrectedRunShowsWhatItReplacesIntegration(t *testing.T) {
	h := newRunHarness(t, []moduletest.Option{moduletest.WithAuthz(moduletest.Authz{AdminOnly: []moduleapi.Permission{runs.PermDecideAny}})},
		vesselWithRunner("session-a", "agent-token"), vesselWithRunner("session-b", "agent-token-b"))
	ctx := context.Background()
	old, other := h.propose(t, "session-a", "agent-token"), h.propose(t, "session-b", "agent-token-b")
	propose := func(replaces int64) *httptest.ResponseRecorder {
		body := strings.TrimSuffix(proposeBody(t, "noop"), "}") + fmt.Sprintf(`,"sessionKey":"chat-1","replaces":%d}`, replaces)
		return h.post(t, "/agent/run/propose", "session-a", "agent-token", body)
	}
	if w := propose(old); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("replacing an undecided run = %d %s", w.Code, w.Body)
	}
	h.decide(t, old, "approve", `{"startNow":true}`)
	if err := h.store.AppendLog(ctx, old, "stderr", "no such table\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Finish(ctx, old, 1); err != nil {
		t.Fatal(err)
	}
	h.decide(t, other, "reject", `{}`)
	if w := propose(other); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("replacing another chat's run = %d %s", w.Code, w.Body)
	}
	var resp ProposeResponse
	if w := propose(old); json.Unmarshal(w.Body.Bytes(), &resp) != nil || w.Code != http.StatusAccepted {
		t.Fatalf("propose the fix = %d %s", w.Code, w.Body)
	}
	for person, mine := range map[string]bool{"riley@example.com": true, "teammate@example.com": false} {
		var run runResponse
		w := h.host.Do(&moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: person, Email: person}, http.MethodGet,
			fmt.Sprintf("/api/runs/%d", resp.RunID), "")
		if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || run.Replaces == nil {
			t.Fatalf("read the fix = %d %s", w.Code, w.Body)
		}
		if was := run.Replaces; was.ID != old || was.ApprovedByYou != mine || (was.Output == "no such table\n") != mine ||
			was.ExitCode == nil || *was.ExitCode != 1 || was.Script != runTestScript {
			t.Errorf("%s sees %+v", person, was)
		}
	}
}

func TestAgentWithdrawsItsOwnRunIntegration(t *testing.T) {
	h := newRunHarness(t, nil, vesselWithRunner("session-w", "w-token"), vesselWithRunner("session-x", "x-token"))
	propose := func(approve bool) int64 {
		var resp ProposeResponse
		_ = json.Unmarshal(h.post(t, "/agent/run/propose", "session-w", "w-token", proposeBody(t, "noop")).Body.Bytes(), &resp)
		if approve {
			h.decide(t, resp.RunID, "approve", "{}")
		}
		return resp.RunID
	}
	proposed, approved, other := propose(false), propose(true), propose(false)
	for _, tc := range []struct {
		name          string
		run           int64
		vessel, token string
		want          int
	}{
		{"proposed", proposed, "session-w", "w-token", http.StatusOK},
		{"approved grant", approved, "session-w", "w-token", http.StatusOK},
		{"already withdrawn", proposed, "session-w", "w-token", http.StatusConflict},
		{"another session's", other, "session-x", "x-token", http.StatusForbidden},
	} {
		body := fmt.Sprintf(`{"runId":%d,"reason":"wrong table"}`, tc.run)
		if w := h.post(t, "/agent/run/withdraw", tc.vessel, tc.token, body); w.Code != tc.want {
			t.Errorf("%s: withdraw = %d, want %d; body=%s", tc.name, w.Code, tc.want, w.Body)
		}
	}
	run, err := h.store.Get(context.Background(), proposed)
	if err != nil || run.Status != runspec.StatusWithdrawn || run.RejectReason != "wrong table" {
		t.Fatalf("withdrawn run = %+v, %v; want status withdrawn with the reason", run, err)
	}
	if w := h.post(t, "/agent/run/start", "session-w", "w-token", fmt.Sprintf(`{"runId":%d}`, approved)); w.Code != http.StatusConflict {
		t.Fatalf("start of a withdrawn grant = %d, want 409", w.Code)
	}
}

type fakeGrantProvider struct {
	writerunsapi.BaseProvider
}

func newFakeGrantProvider(func(string) string) writerunsapi.Provider {
	return fakeGrantProvider{}
}

func (fakeGrantProvider) Catalog() []writerunsapi.ProviderCapability {
	return []writerunsapi.ProviderCapability{{
		Definition: writerunsapi.Definition{
			Name:       "demo:write",
			Phase:      1,
			Summary:    "Demo write capability for tests",
			GrantKinds: []string{"demo:table", "postgres"},
		},
		Available: true,
	}}
}

func (fakeGrantProvider) ValidateAccess(_ context.Context, _ moduleapi.Person, refs []writerunsapi.Ref, grants []runspec.AccessGrant) ([]runspec.AccessGrant, error) {
	if len(grants) == 0 {
		return nil, nil
	}
	hasDemo := false
	for _, r := range refs {
		if r.Name == "demo:write" {
			hasDemo = true
		}
	}
	if !hasDemo {
		return nil, writerunsapi.AccessErrorf("demo:table grants require demo:write")
	}
	out := make([]runspec.AccessGrant, len(grants))
	for i, g := range grants {
		canon, err := runspec.CanonicalizeGrant(g)
		if err != nil {
			return nil, err
		}
		out[i] = canon
	}
	return out, nil
}

func (fakeGrantProvider) Estimate(_ context.Context, _ moduleapi.Person, _ []writerunsapi.Ref, grants []runspec.AccessGrant) {
	for i := range grants {
		grants[i].Meta = json.RawMessage(`{"rows":42}`)
	}
}

func (fakeGrantProvider) RenderAccess(_ []writerunsapi.Ref, g runspec.AccessGrant) (writerunsapi.AccessGrantView, bool) {
	var spec struct {
		Table  string `json:"table"`
		Action string `json:"action"`
	}
	_ = json.Unmarshal(g.Spec, &spec)
	sev := writerunsapi.SeverityWrite
	if spec.Action == "read" {
		sev = writerunsapi.SeverityRead
	}
	return writerunsapi.AccessGrantView{
		Kind:        g.Kind,
		Action:      spec.Action,
		Target:      spec.Table,
		Severity:    sev,
		MetricLabel: "≈ rows",
		MetricValue: "42",
		Footnote:    "Demo provider footnote.",
	}, true
}

func (fakeGrantProvider) Resolve(_ context.Context, _ moduleapi.Person, _ []writerunsapi.Ref, _ []runspec.AccessGrant) (writerunsapi.Resolved, error) {
	return writerunsapi.Resolved{Env: map[string]string{"DEMO_TOKEN": "ok"}}, nil
}

func TestProposeAccessGrantsIntegration(t *testing.T) {
	h := newRunHarnessWithOptions(t, []Option{WithProvider(newFakeGrantProvider)}, nil, vesselWithRunner("session-g", "agent-token"))

	// Missing declaring capability is refused even when the grant kind is registered.
	badBody := `{"intent":"x","blastRadius":"y","capabilities":["noop"],"script":"` + jsonEsc(runTestScript) +
		`","accessGrants":[{"kind":"demo:table","spec":{"table":"orders","action":"modify"}}]}`
	if w := h.post(t, "/agent/run/propose", "session-g", "agent-token", badBody); w.Code != http.StatusBadRequest {
		t.Fatalf("missing declaring cap = %d, want 400; body=%s", w.Code, w.Body)
	}

	goodBody := `{"intent":"x","blastRadius":"y","capabilities":["noop","demo:write"],"script":"` + jsonEsc(runTestScript) +
		`","accessGrants":[{"kind":"demo:table","spec":{"table":"a<b&c>d","action":"modify","n":1e30}}]}`
	w := h.post(t, "/agent/run/propose", "session-g", "agent-token", goodBody)
	if w.Code != http.StatusAccepted {
		t.Fatalf("propose = %d, want 202; body=%s", w.Code, w.Body)
	}
	var resp ProposeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.AccessGrants) != 1 || string(resp.AccessGrants[0].Meta) != `{"rows":42}` {
		t.Fatalf("echoed accessGrants = %+v", resp.AccessGrants)
	}
	wantHash, err := runspec.ApprovalHash(runTestScript, nil, resp.AccessGrants)
	if err != nil {
		t.Fatalf("approval hash: %v", err)
	}
	if resp.SHA256 != wantHash {
		t.Fatalf("sha256 = %q, want %q", resp.SHA256, wantHash)
	}
}

type fakeRunSecrets []moduleapi.RunSecret

func (f fakeRunSecrets) Names(context.Context, string) (map[string]bool, error) { return nil, nil }
func (f fakeRunSecrets) RunEnv(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (f fakeRunSecrets) RunSecrets(context.Context, string) ([]moduleapi.RunSecret, error) {
	return f, nil
}

func TestSharedVesselRestrictions(t *testing.T) {
	reg := writerunsapi.NewRegistry(func(string) string { return "" }).
		WithSecrets(fakeRunSecrets{{Name: "PERSONAL_KEY"}})
	for _, tc := range []struct {
		name           string
		pol            *sharedpolicy.Policy
		wantRunSecrets int
	}{
		{name: "shared without personal-secrets omits runSecrets", pol: sharedpolicy.ForTestShared(ID), wantRunSecrets: 0},
		{name: "shared with personal-secrets exposes runSecrets", pol: sharedpolicy.ForTestShared(ID, sharedpolicy.CapPersonalSecrets), wantRunSecrets: 1},
		{name: "nil policy fails closed", pol: nil, wantRunSecrets: 0},
		{name: "unshared vessel sees personal runSecrets", pol: sharedpolicy.Private(), wantRunSecrets: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := &RunHandler{Decider: runs.NewDecider(nil, reg, nil, nil)}
			r := httptest.NewRequest(http.MethodGet, "/agent/run/capabilities", nil)
			r = r.WithContext(moduleapi.WithViewer(r.Context(), moduleapi.Viewer{
				Surface: moduleapi.SurfaceAgent, Vessel: "ves-shared", VesselOwnerID: "owner-1", SharedPolicy: tc.pol,
			}))
			w := httptest.NewRecorder()
			handler.HandleCatalog(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
			}
			var payload struct {
				RunSecrets []moduleapi.RunSecret `json:"runSecrets"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if len(payload.RunSecrets) != tc.wantRunSecrets {
				t.Fatalf("runSecrets = %+v, want %d", payload.RunSecrets, tc.wantRunSecrets)
			}
		})
	}
}
