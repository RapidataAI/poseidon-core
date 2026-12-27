-- One dynamically registered (RFC 7591) public client per authorization server, redirect URI and scope set.
CREATE TABLE IF NOT EXISTS mcp.oauth_clients (
  issuer       text        NOT NULL,
  redirect_uri text        NOT NULL,
  client_id    text        NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  scopes       text        NOT NULL,
  PRIMARY KEY (issuer, redirect_uri, scopes)
);

-- A write tools/call to an oauth MCP server is held here until the account owner decides.
-- sha256 covers (server, tool, arguments) of every call in order; an approval must carry it.
CREATE TABLE IF NOT EXISTS mcp.mcp_change_sets (
  id            bigserial   PRIMARY KEY,
  vessel_name   text        NOT NULL,
  session_key   text        NOT NULL DEFAULT '',
  owner_id      text        NOT NULL,
  server_id     text        NOT NULL,
  server_title  text        NOT NULL DEFAULT '',
  mcp_url       text        NOT NULL,
  state         text        NOT NULL DEFAULT 'pending',
  summary       text        NOT NULL DEFAULT '',
  sha256        text        NOT NULL,
  decided_by    text,
  decided_at    timestamptz,
  reject_reason text        NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  finished_at   timestamptz,
  -- The teammate whose session held the set for owner_id; '' when it is the owner's own.
  proposed_by   text        NOT NULL DEFAULT '',
  CONSTRAINT mcp_change_sets_state_check CHECK (state IN
    ('pending', 'approved', 'rejected', 'expired', 'executed', 'failed', 'withdrawn'))
);
CREATE INDEX IF NOT EXISTS mcp_change_sets_approved_idx ON mcp.mcp_change_sets (decided_at) WHERE state = 'approved';
CREATE UNIQUE INDEX IF NOT EXISTS mcp_change_sets_one_pending_idx ON mcp.mcp_change_sets (vessel_name, session_key, server_id, owner_id)
  WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS mcp_change_sets_owner_pending_idx ON mcp.mcp_change_sets (owner_id) WHERE state = 'pending';

CREATE TABLE IF NOT EXISTS mcp.mcp_change_calls (
  change_set_id bigint  NOT NULL REFERENCES mcp.mcp_change_sets (id) ON DELETE CASCADE,
  seq           integer NOT NULL,
  tool          text    NOT NULL,
  tool_title    text    NOT NULL DEFAULT '',
  arguments     text    NOT NULL,
  result        text,
  is_error      boolean NOT NULL DEFAULT false,
  executed_at   timestamptz,
  PRIMARY KEY (change_set_id, seq)
);

-- A person lets a teammate's sessions propose write calls to one of their connected servers.
CREATE TABLE IF NOT EXISTS mcp.mcp_delegations (
  target_id   text        NOT NULL,
  proposer_id text        NOT NULL,
  server_id   text        NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (target_id, proposer_id, server_id)
);
