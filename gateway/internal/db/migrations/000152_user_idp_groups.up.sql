-- The identity provider's groups as of the last login or session re-check; bindings match them.
ALTER TABLE users ADD COLUMN idp_groups text[] NOT NULL DEFAULT '{}', ADD COLUMN idp_groups_at timestamptz;
