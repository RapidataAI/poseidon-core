-- A lesson is one rule a dream nominated for the org's packs; a hit is one person holding it.
CREATE TABLE IF NOT EXISTS memory.lessons (
  id          bigserial   PRIMARY KEY,
  target      text        NOT NULL,
  body        text        NOT NULL,
  status      text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'promoted', 'dismissed')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  decided_by  text,
  decided_at  timestamptz,
  vessel      text
);

CREATE TABLE IF NOT EXISTS memory.lesson_hits (
  lesson_id   bigint      NOT NULL REFERENCES memory.lessons (id) ON DELETE CASCADE,
  owner_id    text        NOT NULL,
  memory_path text        NOT NULL,
  at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (lesson_id, owner_id)
);

-- People whose dreams nominate nothing.
CREATE TABLE IF NOT EXISTS memory.lesson_optouts (
  owner_id text        PRIMARY KEY,
  at       timestamptz NOT NULL DEFAULT now()
);
