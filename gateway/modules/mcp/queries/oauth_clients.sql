-- name: GetOAuthClient :one
SELECT client_id FROM mcp.oauth_clients WHERE issuer = $1 AND redirect_uri = $2 AND scopes = $3;

-- name: PutOAuthClient :exec
INSERT INTO mcp.oauth_clients (issuer, redirect_uri, scopes, client_id) VALUES ($1, $2, $3, $4)
ON CONFLICT (issuer, redirect_uri, scopes) DO UPDATE SET client_id = EXCLUDED.client_id, created_at = now();

-- name: DeleteOAuthClient :exec
DELETE FROM mcp.oauth_clients WHERE issuer = $1 AND redirect_uri = $2 AND scopes = $3;
