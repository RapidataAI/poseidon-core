-- name: ListDreams :many
SELECT owner_id, rev, vessel, started_at FROM memory.dreams;

-- name: PutDream :exec
INSERT INTO memory.dreams (owner_id, rev, vessel, started_at) VALUES ($1, $2, $3, now())
ON CONFLICT (owner_id) DO UPDATE SET rev = EXCLUDED.rev, vessel = EXCLUDED.vessel, started_at = now();

-- name: DreamRev :one
SELECT rev FROM memory.dreams WHERE owner_id = $1 AND vessel = $2;
