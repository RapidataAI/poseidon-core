-- Queries for agent_runs + agent_run_events — the propose → approve → run loop
-- ("Write access for Poseidon"), compiled by sqlc into the module's sqlc package.
--
-- Note what is NOT here: no statement updates `script`, `args`, `script_sha256`
-- or `capabilities` after the insert. That absence is the immutability
-- invariant — a changed script is a new row with a new hash, so an approval can
-- never carry across a content change.

-- name: InsertAgentRun :one
-- Register a proposal. Status starts at 'proposed'; the grant columns stay empty
-- until a human approves, so a row created here confers nothing.
INSERT INTO write_runs.agent_runs (
  vessel_name, session_key, author_email, slug, intent, blast_radius,
  script, args, script_sha256, capabilities, dry_run_output, timeout_seconds, access_grants, author_id,
  replaces_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, sqlc.narg(replaces_id))
RETURNING *;

-- name: GetAgentRun :one
SELECT * FROM write_runs.agent_runs WHERE id = $1;

-- name: ApproveAgentRun :one
-- Create the grant: bind the approval to this row (whose hash is already fixed)
-- with a capability set, a TTL and a re-run budget. Guarded on status='proposed'
-- so a second approver can't re-approve — or widen — an already-decided run, and
-- so approving a rejected run is a no-op rather than a resurrection.
--
-- capabilities is re-stated rather than inherited: the approver may NARROW the
-- set (the caller validates it is a subset of what was proposed), which is the
-- one edit that doesn't change what bytes run.
UPDATE write_runs.agent_runs
SET status           = 'approved',
    approver_email   = $2,
    approver_id      = sqlc.arg(approver_id)::text,
    approved_at      = now(),
    grant_expires_at = $3,
    max_runs         = $4,
    capabilities     = $5,
    updated_at       = now()
WHERE id = $1 AND status = 'proposed'
RETURNING *;

-- name: RejectAgentRun :one
-- Decline a proposal with a reason, which is delivered back into the session as
-- a prompt. Terminal: there is no path from rejected to approved.
UPDATE write_runs.agent_runs
SET status        = 'rejected',
    approver_email = $2,
    approver_id   = sqlc.arg(approver_id)::text,
    reject_reason = $3,
    updated_at    = now()
WHERE id = $1 AND status = 'proposed'
RETURNING *;

-- name: WithdrawAgentRun :one
-- The proposing session takes back its own run before it executes; an unspent grant goes with it.
UPDATE write_runs.agent_runs
SET status        = 'withdrawn',
    reject_reason = $3,
    updated_at    = now()
WHERE id = $1 AND vessel_name = $2 AND status IN ('proposed', 'approved')
RETURNING *;

-- name: StartAgentRun :one
-- Spend one unit of the grant and move the run to 'running'. Every gate lives in
-- the WHERE clause so the check and the spend are one atomic statement: two
-- concurrent starts cannot both consume the last run, and a start cannot slip
-- past an expired TTL between a separate read and write.
--
-- A run in 'succeeded'/'failed' is startable again while budget and TTL hold —
-- that is the re-run case ("run it" a second time), and it is why runs_used, not
-- status, is the budget. pod_name is runspec.RunPodName of the new pod_attempt in pod mode (a refund never
-- lowers it, so a pod name is never reused), and the
-- unique index agent_runs_one_running_per_vessel refuses a second running execution on one disk.
-- The format() below must stay runspec.RunPodName(id, attempt); TestRunPodsIntegration checks they agree.
UPDATE write_runs.agent_runs
SET status     = 'running',
    runs_used  = runs_used + 1,
    started_at = now(),
    finished_at = NULL,
    exit_code  = NULL,
    claimed_at = NULL,
    heartbeat_at = NULL,
    pod_attempt = pod_attempt + 1,
    pod_name   = CASE WHEN sqlc.arg(in_pod)::bool THEN format('run-%s-%s', id, pod_attempt + 1) END,
    updated_at = now()
WHERE id = $1
  AND status IN ('approved', 'succeeded', 'failed')
  AND runs_used < max_runs
  AND grant_expires_at IS NOT NULL
  AND grant_expires_at > now()
RETURNING *;

-- name: FinishAgentRun :one
-- Close out an execution with the exit code the runner reported. Guarded on
-- 'running' so a duplicate report (a retrying runner) is a no-op, and with
-- check_pod on the reporter's pod (NULL for a sidecar), so an earlier attempt's pod cannot close this one.
UPDATE write_runs.agent_runs
SET status      = $2,
    exit_code   = $3,
    finished_at = now(),
    updated_at  = now()
WHERE id = $1 AND status = 'running'
  AND (NOT sqlc.arg(check_pod)::bool OR pod_name IS NOT DISTINCT FROM sqlc.narg(pod_name))
RETURNING *;

-- name: RefundAgentRun :one
-- Fail an execution no runner claimed, so nothing ran, and give its unit back for a fresh start; only
-- while it is still recorded in the pod (and optional pod_attempt) the caller saw.
UPDATE write_runs.agent_runs
SET status      = 'failed',
    runs_used   = runs_used - 1,
    exit_code   = $2,
    finished_at = now(),
    updated_at  = now()
WHERE id = $1 AND status = 'running' AND claimed_at IS NULL
  AND pod_name IS NOT DISTINCT FROM sqlc.narg(pod_name)
  AND (NOT sqlc.arg(check_attempt)::bool OR pod_attempt = sqlc.arg(pod_attempt))
RETURNING *;

-- name: ExpireAgentRun :one
-- Retire a grant whose TTL passed or whose budget is spent, so the dashboard
-- stops offering a run that would 409 and the session's card stops flagging.
UPDATE write_runs.agent_runs
SET status = 'expired', updated_at = now()
WHERE id = $1 AND status IN ('proposed', 'approved')
RETURNING *;

-- name: ExpireStaleAgentRuns :many
-- Sweep every grant that has outlived its TTL (or spent its budget) plus every
-- proposal nobody decided within the proposal TTL passed in $1. Returns the
-- affected rows so the caller can tell each vessel its window closed.
UPDATE write_runs.agent_runs
SET status = 'expired', updated_at = now()
WHERE (status = 'approved' AND (grant_expires_at <= now() OR runs_used >= max_runs))
   OR (status = 'proposed' AND created_at <= now() - $1::interval)
RETURNING *;

-- name: ListAgentRuns :many
-- The team-wide audit feed, newest first. Bounded by the caller.
SELECT * FROM write_runs.agent_runs ORDER BY created_at DESC LIMIT $1;

-- name: ListAgentRunsPage :many
-- A page of runs for the write-runs.runs service, newest first; an empty filter matches every run.
SELECT * FROM write_runs.agent_runs
WHERE (sqlc.arg(vessel_name)::text = '' OR vessel_name = sqlc.arg(vessel_name)::text)
  AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)::text)
  AND (sqlc.arg(before_id)::bigint = 0 OR id < sqlc.arg(before_id)::bigint)
ORDER BY id DESC LIMIT sqlc.arg(row_limit);

-- name: CountProposedAgentRuns :one
-- The Write runs tab's badge: proposals waiting for anyone, and those the person authored.
SELECT count(*) AS proposed,
  count(*) FILTER (WHERE author_id = sqlc.arg(author_id)::text AND author_id <> '') AS mine
FROM write_runs.agent_runs WHERE status = 'proposed';

-- name: ListAgentRunsForVessel :many
-- One session's runs, newest first — the agent's own status read and the
-- conversation's approval cards.
SELECT * FROM write_runs.agent_runs WHERE vessel_name = $1 ORDER BY created_at DESC LIMIT $2;

-- name: ListPendingAgentRunsForVessels :many
-- The proposals awaiting a human across a page of board cards, so the "needs
-- you" overlay is one query rather than one per card.
SELECT * FROM write_runs.agent_runs
WHERE status = 'proposed' AND vessel_name = ANY($1::text[])
ORDER BY created_at DESC;

-- name: ClaimNextAgentRunForVessel :one
-- Hand the vessel's runner its next execution, CONSUMING the claim: the same
-- started run can never be handed out twice, because the claim stamp and the
-- eligibility check are one atomic statement.
UPDATE write_runs.agent_runs
SET claimed_at = now(),
    updated_at = now()
WHERE id = (
  SELECT r.id FROM write_runs.agent_runs AS r
  WHERE r.vessel_name = $1 AND r.status = 'running' AND r.claimed_at IS NULL AND r.pod_name IS NULL
  ORDER BY r.started_at
  LIMIT 1
  FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ClaimAgentRun :one
-- The targeted form: claim one specific run. Same consuming semantics; the
-- vessel guard is redundant with the caller's own check but keeps a cross-vessel
-- claim impossible at the statement level.
UPDATE write_runs.agent_runs
SET claimed_at = now(),
    updated_at = now()
WHERE id = $1 AND vessel_name = $2 AND status = 'running' AND claimed_at IS NULL
  AND pod_name IS NOT DISTINCT FROM sqlc.narg(pod_name)
RETURNING *;

-- name: FailUnlaunchedAgentRuns :many
-- In pod mode nothing claims an execution started for a vessel's sidecar; fail it now, not at the claim window.
-- Nothing ran, so the unit is given back.
UPDATE write_runs.agent_runs
SET status = 'failed', runs_used = runs_used - 1, finished_at = now(), updated_at = now()
WHERE status = 'running' AND claimed_at IS NULL AND pod_name IS NULL
RETURNING *;

-- name: ListAgentRunsRunningInPods :many
-- The executions the run pods worker checks against their pods; a just-started one may not have its pod yet.
SELECT * FROM write_runs.agent_runs
WHERE status = 'running' AND pod_name IS NOT NULL
  AND started_at + make_interval(secs => sqlc.arg(started_before_seconds)::int) <= now();

-- name: HeartbeatAgentRun :one
UPDATE write_runs.agent_runs
SET heartbeat_at = now()
WHERE id = $1 AND status = 'running' AND pod_name IS NOT DISTINCT FROM sqlc.narg(pod_name)
RETURNING *;

-- name: FailStuckAgentRuns :many
-- Fail executions no report will ever close: the runner crashed, the pod was
-- evicted mid-run, or no runner ever claimed the run. A row left in 'running'
-- would also wedge the one-run-at-a-time guard.
--
-- A heartbeating runner kills its own script, so its run fails here only once
-- the heartbeats stop for heartbeat_grace_seconds: the runner or its pod is gone.
-- A runner that never heartbeats enforces timeout_seconds as a wall clock from
-- claimed_at — never started_at, since waking a slept pod can take minutes — and
-- grace_seconds past it keeps this from racing a run about to report.
-- An unclaimed run has no script executing; it fails once claim_window_seconds
-- pass since started_at without a claim. The claim UPDATE is guarded on
-- 'running', so a run failed here can never be claimed afterwards.
UPDATE write_runs.agent_runs
SET status      = 'failed',
    finished_at = now(),
    updated_at  = now()
WHERE status = 'running'
  AND started_at IS NOT NULL
  AND (
    (claimed_at IS NOT NULL AND heartbeat_at IS NOT NULL
      AND heartbeat_at + make_interval(secs => sqlc.arg(heartbeat_grace_seconds)::int) <= now())
    OR
    (claimed_at IS NOT NULL AND heartbeat_at IS NULL
      AND claimed_at + make_interval(secs => timeout_seconds + sqlc.arg(grace_seconds)::int) <= now())
    OR
    (claimed_at IS NULL
      AND started_at + make_interval(secs => sqlc.arg(claim_window_seconds)::int) <= now())
  )
RETURNING *;


-- name: InsertAgentRunEvent :one
-- Append one audit/log record, taking seq from the parent run's counter.
--
-- The CTE is what makes this safe under concurrency: incrementing
-- agent_runs.event_seq takes a row lock, so two writers are serialized and each
-- gets a distinct sequence. The obvious alternative — SELECT max(seq)+1 from the
-- events table — is a read-then-write race: the runner pumps stdout and stderr
-- from two goroutines, both would read the same max, and one insert would lose to
-- the unique (run_id, seq) index. That is a DROPPED LINE of the audit log, which
-- is precisely what this table exists to prevent.
WITH next_seq AS (
  UPDATE write_runs.agent_runs SET event_seq = event_seq + 1
  WHERE id = $1
  RETURNING event_seq
)
INSERT INTO write_runs.agent_run_events (run_id, seq, kind, actor, stream, body, exit_code)
SELECT $1, next_seq.event_seq, $2, $3, $4, $5, $6 FROM next_seq
RETURNING *;

-- name: ListAgentRunEvents :many
-- One run's full trail in order — the audit view, and how the log is rendered
-- for a run whose pod is long gone.
SELECT * FROM write_runs.agent_run_events WHERE run_id = $1 ORDER BY seq LIMIT $2;

-- name: AgentRunLog :many
-- Just the output chunks, for reconstructing stdout/stderr without the state
-- transitions interleaved.
SELECT * FROM write_runs.agent_run_events
WHERE run_id = $1 AND kind = 'log'
ORDER BY seq LIMIT $2;
