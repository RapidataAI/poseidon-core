-- reply_id is NULL for a picture on the thread's own comment.
CREATE TABLE IF NOT EXISTS threads.images (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  thread_id  uuid NOT NULL REFERENCES threads.threads(id) ON DELETE CASCADE,
  reply_id   uuid REFERENCES threads.replies(id) ON DELETE CASCADE,
  filename   text NOT NULL DEFAULT '',
  mime       text NOT NULL,
  data       bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS images_by_thread_idx ON threads.images (thread_id, created_at);
