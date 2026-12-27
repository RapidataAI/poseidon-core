-- name: ListMCPDelegations :many
SELECT * FROM mcp.mcp_delegations WHERE target_id = $1 ORDER BY proposer_id, server_id;

-- name: InsertMCPDelegation :exec
INSERT INTO mcp.mcp_delegations (target_id, proposer_id, server_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: DeleteMCPDelegation :execrows
DELETE FROM mcp.mcp_delegations WHERE target_id = $1 AND proposer_id = $2 AND server_id = $3;

-- name: HasMCPDelegation :one
SELECT EXISTS (
  SELECT 1 FROM mcp.mcp_delegations WHERE target_id = $1 AND proposer_id = $2 AND server_id = $3
);

-- name: PendingMCPProposalIDs :many
SELECT id FROM mcp.mcp_change_sets
WHERE owner_id = $1 AND proposed_by = $2 AND server_id = $3 AND state = 'pending'
ORDER BY id;
