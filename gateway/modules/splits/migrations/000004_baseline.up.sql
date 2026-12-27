-- A vessel's split proposal; decided_by/decided_at stay as the approval's audit trail.
CREATE TABLE IF NOT EXISTS splits.decompositions (
  id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  status       text        NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'approved', 'rejected', 'superseded')),
  requested_at timestamptz NOT NULL DEFAULT now(),
  decided_at   timestamptz,
  decided_by   uuid        REFERENCES public.users (id),
  auto         boolean     NOT NULL DEFAULT false,
  vessel_name  text,
  auto_grant   integer     NOT NULL DEFAULT 0 CHECK (auto_grant >= 0)
);
CREATE INDEX IF NOT EXISTS decompositions_vessel_idx ON splits.decompositions (vessel_name, status);

-- One subtask of a split; vessel is the child it spawned, which makes it the tree's edge.
CREATE TABLE IF NOT EXISTS splits.proposed_subtasks (
  id               uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
  decomposition_id uuid    NOT NULL REFERENCES splits.decompositions (id),
  repo             text,
  goal             text    NOT NULL,
  seed_prompt      text,
  ordinal          integer NOT NULL,
  model            text,
  detached         boolean NOT NULL DEFAULT false,
  effort           text,
  vessel           text    REFERENCES public.vessels (name) ON DELETE SET NULL,
  machine          text,
  -- When the parent was told its child stopped before finishing a turn.
  stall_noticed_at timestamptz
);
CREATE INDEX IF NOT EXISTS proposed_subtasks_decomp_idx ON splits.proposed_subtasks (decomposition_id, ordinal);
CREATE UNIQUE INDEX IF NOT EXISTS proposed_subtasks_vessel_idx ON splits.proposed_subtasks (vessel);
