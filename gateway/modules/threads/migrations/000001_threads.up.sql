-- subject is "<module id>:<key>" of what the thread is on; anchor is that module's JSON for where.
CREATE TABLE IF NOT EXISTS threads.threads (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  subject      text NOT NULL,
  anchor       jsonb NOT NULL DEFAULT '{}',
  quote        text NOT NULL DEFAULT '',
  body         text NOT NULL,
  author_email text NOT NULL,
  author_name  text NOT NULL DEFAULT '',
  vessel_name  text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  resolved_at  timestamptz,
  resolved_by  text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS threads_by_subject_idx ON threads.threads (subject, created_at);

CREATE TABLE IF NOT EXISTS threads.replies (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  thread_id    uuid NOT NULL REFERENCES threads.threads(id) ON DELETE CASCADE,
  author_kind  text NOT NULL,
  author_email text NOT NULL DEFAULT '',
  author_name  text NOT NULL DEFAULT '',
  body         text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT replies_author_kind_check CHECK (author_kind IN ('human', 'poseidon'))
);
CREATE INDEX IF NOT EXISTS replies_by_thread_idx ON threads.replies (thread_id, created_at);
