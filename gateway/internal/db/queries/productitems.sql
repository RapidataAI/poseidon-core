-- Queries for the work record: the vessels table and its PRs.
-- Compiled by sqlc into gateway/internal/db/sqlc.

-- name: GetVesselLink :one
-- A vessel's row, by the name the CR-mutation call sites carry.
SELECT name, owner_id, work_state, card_id
FROM vessels WHERE name = $1;

-- name: CreateVesselLink :exec
-- Track a vessel as card_id's work. Idempotent on name: a vessel already tracked keeps its
-- card and only refreshes the identity; a conversation's row (CreateChatVesselLink) is promoted.
INSERT INTO vessels (name, owner_id, work_state, card_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (name) DO UPDATE SET
  owner_id      = EXCLUDED.owner_id,
  shared_ever   = vessels.shared_ever OR (vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id),
  shared_policy = CASE WHEN vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id THEN NULL ELSE vessels.shared_policy END,
  work_changed_at = now(),
  work_state    = coalesce(vessels.work_state, EXCLUDED.work_state),
  card_id       = coalesce(vessels.card_id, EXCLUDED.card_id);

-- name: CreateChatVesselLink :exec
-- Record a chat-backed vessel row: a session that hosts a conversation rather than
-- tracked work (one a module's conversation check claims). work_state stays NULL, so the vessel is off
-- the Board, but the PRs it opens have a vessel to belong to. Idempotent on name; the
-- DO UPDATE touches only owner_id (and transfer hygiene on change), so tracked work stays tracked.
INSERT INTO vessels (name, owner_id)
VALUES ($1, $2)
ON CONFLICT (name) DO UPDATE SET
  owner_id      = EXCLUDED.owner_id,
  shared_ever   = vessels.shared_ever OR (vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id),
  shared_policy = CASE WHEN vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id THEN NULL ELSE vessels.shared_policy END;

-- name: SetVesselOwner :exec
-- Re-point a vessel's owner on reassignment, marking shared_ever and clearing overrides on owner change.
INSERT INTO vessels (name, owner_id, shared_ever, shared_policy, work_changed_at)
VALUES ($1, $2, true, NULL, now())
ON CONFLICT (name) DO UPDATE SET
  owner_id        = EXCLUDED.owner_id,
  shared_ever     = vessels.shared_ever OR (vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id),
  shared_policy   = CASE WHEN vessels.owner_id IS DISTINCT FROM EXCLUDED.owner_id THEN NULL ELSE vessels.shared_policy END,
  work_changed_at = now();

-- name: HostVessel :exec
-- A vessel whose CR exists has a row owned by its spec owner; a reused name's gone row comes back.
INSERT INTO vessels (name, owner_id)
SELECT @name::text, u.id FROM users u WHERE u.id = @owner_id
ON CONFLICT (name) DO UPDATE SET gone_at = NULL WHERE vessels.gone_at IS NOT NULL;

-- name: MarkVesselGone :exec
-- A vessel without a row yet takes its first chat's author as owner.
INSERT INTO vessels (name, owner_id, gone_at)
SELECT @name::text, c.author_id, now() FROM chats c WHERE c.vessel = @name::text
ORDER BY c.created_at LIMIT 1
ON CONFLICT (name) DO UPDATE SET gone_at = now() WHERE vessels.gone_at IS NULL;

-- name: MarkVesselsGoneExcept :execrows
-- Rows whose CR went while no gateway watched; a spawn not applied yet has no CR to see.
UPDATE vessels SET gone_at = now()
WHERE gone_at IS NULL AND name <> ALL(@present::text[])
  AND (spawn_spec IS NULL OR spawn_applied_at IS NOT NULL);

-- name: InsertGoneChatVessels :execrows
-- Every vessel a chat names that never had a row and has no CR is gone.
INSERT INTO vessels (name, owner_id, gone_at)
SELECT DISTINCT ON (c.vessel) c.vessel, c.author_id, now()
FROM chats c
WHERE c.vessel IS NOT NULL AND c.vessel <> ALL(@present::text[])
  AND NOT EXISTS (SELECT 1 FROM vessels v WHERE v.name = c.vessel)
ORDER BY c.vessel, c.created_at
ON CONFLICT (name) DO NOTHING;

-- name: GoneVessels :many
SELECT name FROM vessels WHERE name = ANY(@names::text[]) AND gone_at IS NOT NULL;

-- name: SetVesselWorkState :exec
-- A tracked vessel's work-state; a conversation (NULL) stays one.
UPDATE vessels SET work_state = $2, work_changed_at = now() WHERE name = $1 AND work_state IS NOT NULL;

-- name: WorkStateByVessel :one
-- A single vessel's work-state. No row → the vessel is not tracked work (a
-- conversation, or never mirrored), which the caller treats as "unknown".
SELECT work_state::text FROM vessels WHERE name = $1 AND work_state IS NOT NULL;

-- name: ListPRsByVessel :many
SELECT * FROM prs WHERE vessel = $1 ORDER BY position;

-- name: LockVesselForPRs :one
-- Concurrent webhooks for one vessel merge its PRs in turn under this row lock.
SELECT name FROM vessels WHERE name = $1 FOR UPDATE;

-- name: UpsertPR :exec
INSERT INTO prs (vessel, provider, repo, number, session_key, branch, head_sha, state, draft, url, verified, position)
VALUES (@vessel, @provider, @repo, @number, @session_key, @branch, @head_sha, @state, @draft, @url, @verified, @position)
ON CONFLICT (vessel, provider, repo, number) DO UPDATE SET session_key = EXCLUDED.session_key, branch = EXCLUDED.branch,
  head_sha = EXCLUDED.head_sha, state = EXCLUDED.state, draft = EXCLUDED.draft, url = EXCLUDED.url,
  verified = EXCLUDED.verified, position = EXCLUDED.position;

-- name: DeletePRsExcept :exec
-- Drops the vessel's PRs missing from the kept (provider, repo, number) tuples.
DELETE FROM prs p WHERE p.vessel = @vessel
  AND (p.provider, p.repo, p.number) NOT IN (SELECT unnest(@providers::text[]), unnest(@repos::text[]), unnest(@numbers::int[]));

-- name: FindVesselsByRepo :many
-- Every PR of each vessel tracking one in repo; the caller replays the exact match.
SELECT p.* FROM prs p
WHERE p.vessel IN (SELECT t.vessel FROM prs t WHERE t.repo = @repo::text)
ORDER BY p.vessel, p.position;

-- name: ListVesselsWithOpenPRs :many
-- Every vessel holding an open PR or watching one ('' is a live PR not yet confirmed).
SELECT vessel FROM (
  SELECT p.vessel FROM prs p WHERE p.state IN ('', 'open')
  UNION
  SELECT w.vessel FROM pr_watches w
) t ORDER BY vessel;

-- name: UpsertPRWatch :exec
INSERT INTO pr_watches (vessel, session_key, provider, repo, number, url)
VALUES (@vessel, @session_key, @provider, @repo, @number, @url)
ON CONFLICT (vessel, session_key, provider, repo, number) DO UPDATE
  SET url = CASE WHEN EXCLUDED.url <> '' THEN EXCLUDED.url ELSE pr_watches.url END;

-- name: DeletePRWatch :execrows
DELETE FROM pr_watches
WHERE vessel = @vessel
  AND (@session_key::text = '' OR session_key = @session_key)
  AND (@provider::text = '' OR provider = '' OR lower(provider) = lower(@provider))
  AND lower(repo) = lower(@repo) AND number = @number;

-- name: ListPRWatchesByPR :many
SELECT w.vessel, w.session_key, w.provider, w.repo, w.number, w.url,
  coalesce(u.email, '') AS owner_email, coalesce(u.display_name, '') AS owner_name
FROM pr_watches w
JOIN vessels v ON v.name = w.vessel
LEFT JOIN users u ON u.id = v.owner_id
WHERE v.gone_at IS NULL
  AND (@provider::text = '' OR w.provider = '' OR lower(w.provider) = lower(@provider))
  AND lower(w.repo) = lower(@repo) AND w.number = @number
ORDER BY w.created_at, w.vessel, w.session_key;

-- name: ConsumePRWatchesByPR :many
WITH removed AS (
  DELETE FROM pr_watches w
  WHERE (@provider::text = '' OR w.provider = '' OR lower(w.provider) = lower(@provider))
    AND lower(w.repo) = lower(@repo) AND w.number = @number
  RETURNING w.vessel, w.session_key, w.provider, w.repo, w.number, w.url, w.created_at
)
SELECT r.vessel, r.session_key, r.provider, r.repo, r.number, r.url,
  coalesce(u.email, '') AS owner_email, coalesce(u.display_name, '') AS owner_name
FROM removed r
JOIN vessels v ON v.name = r.vessel
LEFT JOIN users u ON u.id = v.owner_id
WHERE v.gone_at IS NULL
ORDER BY r.created_at, r.vessel, r.session_key;

-- name: GetVesselOwnerContact :one
SELECT coalesce(u.email, '') AS email, coalesce(u.display_name, '') AS name
FROM vessels v
LEFT JOIN users u ON u.id = v.owner_id
WHERE v.name = $1;

-- name: FindVesselsWithUnmergedPRsOutsideOrg :many
-- Every PR of each vessel holding a not-yet-merged PR whose owner is not org — the
-- sweep set for repos the GitHub App is not installed on. Closed-unmerged PRs stay in
-- it because reopening one emits no webhook either; merged is terminal.
SELECT p.* FROM prs p
WHERE p.vessel IN (
  SELECT t.vessel FROM prs t
  WHERE t.state IN ('', 'open', 'closed') AND t.repo <> ''
    AND NOT starts_with(lower(t.repo), lower(trim(both '/' from @org::text)) || '/'))
ORDER BY p.vessel, p.position;
