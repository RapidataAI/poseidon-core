-- name: UserChatRole :one
-- collaborator: the author, a collaborator share, or a poster in a channel thread (posting never grants on a dashboard chat).
-- viewer: a viewer share someone else granted, or an org-visible chat whose author shares the user's email
-- domain; a self-added list row ("Add to my list") grants nothing once the visibility behind it is gone.
SELECT COALESCE((
  SELECT CASE
    WHEN c.author_id = @user_id
      OR EXISTS (SELECT 1 FROM chat_members s WHERE s.chat_id = c.id AND s.user_id = @user_id AND s.share_role = 'collaborator')
      OR (c.source <> 'dashboard'
          AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = c.id AND m.author_id = @user_id AND m.role <> 'system')) THEN 'collaborator'
    WHEN EXISTS (SELECT 1 FROM chat_members s WHERE s.chat_id = c.id AND s.user_id = @user_id AND s.share_role IS NOT NULL
                   AND s.shared_by IS DISTINCT FROM s.user_id)
      OR (c.visibility = 'org' AND strpos(a.email, '@') > 0 AND strpos(me.email, '@') > 0
           AND split_part(a.email, '@', 2) = split_part(me.email, '@', 2)) THEN 'viewer'
  END
  FROM chats c JOIN users a ON a.id = c.author_id JOIN users me ON me.id = @user_id
  WHERE c.id = @chat_id
), '')::text AS role;

-- name: UserVesselRole :one
-- UserChatRole's best answer over every chat the vessel hosts.
SELECT COALESCE(CASE WHEN bool_or(r.collab) THEN 'collaborator' WHEN bool_or(r.viewer) THEN 'viewer' END, '')::text AS role
FROM (
  SELECT
    (c.author_id = @user_id
      OR EXISTS (SELECT 1 FROM chat_members s WHERE s.chat_id = c.id AND s.user_id = @user_id AND s.share_role = 'collaborator')
      OR (c.source <> 'dashboard'
          AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = c.id AND m.author_id = @user_id AND m.role <> 'system'))) AS collab,
    (EXISTS (SELECT 1 FROM chat_members s WHERE s.chat_id = c.id AND s.user_id = @user_id AND s.share_role IS NOT NULL
               AND s.shared_by IS DISTINCT FROM s.user_id)
      OR (c.visibility = 'org' AND strpos(a.email, '@') > 0 AND strpos(me.email, '@') > 0
           AND split_part(a.email, '@', 2) = split_part(me.email, '@', 2))) AS viewer
  FROM chats c JOIN users a ON a.id = c.author_id JOIN users me ON me.id = @user_id
  WHERE c.vessel = @vessel_name::text
) r;

-- name: VesselGranteeIDs :many
-- Everyone UserVesselRole makes a collaborator on the vessel, its owner included.
SELECT DISTINCT g.user_id::text AS user_id FROM (
  SELECT c.author_id AS user_id FROM chats c WHERE c.vessel = @vessel_name::text
  UNION
  SELECT s.user_id FROM chat_members s JOIN chats c ON c.id = s.chat_id
  WHERE c.vessel = @vessel_name::text AND s.share_role = 'collaborator'
  UNION
  SELECT m.author_id FROM messages m JOIN chats c ON c.id = m.chat_id
  WHERE c.vessel = @vessel_name::text AND c.source <> 'dashboard' AND m.author_id IS NOT NULL AND m.role <> 'system'
) g;

-- name: VesselOwnerID :one
-- The owner on a vessel's row, which outlives its CR.
SELECT owner_id::text AS owner_id FROM vessels WHERE name = $1 AND owner_id IS NOT NULL;

-- name: VesselHasRelayedTurns :one
-- Whether a user turn on the vessel came from a relayed sender other than the owner or from a shared vessel.
-- A review comment never counts, or every reviewed vessel would lose its owner's writes; MCP checks it per turn.
SELECT EXISTS (
  SELECT 1 FROM messages m JOIN chats c ON c.id = m.chat_id
  WHERE c.vessel = @vessel_name::text AND m.role = 'user' AND m.author_id IS NULL
    AND (
      COALESCE(m.content->>'sharedRelay', '') = 'true'
      OR (
        COALESCE(m.content->>'origin', '') <> 'review'
        AND (COALESCE(m.content->>'senderEmail', '') <> '' OR COALESCE(m.content->>'senderId', '') <> ''
             OR m.content->>'origin' = 'stakeholder')
        AND (@owner_id::text = '' OR COALESCE(m.content->>'senderId', '') <> @owner_id::text)
      )
    )
)::bool;

-- name: VesselSharedPolicyState :one
-- Resolves shared status and raw policy layers for a vessel in one query, anchored on the live owner.
SELECT
  CASE
    WHEN COALESCE(v.shared_ever, false) OR (v.owner_id IS NOT NULL AND v.owner_id <> @owner_id::uuid) THEN true
    ELSE EXISTS (
      SELECT 1 FROM (
        SELECT c.author_id AS user_id FROM chats c WHERE c.vessel = @vessel_name::text
        UNION ALL
        SELECT s.user_id FROM chat_members s JOIN chats c ON c.id = s.chat_id
        WHERE c.vessel = @vessel_name::text AND s.share_role = 'collaborator'
        UNION ALL
        SELECT m.author_id FROM messages m JOIN chats c ON c.id = m.chat_id
        WHERE c.vessel = @vessel_name::text AND m.author_id IS NOT NULL AND m.role <> 'system'
      ) g WHERE g.user_id <> @owner_id::uuid
    ) OR EXISTS (
      SELECT 1 FROM messages m JOIN chats c ON c.id = m.chat_id
      WHERE c.vessel = @vessel_name::text AND m.role = 'user' AND m.author_id IS NULL
        AND (
          COALESCE(m.content->>'sharedRelay', '') = 'true'
          OR (
            COALESCE(m.content->>'origin', '') <> 'review'
            AND (COALESCE(m.content->>'senderEmail', '') <> '' OR COALESCE(m.content->>'senderId', '') <> ''
                 OR m.content->>'origin' = 'stakeholder')
            AND COALESCE(m.content->>'senderId', '') <> CAST(@owner_id::uuid AS text)
          )
        )
    )
  END::bool AS shared,
  (v.owner_id IS NOT NULL AND v.owner_id <> @owner_id::uuid)::bool AS vessel_owner_mismatch,
  v.shared_policy AS vessel_policy,
  p.shared_policy AS user_policy
FROM (SELECT @vessel_name::text AS name, @owner_id::uuid AS owner_id) req
LEFT JOIN vessels v ON v.name = req.name
LEFT JOIN user_profiles p ON p.user_id = req.owner_id;

-- name: MarkSharedTreeVessels :exec
-- Marks every vessel in chat_id's same-author tree that currently has a non-author collaborator share.
WITH RECURSIVE tree AS (
  SELECT c.id, c.author_id, c.vessel FROM chats c WHERE c.id = @chat_id
  UNION ALL
  SELECT c.id, c.author_id, c.vessel FROM chats c JOIN tree t ON c.parent_chat_id = t.id WHERE c.author_id = t.author_id
), shared_vessels AS (
  SELECT DISTINCT ON (tree.vessel) tree.vessel, tree.author_id
  FROM tree
  JOIN chat_members s ON s.chat_id = tree.id
  WHERE tree.vessel IS NOT NULL AND tree.vessel <> ''
    AND s.share_role = 'collaborator' AND s.user_id <> tree.author_id
  ORDER BY tree.vessel, tree.id
)
INSERT INTO vessels (name, owner_id, shared_ever)
SELECT vessel, author_id, true FROM shared_vessels
ON CONFLICT (name) DO UPDATE SET shared_ever = true;

-- name: GetUserSharedPolicy :one
SELECT shared_policy FROM user_profiles WHERE user_id = $1;

-- name: SetUserSharedPolicy :exec
INSERT INTO user_profiles (user_id, shared_policy, updated_at)
VALUES (sqlc.arg(user_id), sqlc.arg(shared_policy), now())
ON CONFLICT (user_id) DO UPDATE SET shared_policy = EXCLUDED.shared_policy, updated_at = now();

-- name: SetVesselSharedPolicy :execrows
INSERT INTO vessels (name, owner_id, shared_policy)
VALUES (sqlc.arg(name), sqlc.arg(owner_id), sqlc.arg(shared_policy))
ON CONFLICT (name) DO UPDATE SET
  shared_policy = EXCLUDED.shared_policy,
  owner_id = COALESCE(vessels.owner_id, EXCLUDED.owner_id)
WHERE vessels.owner_id = EXCLUDED.owner_id OR vessels.owner_id IS NULL;

-- name: StreamRecheck :one
-- A long-lived chat stream's periodic re-check in one round trip: the session its cookie names (as
-- GetAuthSession finds it), the viewer's email and groups, the maintenance switch, the chat as it is now, and
-- the viewer's role on it (UserChatRole's rules; change both together).
SELECT
  COALESCE(s.user_id::text, '')::text AS session_user_id, s.expires_at AS session_expires_at, s.validated_at AS session_validated_at,
  s.rotated_at AS session_rotated_at, COALESCE(s.current, false)::bool AS session_current,
  me.email AS viewer_email, me.idp_groups AS viewer_idp_groups, me.idp_groups_at AS viewer_idp_groups_at,
  mt.enabled AS maintenance_enabled,
  COALESCE(ch.author_id::text, '')::text AS chat_author_id, ch.vessel AS chat_vessel, ch.parent_chat_id AS chat_parent_chat_id,
  COALESCE(ch.unlisted, false)::bool AS chat_unlisted,
  COALESCE(CASE
    WHEN ch.author_id = sqlc.arg(user_id)::uuid
      OR EXISTS (SELECT 1 FROM chat_members cm WHERE cm.chat_id = ch.id AND cm.user_id = sqlc.arg(user_id)::uuid AND cm.share_role = 'collaborator')
      OR (ch.source <> 'dashboard'
          AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = ch.id AND m.author_id = sqlc.arg(user_id)::uuid AND m.role <> 'system')) THEN 'collaborator'
    WHEN EXISTS (SELECT 1 FROM chat_members cm WHERE cm.chat_id = ch.id AND cm.user_id = sqlc.arg(user_id)::uuid AND cm.share_role IS NOT NULL
                   AND cm.shared_by IS DISTINCT FROM cm.user_id)
      OR (ch.visibility = 'org' AND strpos(a.email, '@') > 0 AND strpos(me.email, '@') > 0
           AND split_part(a.email, '@', 2) = split_part(me.email, '@', 2)) THEN 'viewer'
  END, '')::text AS chat_role
FROM maintenance mt
LEFT JOIN LATERAL (
  SELECT user_id, expires_at, validated_at, rotated_at, (token_hash = sqlc.arg(token_hash))::bool AS current
  FROM auth_sessions
  WHERE token_hash = sqlc.arg(token_hash)
     OR (prev_token_hash = sqlc.arg(token_hash) AND rotated_at > sqlc.arg(prev_valid_since))
  LIMIT 1
) s ON true
LEFT JOIN users me ON me.id = sqlc.arg(user_id)::uuid
LEFT JOIN chats ch ON ch.id = sqlc.arg(chat_id)
LEFT JOIN users a ON a.id = ch.author_id
WHERE mt.id;

-- name: ChatReachesOnly :one
-- Whether chat_id is owner's chat on vessel and nobody else can read a chat there, by UserChatRole's rules (change both
-- together) on it and on the ancestors an unlisted one inherits access from (Store.AccessAncestors). Who else ever
-- drove the vessel is VesselSharedPolicyState's.
WITH RECURSIVE reach (id, unlisted, parent_chat_id, depth) AS (
  SELECT c.id, c.unlisted, c.parent_chat_id, 0 FROM chats c WHERE c.vessel = sqlc.arg(vessel)::text
  UNION ALL
  SELECT p.id, p.unlisted, p.parent_chat_id, r.depth + 1 FROM reach r JOIN chats p ON p.id = r.parent_chat_id
  WHERE r.unlisted AND r.depth < 16 AND p.author_id = sqlc.arg(owner_id)::uuid
)
SELECT EXISTS (SELECT 1 FROM chats o
    WHERE o.id = sqlc.arg(chat_id)::text AND o.vessel = sqlc.arg(vessel)::text AND o.author_id = sqlc.arg(owner_id)::uuid)
  AND NOT EXISTS (SELECT 1 FROM reach r JOIN chats c ON c.id = r.id WHERE c.visibility <> 'private'
    OR EXISTS (SELECT 1 FROM chat_members m
      WHERE m.chat_id = c.id AND m.user_id <> sqlc.arg(owner_id)::uuid
        AND (m.share_role = 'collaborator' OR m.share_role IS NOT NULL AND m.shared_by IS DISTINCT FROM m.user_id))
    OR (c.source <> 'dashboard' AND EXISTS (SELECT 1 FROM messages m
      WHERE m.chat_id = c.id AND m.author_id <> sqlc.arg(owner_id)::uuid AND m.role <> 'system'))) AS only_owner;
