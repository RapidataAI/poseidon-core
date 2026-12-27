-- name: LockPendingMCPChangeSet :one
SELECT * FROM mcp.mcp_change_sets
WHERE vessel_name = $1 AND session_key = $2 AND server_id = $3 AND owner_id = $4 AND state = 'pending'
FOR UPDATE;

-- name: ExpireMCPChangeSet :exec
UPDATE mcp.mcp_change_sets SET state = 'expired', finished_at = now() WHERE id = $1 AND state = 'pending';

-- name: InsertMCPChangeSet :one
INSERT INTO mcp.mcp_change_sets (vessel_name, session_key, owner_id, server_id, server_title, mcp_url, sha256, expires_at,
  proposed_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: SetMCPChangeSetHash :exec
UPDATE mcp.mcp_change_sets SET sha256 = $2 WHERE id = $1;

-- name: InsertMCPChangeCall :exec
INSERT INTO mcp.mcp_change_calls (change_set_id, seq, tool, tool_title, arguments) VALUES ($1, $2, $3, $4, $5);

-- name: ListMCPChangeCalls :many
SELECT * FROM mcp.mcp_change_calls WHERE change_set_id = $1 ORDER BY seq;

-- name: GetMCPChangeSet :one
SELECT * FROM mcp.mcp_change_sets WHERE id = $1;

-- name: SetMCPChangeSetSummary :one
UPDATE mcp.mcp_change_sets SET summary = $3
WHERE id = $1 AND vessel_name = $2 AND session_key = $4 AND state = 'pending'
RETURNING *;

-- name: ApproveMCPChangeSet :one
UPDATE mcp.mcp_change_sets SET state = 'approved', decided_by = $2, decided_at = now()
WHERE id = $1 AND state = 'pending' AND owner_id = $2 AND sha256 = $3 AND expires_at > now()
RETURNING *;

-- name: RejectMCPChangeSet :one
UPDATE mcp.mcp_change_sets SET state = 'rejected', decided_by = $2, decided_at = now(), reject_reason = $3,
  finished_at = now()
WHERE id = $1 AND state = 'pending' AND owner_id = $2
RETURNING *;

-- name: WithdrawMCPChangeSet :one
UPDATE mcp.mcp_change_sets SET state = 'withdrawn', reject_reason = $3, finished_at = now()
WHERE id = $1 AND vessel_name = $2 AND session_key = $4 AND state = 'pending'
RETURNING *;

-- name: ExpireMCPChangeSets :many
UPDATE mcp.mcp_change_sets SET state = 'expired', finished_at = now()
WHERE state = 'pending' AND expires_at <= now()
RETURNING *;

-- name: FailInterruptedMCPChangeSets :many
UPDATE mcp.mcp_change_sets SET state = 'failed', finished_at = now()
WHERE state = 'approved' AND decided_at < $1
RETURNING *;

-- name: RecordMCPChangeCallResult :exec
UPDATE mcp.mcp_change_calls SET result = $3, is_error = $4, executed_at = now()
WHERE change_set_id = $1 AND seq = $2;

-- name: FinishMCPChangeSet :one
UPDATE mcp.mcp_change_sets SET state = $2, finished_at = now()
WHERE id = $1 AND state = 'approved'
RETURNING *;

-- name: PendingMCPChangeSetsForVessels :many
SELECT s.*, (SELECT count(*) FROM mcp.mcp_change_calls c WHERE c.change_set_id = s.id)::int AS call_count
FROM mcp.mcp_change_sets s
WHERE s.vessel_name = ANY(@vessels::text[]) AND s.state = 'pending' AND s.expires_at > now()
ORDER BY s.created_at;

-- name: PendingMCPChangeSetsForOwner :many
SELECT s.*, (SELECT count(*) FROM mcp.mcp_change_calls c WHERE c.change_set_id = s.id)::int AS call_count
FROM mcp.mcp_change_sets s
WHERE s.owner_id = $1 AND s.state = 'pending' AND s.expires_at > now()
ORDER BY s.created_at;

-- name: CountOtherPendingMCPProposals :one
SELECT count(*)::int FROM mcp.mcp_change_sets
WHERE owner_id = @owner_id AND proposed_by = @proposed_by AND state = 'pending' AND expires_at > now()
  AND NOT (vessel_name = @vessel_name AND session_key = @session_key AND server_id = @server_id);
