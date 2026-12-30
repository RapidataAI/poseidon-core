-- Queries for the DB→K8s bridge: spawn requests on the vessels row. Compiled by sqlc into
-- gateway/internal/db/sqlc.

-- name: EnqueueSpawn :exec
-- Asks for a vessel's CR, in the same transaction as the records that go with it. The
-- name is the idempotency key: applying the request twice creates the CR once.
INSERT INTO vessels (name, owner_id, spawn_spec, shared_ever)
VALUES (@name, @owner_id, @spawn_spec, @shared_ever::bool)
ON CONFLICT (name) DO UPDATE SET spawn_spec = EXCLUDED.spawn_spec,
  spawn_applied_at = NULL, spawn_attempts = 0, spawn_error = NULL,
  shared_ever = vessels.shared_ever OR EXCLUDED.shared_ever;

-- name: ListPendingSpawns :many
-- Spawn requests not yet applied and not parked after max_attempts failures.
SELECT name, spawn_spec, spawn_attempts FROM vessels
WHERE spawn_spec IS NOT NULL AND spawn_applied_at IS NULL AND spawn_attempts < @max_attempts::int
ORDER BY spawn_attempts, name
LIMIT @lim;

-- name: MarkSpawnApplied :exec
UPDATE vessels SET spawn_applied_at = now(), spawn_error = NULL WHERE name = $1;

-- name: FailSpawn :exec
-- Records a failed apply; attempts reaching the cap parks the request.
UPDATE vessels SET spawn_attempts = @attempts, spawn_error = @error WHERE name = @name;

-- name: SpawnFailure :one
-- Why a vessel's requested spawn has not been applied, "" while nothing failed.
SELECT COALESCE((SELECT spawn_error FROM vessels
  WHERE name = @name AND spawn_spec IS NOT NULL AND spawn_applied_at IS NULL), '')::text;

-- name: ResumableVessel :one
-- A gone vessel's owner and its last spawn request (NULL for one the dashboard created directly).
SELECT v.owner_id::text AS owner_id, v.spawn_spec FROM vessels v
WHERE v.name = $1 AND v.gone_at IS NOT NULL AND v.owner_id IS NOT NULL;

-- name: VesselChatKeys :many
-- Every chat a vessel hosts, as its id, source and key, oldest first.
SELECT id, source, external_key FROM chats WHERE vessel = $1 ORDER BY created_at;
