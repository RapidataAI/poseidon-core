-- name: UpsertTokenUsage :exec
INSERT INTO claude.claude_token_usage (secret_name, token_id, five_hour_percent, five_hour_resets_at,
                                       seven_day_percent, seven_day_resets_at, observed_at)
VALUES (sqlc.arg(secret_name), sqlc.arg(token_id), sqlc.narg(five_hour_percent), sqlc.narg(five_hour_resets_at),
        sqlc.narg(seven_day_percent), sqlc.narg(seven_day_resets_at), now())
ON CONFLICT (secret_name, token_id) DO UPDATE SET
  five_hour_percent   = EXCLUDED.five_hour_percent,
  five_hour_resets_at = EXCLUDED.five_hour_resets_at,
  seven_day_percent   = EXCLUDED.seven_day_percent,
  seven_day_resets_at = EXCLUDED.seven_day_resets_at,
  observed_at         = EXCLUDED.observed_at;

-- name: ListTokenUsage :many
-- An entry keeps its id when its person's Secret is renamed, so the row under the old name lingers.
SELECT DISTINCT ON (token_id) * FROM claude.claude_token_usage WHERE token_id = ANY(sqlc.arg(token_ids)::text[])
ORDER BY token_id, observed_at DESC;
