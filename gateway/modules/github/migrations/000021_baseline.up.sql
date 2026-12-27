-- Redelivered webhooks by X-GitHub-Delivery, seen by every replica (pkg/dedup.Shared).
CREATE TABLE IF NOT EXISTS github.webhook_deliveries (
  key     text        PRIMARY KEY,
  seen_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS webhook_deliveries_seen_at_idx ON github.webhook_deliveries (seen_at);

-- One row per Renovate PR triaged: the lifetime session count and the latest commit's vessel.
CREATE TABLE IF NOT EXISTS github.renovate_triages (
  repo        text        NOT NULL,
  number      integer     NOT NULL,
  sessions    integer     NOT NULL,
  head_sha    text        NOT NULL,
  vessel_name text        NOT NULL DEFAULT '',
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (repo, number)
);

-- The external-PR sweeper's replay watermarks, per PR.
CREATE TABLE IF NOT EXISTS github.pr_watermarks (
  repo                   text    NOT NULL,
  number                 integer NOT NULL,
  url                    text    NOT NULL DEFAULT '',
  events_synced_at       timestamptz,
  last_review_id         bigint  NOT NULL DEFAULT 0,
  last_issue_comment_id  bigint  NOT NULL DEFAULT 0,
  last_review_comment_id bigint  NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, number)
);
