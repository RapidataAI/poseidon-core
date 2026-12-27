-- The run this one corrects, which its reviewer compares it with.
ALTER TABLE write_runs.agent_runs ADD COLUMN IF NOT EXISTS replaces_id bigint;
