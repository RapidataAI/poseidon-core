-- name: GetUserSettings :one
SELECT settings FROM user_profiles WHERE user_id = $1;

-- name: UpsertUserSettings :exec
INSERT INTO user_profiles (user_id, settings, updated_at)
VALUES (sqlc.arg(user_id), sqlc.arg(settings), now())
ON CONFLICT (user_id) DO UPDATE SET settings = EXCLUDED.settings, updated_at = now();

-- name: LatestLiveRevisions :many
SELECT DISTINCT ON (pack) pack, rev, sha256 FROM pack_revisions
WHERE state = 'live' AND pack = ANY(sqlc.arg(packs)::text[])
ORDER BY pack, rev DESC;

-- name: NextRev :one
SELECT (COALESCE(max(rev), 0) + 1)::bigint AS next FROM pack_revisions WHERE pack = $1;

-- name: GetRevision :one
SELECT pack, rev, parent_rev, state, author_email, author_kind, vessel, message, sha256, created_at,
  session_key, decided_by, decided_at, applied_rev, author_id
FROM pack_revisions WHERE pack = $1 AND rev = $2;

-- name: ListRevisions :many
SELECT pack, rev, parent_rev, state, author_email, author_kind, vessel, message, sha256, created_at,
  session_key, decided_by, decided_at, applied_rev, author_id
FROM pack_revisions WHERE pack = $1 ORDER BY rev DESC;

-- name: PendingProposals :many
-- What waits for one person: their own proposals on a pack they may publish, and for whoever manages the
-- org pack each org proposal; the caller drops those whose author may publish it too.
SELECT pack, rev, parent_rev, state, author_email, author_kind, vessel, message, sha256, created_at,
  session_key, decided_by, decided_at, applied_rev, author_id
FROM pack_revisions
WHERE state = 'proposed' AND (
  (author_id = sqlc.arg(user_id) AND (pack NOT LIKE 'org/%' OR sqlc.arg(manager)::boolean))
  OR (sqlc.arg(manager)::boolean AND pack LIKE 'org/%')
)
ORDER BY created_at DESC;

-- name: DecideProposal :one
-- Only a proposal still waiting is decided, so two deciders cannot both apply it; decided_by shows the decider.
UPDATE pack_revisions SET state = sqlc.arg(state), decided_at = now(), applied_rev = sqlc.narg(applied_rev),
  decided_by = (SELECT email FROM users WHERE id = sqlc.arg(decider_id))
WHERE pack = sqlc.arg(pack) AND rev = sqlc.arg(rev) AND state = 'proposed'
RETURNING decided_by;

-- name: ProposedRevisionsBySession :many
SELECT pack, rev, parent_rev, state, author_email, author_kind, vessel, message, sha256, created_at,
  session_key, decided_by, decided_at, applied_rev, author_id
FROM pack_revisions
WHERE pack = $1 AND state = 'proposed' AND vessel = $2 AND COALESCE(session_key, '') = $3 AND rev < $4
ORDER BY rev ASC;

-- name: InsertRevision :one
-- author_email is the author's email at the time, shown in history; Poseidon's own revisions have no author.
INSERT INTO pack_revisions (pack, rev, parent_rev, state, author_email, author_id, author_kind, vessel, message, sha256, session_key)
VALUES (sqlc.arg(pack), sqlc.arg(rev), sqlc.narg(parent_rev), sqlc.arg(state),
  COALESCE((SELECT email FROM users WHERE id = sqlc.narg(author_id)), 'poseidon'), sqlc.narg(author_id),
  sqlc.arg(author_kind), sqlc.narg(vessel), sqlc.arg(message), sqlc.arg(sha256), sqlc.narg(session_key))
RETURNING author_email;

-- name: InsertBlobs :exec
INSERT INTO pack_blobs (sha256, content)
SELECT unnest(@sha256s::text[]), unnest(@contents::bytea[]) ON CONFLICT (sha256) DO NOTHING;

-- name: InsertFiles :exec
INSERT INTO pack_files (pack, rev, path, blob)
SELECT @pack::text, @rev::bigint, unnest(@paths::text[]), unnest(@blobs::text[]);

-- name: RevisionFiles :many
SELECT f.path, b.content FROM pack_files f JOIN pack_blobs b ON b.sha256 = f.blob
WHERE f.pack = $1 AND f.rev = $2 ORDER BY f.path;

-- name: AllLatestLiveRevisions :many
-- memory/ packs are a person's agent memory, never a pack a vessel assembles.
SELECT DISTINCT ON (pack) pack, rev, sha256 FROM pack_revisions
WHERE state = 'live' AND pack NOT LIKE 'memory/%' ORDER BY pack, rev DESC;

-- name: LatestMemoryRevisions :many
SELECT DISTINCT ON (pack) pack, rev, created_at FROM pack_revisions
WHERE state = 'live' AND pack LIKE 'memory/%'
ORDER BY pack, rev DESC;
