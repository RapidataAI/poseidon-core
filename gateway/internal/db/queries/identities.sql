-- Queries for user_identities: the accounts each person proved are theirs.

-- name: GetUserByIdentity :one
SELECT u.id, u.email, u.display_name, u.handle, u.created_at
FROM user_identities i JOIN users u ON u.id = i.user_id
WHERE i.kind = $1 AND i.issuer = $2 AND i.external_id = $3;

-- name: GetUserForUpdateByEmail :one
SELECT id, email, display_name, handle, created_at FROM users WHERE email = $1 FOR UPDATE;

-- name: UserHasIdentityKind :one
SELECT EXISTS (SELECT 1 FROM user_identities WHERE user_id = $1 AND kind = $2 AND issuer = $3)::bool;

-- name: InsertIdentity :execrows
-- Zero rows when the account is already linked, to this person or another.
INSERT INTO user_identities (user_id, kind, issuer, external_id, label)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: GetIdentityOwner :one
SELECT user_id FROM user_identities WHERE kind = $1 AND issuer = $2 AND external_id = $3;

-- name: RelabelIdentity :exec
UPDATE user_identities SET label = $4 WHERE kind = $1 AND issuer = $2 AND external_id = $3;

-- name: ListUserIdentities :many
SELECT kind, issuer, external_id, label, linked_at FROM user_identities WHERE user_id = $1 ORDER BY linked_at;

-- name: DeleteUserIdentity :execrows
-- A person's sign-in account is not theirs to drop: it is how they reach the dashboard at all.
DELETE FROM user_identities
WHERE user_id = $1 AND kind = $2 AND issuer = $3 AND external_id = $4 AND kind <> 'oidc';

-- name: InsertSignedInUser :one
INSERT INTO users (email, display_name) VALUES ($1, $2)
RETURNING id, email, display_name, handle, created_at;

-- name: UpdateUserContact :one
UPDATE users SET email = $2, display_name = $3 WHERE id = $1
RETURNING id, email, display_name, handle, created_at;

-- name: GetUserByID :one
SELECT id, email, display_name, handle, created_at FROM users WHERE id = $1;

-- name: InsertLinkCode :exec
INSERT INTO account_link_codes (code_hash, user_id, expires_at) VALUES ($1, $2, $3);

-- name: PruneLinkCodes :exec
-- Keeps a person's newest codes and drops their older and every expired one.
DELETE FROM account_link_codes c
WHERE c.expires_at <= now()
   OR (c.user_id = sqlc.arg(user_id) AND c.code_hash NOT IN (
        SELECT k.code_hash FROM account_link_codes k WHERE k.user_id = sqlc.arg(user_id)
        ORDER BY k.created_at DESC LIMIT sqlc.arg(keep)::int));

-- name: TakeLinkCode :one
-- Single use: the code is gone whether or not it is still valid.
DELETE FROM account_link_codes WHERE code_hash = $1 RETURNING user_id, expires_at;
