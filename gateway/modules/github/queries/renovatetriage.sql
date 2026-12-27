-- name: ClaimRenovateTriage :many
-- Returns a row only when a session was claimed: the PR is new, or its budget
-- is not spent and the failing commit differs from the last one triaged.
INSERT INTO github.renovate_triages (repo, number, sessions, head_sha)
VALUES (@repo, @number, 1, @head_sha)
ON CONFLICT (repo, number) DO UPDATE
SET sessions = renovate_triages.sessions + 1,
    head_sha = EXCLUDED.head_sha,
    vessel_name = '',
    updated_at = now()
WHERE renovate_triages.sessions < @max_sessions::int
  AND renovate_triages.head_sha <> EXCLUDED.head_sha
RETURNING sessions;

-- name: ReleaseRenovateTriage :exec
-- Hands back a claim whose spawn failed. head_sha is cleared so the next
-- failing suite on the same commit can claim again.
UPDATE github.renovate_triages
SET sessions = sessions - 1, head_sha = '', updated_at = now()
WHERE repo = @repo AND number = @number AND head_sha = @head_sha AND vessel_name = '';

-- name: BindRenovateTriage :exec
UPDATE github.renovate_triages
SET vessel_name = @vessel_name, updated_at = now()
WHERE repo = @repo AND number = @number AND head_sha = @head_sha;

-- name: RenovateTriageVessel :many
SELECT vessel_name FROM github.renovate_triages WHERE repo = @repo AND number = @number;
