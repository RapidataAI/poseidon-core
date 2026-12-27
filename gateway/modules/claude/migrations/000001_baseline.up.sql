-- Latest 5-hour and weekly subscription usage per pool entry, as its sessions last reported it.
CREATE TABLE IF NOT EXISTS claude.claude_token_usage (
  secret_name         text        NOT NULL,
  token_id            text        NOT NULL,
  five_hour_percent   real,
  five_hour_resets_at timestamptz,
  seven_day_percent   real,
  seven_day_resets_at timestamptz,
  observed_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (secret_name, token_id)
);
