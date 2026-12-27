-- Core's schema at version 150, replacing the history that releases up to v0.1.190 carry. A
-- database migrated short of 150 boots one of those first (db.requireBaseline refuses it).

-- new_chat_id draws its random tail from gen_random_bytes.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Users and sign-in

CREATE TABLE users (
  id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  email             text        NOT NULL UNIQUE CONSTRAINT users_email_canonical CHECK (email = lower(btrim(email))),
  display_name      text        NOT NULL,
  roles             text[]      NOT NULL DEFAULT '{}',
  created_at        timestamptz NOT NULL DEFAULT now(),
  avatar_data       bytea,
  avatar_mime       text,
  avatar_updated_at timestamptz,
  handle            text        NOT NULL UNIQUE DEFAULT 'usr-' || substr(replace(gen_random_uuid()::text, '-', ''), 1, 16)
);

CREATE TABLE user_identities (
  user_id     uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  kind        text        NOT NULL,
  issuer      text        NOT NULL,
  external_id text        NOT NULL,
  label       text        NOT NULL DEFAULT '',
  linked_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (kind, issuer, external_id),
  UNIQUE (user_id, kind, issuer)
);

CREATE TABLE user_profiles (
  user_id       uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  settings      jsonb       NOT NULL DEFAULT '{}',
  updated_at    timestamptz NOT NULL DEFAULT now(),
  shared_policy jsonb
);

CREATE TABLE sidebar_rules (
  user_id    uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  src        text        NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE auth_sessions (
  id              bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  token_hash      bytea       NOT NULL UNIQUE,
  prev_token_hash bytea       NOT NULL DEFAULT '\x',
  sub             text        NOT NULL,
  email           text        NOT NULL,
  name            text        NOT NULL DEFAULT '',
  refresh_token   text        NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  expires_at      timestamptz NOT NULL,
  validated_at    timestamptz NOT NULL DEFAULT now(),
  rotated_at      timestamptz NOT NULL DEFAULT now(),
  user_id         uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE
);
CREATE INDEX auth_sessions_prev_token_hash ON auth_sessions (prev_token_hash) WHERE prev_token_hash <> '\x';
CREATE INDEX auth_sessions_user_id_idx ON auth_sessions (user_id);
CREATE INDEX auth_sessions_validated_at ON auth_sessions (validated_at);

CREATE TABLE auth_host_tickets (
  nonce      text        PRIMARY KEY,
  expires_at timestamptz NOT NULL
);
CREATE INDEX auth_host_tickets_expires_at ON auth_host_tickets (expires_at);

CREATE TABLE account_link_codes (
  code_hash  bytea       PRIMARY KEY,
  user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX account_link_codes_user_id_idx ON account_link_codes (user_id, created_at DESC);

-- Chats and messages

-- Mirrors pkg/ids.NewChat: "cht_", 7 base62 chars of ms since 2024-01-01 UTC, 7 random.
CREATE FUNCTION new_chat_id(at timestamptz) RETURNS text LANGUAGE plpgsql VOLATILE AS $$
DECLARE
  alphabet constant text := '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz';
  ms bigint := floor(extract(epoch FROM at - timestamptz '2024-01-01 00:00:00+00') * 1000);
  stamp text := '';
  tail text := '';
  b bytea := gen_random_bytes(7);
BEGIN
  FOR i IN 1..7 LOOP
    stamp := substr(alphabet, (ms % 62)::int + 1, 1) || stamp;
    ms := ms / 62;
    tail := tail || substr(alphabet, get_byte(b, i - 1) % 62 + 1, 1);
  END LOOP;
  RETURN 'cht_' || stamp || tail;
END $$;

CREATE TABLE chats (
  id                 text        PRIMARY KEY DEFAULT new_chat_id(now()),
  author_id          uuid        NOT NULL REFERENCES users (id),
  source             text        NOT NULL,
  external_key       text,
  title              text,
  status             text        NOT NULL DEFAULT 'active',
  created_at         timestamptz NOT NULL DEFAULT now(),
  last_message_at    timestamptz NOT NULL DEFAULT now(),
  parent_chat_id     text        REFERENCES chats (id),
  last_agent_turn_at timestamptz,
  completed_at       timestamptz,
  visibility         text        NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'org')),
  vessel             text,
  unlisted           boolean     NOT NULL DEFAULT false,
  prs_open_ready     boolean     NOT NULL DEFAULT false,
  preview            text        NOT NULL DEFAULT '',
  UNIQUE (source, external_key)
);
CREATE INDEX chats_author_active_idx ON chats (author_id, last_message_at DESC) WHERE status = 'active' AND NOT unlisted;
CREATE INDEX chats_author_idx ON chats (author_id);
CREATE INDEX chats_parent_idx ON chats (parent_chat_id);
CREATE INDEX chats_vessel_idx ON chats (vessel);

CREATE TABLE chat_members (
  chat_id             text        NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
  user_id             uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  share_role          text        CHECK (share_role IN ('viewer', 'collaborator')),
  shared_by           uuid        REFERENCES users (id),
  shared_at           timestamptz,
  access_requested_at timestamptz,
  read_at             timestamptz,
  PRIMARY KEY (chat_id, user_id),
  CHECK ((share_role IS NULL) = (shared_by IS NULL) AND (share_role IS NULL) = (shared_at IS NULL))
);
CREATE INDEX chat_members_asks_idx ON chat_members (chat_id) WHERE access_requested_at IS NOT NULL;
CREATE INDEX chat_members_user_idx ON chat_members (user_id);
CREATE INDEX chat_members_user_shared_idx ON chat_members (user_id, chat_id) WHERE share_role IS NOT NULL;

CREATE TABLE messages (
  id              uuid        NOT NULL DEFAULT gen_random_uuid(),
  chat_id         text        NOT NULL REFERENCES chats (id),
  seq             bigint      NOT NULL,
  role            text        NOT NULL,
  author_id       uuid        REFERENCES users (id),
  content         jsonb       NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  transcript_uuid text,
  content_tsv     tsvector    GENERATED ALWAYS AS (to_tsvector('english', left(content->>'text', 100000))) STORED,
  rewound_at      timestamptz,
  PRIMARY KEY (id, created_at),
  UNIQUE (chat_id, seq, created_at)
) PARTITION BY RANGE (created_at);
CREATE TABLE messages_default PARTITION OF messages DEFAULT;
CREATE INDEX messages_author_chat_idx ON messages (author_id, chat_id) WHERE author_id IS NOT NULL;
CREATE INDEX messages_content_tsv_idx ON messages USING gin (content_tsv) WHERE role IN ('user', 'assistant');

CREATE FUNCTION set_chat_preview() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.role = 'user' AND COALESCE(NEW.content->>'text', '') <> '' THEN
    UPDATE chats
    SET preview = left(NEW.content->>'text', 2000)
    WHERE id = NEW.chat_id AND preview = '';
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER messages_set_chat_preview AFTER INSERT ON messages
  FOR EACH ROW WHEN (NEW.role = 'user') EXECUTE FUNCTION set_chat_preview();

CREATE TABLE message_attachments (
  id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  author_id          uuid        NOT NULL,
  chat_id            text,
  vessel             text,
  mime               text        NOT NULL,
  filename           text,
  data               bytea       NOT NULL,
  created_at         timestamptz NOT NULL DEFAULT now(),
  message_id         uuid,
  message_created_at timestamptz,
  FOREIGN KEY (message_id, message_created_at) REFERENCES messages (id, created_at) ON DELETE CASCADE
);
CREATE INDEX message_attachments_author_idx ON message_attachments (author_id);
CREATE INDEX message_attachments_message_idx ON message_attachments (message_id) WHERE message_id IS NOT NULL;
CREATE INDEX message_attachments_unsent_idx ON message_attachments (created_at) WHERE message_id IS NULL AND chat_id IS NULL;

CREATE TABLE chat_tool_events (
  id          bigserial   PRIMARY KEY,
  chat_id     text        NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
  at          timestamptz NOT NULL DEFAULT now(),
  tool        text        NOT NULL,
  verb        text        NOT NULL,
  target      text        NOT NULL DEFAULT '',
  result      text        NOT NULL DEFAULT '',
  outcome     text        NOT NULL DEFAULT '' CHECK (outcome IN ('', 'ok', 'failed')),
  additions   integer     NOT NULL DEFAULT 0,
  deletions   integer     NOT NULL DEFAULT 0,
  plan        jsonb,
  detail      jsonb,
  duration_ms integer     NOT NULL DEFAULT 0,
  summary     text        NOT NULL DEFAULT ''
);
CREATE INDEX chat_tool_events_chat_id_idx ON chat_tool_events (chat_id, id);

-- Vessels and their pull requests

CREATE TABLE vessels (
  name             text        PRIMARY KEY,
  work_state       text        CHECK (work_state IN ('building', 'review', 'done', 'cancelled')),
  card_id          uuid,
  work_changed_at  timestamptz NOT NULL DEFAULT now(),
  spawn_spec       jsonb,
  spawn_applied_at timestamptz,
  spawn_attempts   integer     NOT NULL DEFAULT 0,
  spawn_error      text,
  owner_id         uuid        NOT NULL REFERENCES users (id),
  gone_at          timestamptz,
  shared_policy    jsonb,
  shared_ever      boolean     NOT NULL DEFAULT false
);
CREATE INDEX vessels_live_idx ON vessels (name) WHERE gone_at IS NULL;
CREATE INDEX vessels_spawn_pending_attempts_idx ON vessels (spawn_attempts, name) WHERE spawn_spec IS NOT NULL AND spawn_applied_at IS NULL;
CREATE INDEX vessels_work_state_idx ON vessels (name) WHERE work_state IS NOT NULL;

-- Module SQL reads vessel work through this view; its columns only grow (featureviews_test.go).
CREATE VIEW work_v AS
SELECT v.name AS vessel, v.work_state, u.email AS owner_email, u.display_name AS owner_name,
       v.card_id, NULL::text AS title, NULL::text AS brief, v.work_changed_at
FROM vessels v
JOIN users u ON u.id = v.owner_id
WHERE v.work_state IS NOT NULL;

CREATE TABLE prs (
  vessel     text    NOT NULL REFERENCES vessels (name) ON DELETE CASCADE,
  repo       text    NOT NULL,
  number     integer NOT NULL,
  session_key text   NOT NULL DEFAULT '',
  branch     text    NOT NULL DEFAULT '',
  head_sha   text    NOT NULL DEFAULT '',
  state      text    NOT NULL DEFAULT '',
  draft      boolean NOT NULL DEFAULT false,
  url        text    NOT NULL DEFAULT '',
  position   integer NOT NULL DEFAULT 0,
  provider   text    NOT NULL DEFAULT '',
  verified   boolean NOT NULL DEFAULT false,
  PRIMARY KEY (vessel, provider, repo, number)
);
CREATE INDEX prs_open_vessel_idx ON prs (vessel) WHERE state IN ('', 'open');
CREATE INDEX prs_repo_idx ON prs (repo);
CREATE INDEX prs_unmerged_repo_idx ON prs (vessel, repo) WHERE state IN ('', 'open', 'closed') AND repo <> '';

CREATE TABLE pr_watches (
  vessel      text        NOT NULL REFERENCES vessels (name) ON DELETE CASCADE,
  session_key text        NOT NULL DEFAULT '',
  provider    text        NOT NULL DEFAULT '',
  repo        text        NOT NULL,
  number      integer     NOT NULL,
  url         text        NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (vessel, session_key, provider, repo, number)
);
CREATE INDEX pr_watches_repo_number_idx ON pr_watches (lower(repo), number);

-- Skill and rule packs

CREATE TABLE pack_blobs (
  sha256  text  PRIMARY KEY,
  content bytea NOT NULL
);

CREATE TABLE pack_revisions (
  pack         text        NOT NULL,
  rev          bigint      NOT NULL,
  parent_rev   bigint,
  state        text        NOT NULL CHECK (state IN ('live', 'proposed', 'rejected', 'approved', 'outdated', 'withdrawn')),
  author_email text        NOT NULL,
  author_kind  text        NOT NULL CHECK (author_kind IN ('human', 'agent', 'system')),
  vessel       text,
  message      text        NOT NULL DEFAULT '',
  sha256       text        NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  session_key  text,
  decided_by   text,
  decided_at   timestamptz,
  applied_rev  bigint,
  author_id    uuid        REFERENCES users (id),
  PRIMARY KEY (pack, rev)
);
CREATE INDEX pack_revisions_live ON pack_revisions (pack, rev DESC) WHERE state = 'live';
CREATE INDEX pack_revisions_proposed ON pack_revisions (author_id) WHERE state = 'proposed';

CREATE TABLE pack_files (
  pack text   NOT NULL,
  rev  bigint NOT NULL,
  path text   NOT NULL,
  blob text   NOT NULL REFERENCES pack_blobs (sha256),
  PRIMARY KEY (pack, rev, path),
  FOREIGN KEY (pack, rev) REFERENCES pack_revisions (pack, rev)
);

-- Maintenance mode: one row; while enabled, only admins use Poseidon.

CREATE TABLE maintenance (
  id         boolean     PRIMARY KEY DEFAULT true CHECK (id),
  enabled    boolean     NOT NULL DEFAULT false,
  message    text        NOT NULL DEFAULT '',
  ends_at    timestamptz,
  changed_by text        NOT NULL DEFAULT '',
  changed_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO maintenance DEFAULT VALUES;
