-- The authority over every approval: no UPDATE path rewrites script, args, script_sha256 or
-- database_access (an edit is a new row), and runs_used only grows, inside the start's guarded UPDATE.
CREATE TABLE IF NOT EXISTS write_runs.agent_runs (
  id               bigserial   PRIMARY KEY,
  vessel_name      text        NOT NULL,
  session_key      text        NOT NULL DEFAULT '',
  author_email     text        NOT NULL DEFAULT '',
  slug             text        NOT NULL DEFAULT '',
  intent           text        NOT NULL DEFAULT '',
  blast_radius     text        NOT NULL DEFAULT '',
  script           text        NOT NULL,
  args             text[]      NOT NULL DEFAULT '{}',
  script_sha256    text        NOT NULL,
  capabilities     text[]      NOT NULL DEFAULT '{}',
  dry_run_output   text        NOT NULL DEFAULT '',
  status           text        NOT NULL DEFAULT 'proposed',
  approver_email   text        NOT NULL DEFAULT '',
  approved_at      timestamptz,
  grant_expires_at timestamptz,
  max_runs         integer     NOT NULL DEFAULT 1,
  runs_used        integer     NOT NULL DEFAULT 0,
  reject_reason    text        NOT NULL DEFAULT '',
  timeout_seconds  integer     NOT NULL DEFAULT 900,
  -- Hands out agent_run_events.seq under this row's lock; max(seq)+1 would drop a log chunk.
  event_seq        integer     NOT NULL DEFAULT 0,
  started_at       timestamptz,
  finished_at      timestamptz,
  exit_code        integer,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  claimed_at       timestamptz,
  heartbeat_at     timestamptz,
  database_access  jsonb       NOT NULL DEFAULT '[]',
  -- The run pod a claim must come from; NULL for a run its vessel's own runner sidecar executes.
  pod_name         text,
  -- Counts the run's pods; unlike runs_used a refund never lowers it, so no pod name is reused.
  pod_attempt      integer     NOT NULL DEFAULT 0,
  -- Canonical AccessGrant JSON bytes: json, not jsonb, keeps them byte-exact for the runner's hash.
  access_grants    json        NOT NULL DEFAULT '[]',
  author_id        text        NOT NULL DEFAULT '',
  approver_id      text        NOT NULL DEFAULT '',
  CONSTRAINT agent_runs_status_check CHECK (status IN
    ('proposed', 'approved', 'running', 'succeeded', 'failed', 'rejected', 'expired', 'withdrawn')),
  CONSTRAINT agent_runs_budget_check CHECK (runs_used <= max_runs),
  CONSTRAINT agent_runs_max_runs_check CHECK (max_runs >= 1)
);
CREATE INDEX IF NOT EXISTS agent_runs_approved_idx ON write_runs.agent_runs (grant_expires_at) WHERE status = 'approved';
CREATE UNIQUE INDEX IF NOT EXISTS agent_runs_one_running_per_vessel ON write_runs.agent_runs (vessel_name) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS agent_runs_pending_idx ON write_runs.agent_runs (created_at DESC) WHERE status = 'proposed';
CREATE INDEX IF NOT EXISTS agent_runs_recency_idx ON write_runs.agent_runs (created_at DESC);
CREATE INDEX IF NOT EXISTS agent_runs_vessel_idx ON write_runs.agent_runs (vessel_name, created_at DESC);

-- The audit trail and the log: append-only, readable after the pod and its volume are gone.
CREATE TABLE IF NOT EXISTS write_runs.agent_run_events (
  id        bigserial   PRIMARY KEY,
  run_id    bigint      NOT NULL REFERENCES write_runs.agent_runs (id) ON DELETE CASCADE,
  seq       integer     NOT NULL,
  kind      text        NOT NULL,
  actor     text        NOT NULL DEFAULT '',
  stream    text        NOT NULL DEFAULT '',
  body      text        NOT NULL DEFAULT '',
  exit_code integer,
  at        timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT agent_run_events_kind_check CHECK (kind IN
    ('proposed', 'approved', 'rejected', 'started', 'log', 'finished', 'expired', 'withdrawn')),
  CONSTRAINT agent_run_events_stream_check CHECK (stream IN ('', 'stdout', 'stderr'))
);
CREATE UNIQUE INDEX IF NOT EXISTS agent_run_events_run_seq_idx ON write_runs.agent_run_events (run_id, seq);
