-- name: ListModuleSettings :many
SELECT s.module_id, s.key, s.value, s.updated_at, u.email AS updated_by
FROM module_settings s LEFT JOIN users u ON u.id = s.updated_by;

-- name: SaveModuleSettings :exec
-- Writes and removes one module's rows in one statement; no key is in both lists.
WITH removed AS (
  DELETE FROM module_settings WHERE module_id = sqlc.arg(module_id) AND key = ANY (sqlc.arg(removed)::text[])
)
INSERT INTO module_settings (module_id, key, value, updated_by)
SELECT sqlc.arg(module_id), k.key, (sqlc.arg(texts)::text[])[k.i], sqlc.arg(updated_by)::uuid
FROM unnest(sqlc.arg(keys)::text[]) WITH ORDINALITY AS k (key, i)
ON CONFLICT (module_id, key) DO UPDATE
  SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now();
