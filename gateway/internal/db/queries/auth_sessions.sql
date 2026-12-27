-- Queries for auth_sessions, the server side of the dashboard's session cookie.

-- name: CreateAuthSession :exec
INSERT INTO auth_sessions (token_hash, user_id, sub, email, name, refresh_token, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetAuthSession :one
-- The session a cookie names: by its current token, or its previous one rotated after prev_valid_since.
SELECT id, user_id, sub, email, name, expires_at, validated_at, rotated_at,
       (token_hash = sqlc.arg(token_hash))::bool AS current
FROM auth_sessions
WHERE token_hash = sqlc.arg(token_hash)
   OR (prev_token_hash = sqlc.arg(token_hash) AND rotated_at > sqlc.arg(prev_valid_since))
LIMIT 1;

-- name: RotateAuthSession :execrows
-- Only the first of several concurrent requests rotates; the rest keep the token they hold.
UPDATE auth_sessions
SET prev_token_hash = token_hash, token_hash = sqlc.arg(next_hash), rotated_at = now()
WHERE id = sqlc.arg(id) AND token_hash = sqlc.arg(current_hash) AND rotated_at <= sqlc.arg(due_before);

-- name: DeleteAuthSession :exec
DELETE FROM auth_sessions WHERE id = $1;

-- name: ListDueAuthSessions :many
-- Sessions still in use whose last re-validation is older than before and that hold a refresh token.
SELECT id, email, user_id::text AS user_id FROM auth_sessions
WHERE validated_at < sqlc.arg(before) AND rotated_at > sqlc.arg(active_since)
  AND refresh_token <> '' AND expires_at > now()
  AND NOT (id = ANY(COALESCE(sqlc.arg(skip_ids)::bigint[], '{}'::bigint[])))
ORDER BY validated_at
LIMIT sqlc.arg(max_rows);

-- name: TryLockAuthSessionRefresh :one
-- Held until the transaction ends. Read the token in a later statement: one started before the lock sees a stale row.
SELECT pg_try_advisory_xact_lock(hashtextextended('auth_sessions.refresh:' || sqlc.arg(id)::bigint::text, 0))::bool AS locked;

-- name: GetDueAuthSessionRefreshToken :one
SELECT refresh_token FROM auth_sessions
WHERE id = sqlc.arg(id) AND validated_at < sqlc.arg(due_before) AND refresh_token <> '' AND expires_at > now();

-- name: MarkAuthSessionValidated :exec
UPDATE auth_sessions SET refresh_token = $2, validated_at = now() WHERE id = $1;

-- name: DeleteEndedAuthSessions :execrows
DELETE FROM auth_sessions
WHERE expires_at <= now()
   OR rotated_at <= sqlc.arg(inactive_before)
   OR CASE
          WHEN sqlc.narg(grace_before)::timestamptz IS NOT NULL AND validated_at < sqlc.narg(grace_before)
          THEN pg_try_advisory_xact_lock(hashtextextended('auth_sessions.refresh:' || id::bigint::text, 0))
          ELSE false
      END;

-- name: GetAuthSessionByID :one
-- The session a host cookie names; host cookies hold its id, never its token.
SELECT id, user_id, sub, email, name, expires_at, validated_at, rotated_at
FROM auth_sessions WHERE id = $1;

-- name: SpendAuthHostTicket :execrows
-- Inserts one row the first time a nonce is spent; spent nonces past their expiry go on the way.
WITH expired AS (DELETE FROM auth_host_tickets WHERE expires_at < now())
INSERT INTO auth_host_tickets (nonce, expires_at) VALUES (sqlc.arg(nonce), sqlc.arg(expires_at))
ON CONFLICT (nonce) DO NOTHING;
