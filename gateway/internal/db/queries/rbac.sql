-- name: GetUserSubjectByID :one
-- What a permission check reads about a person: their email and stored IdP groups.
SELECT email, idp_groups, idp_groups_at FROM users WHERE id = $1;

-- name: ListUserSubjects :many
-- Everyone who has signed in (users rows are materialised at OIDC login).
SELECT id, email, display_name, idp_groups, idp_groups_at FROM users ORDER BY email;

-- name: SyncIdPGroups :execrows
UPDATE users SET idp_groups = sqlc.arg(groups)::text[], idp_groups_at = now() WHERE id = sqlc.arg(id);
