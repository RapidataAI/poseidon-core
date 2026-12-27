-- name: GetSidebarRules :one
SELECT src, updated_at FROM sidebar_rules WHERE user_id = @user_id;

-- name: PutSidebarRules :exec
INSERT INTO sidebar_rules (user_id, src, updated_at) VALUES (@user_id, @src, now())
ON CONFLICT (user_id) DO UPDATE SET src = EXCLUDED.src, updated_at = now();
