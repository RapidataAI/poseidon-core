-- One row per person: the memory revision their last dream started from.
CREATE TABLE IF NOT EXISTS memory.dreams (
  owner_id   text        PRIMARY KEY,
  rev        bigint      NOT NULL,
  vessel     text        NOT NULL,
  started_at timestamptz NOT NULL DEFAULT now()
);
