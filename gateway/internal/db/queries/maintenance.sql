-- name: GetMaintenance :one
SELECT * FROM maintenance WHERE id;

-- name: SetMaintenance :one
UPDATE maintenance SET
  enabled    = sqlc.arg(enabled),
  message    = sqlc.arg(message),
  ends_at    = sqlc.narg(ends_at),
  changed_by = CASE WHEN enabled = sqlc.arg(enabled) THEN changed_by ELSE sqlc.arg(changed_by) END,
  changed_at = CASE WHEN enabled = sqlc.arg(enabled) THEN changed_at ELSE now() END
WHERE id
RETURNING *;
