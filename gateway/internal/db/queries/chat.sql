-- Queries for the chat front door (users, chats, messages). Compiled by sqlc
-- into gateway/internal/db/sqlc.

-- name: InsertUserKeepingName :one
-- Create a user when missing; an existing one keeps its display name. The no-op
-- update makes RETURNING answer for an existing row too.
INSERT INTO users (email, display_name)
VALUES ($1, $2)
ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
RETURNING id, email, display_name, handle, created_at;

-- name: GetUsersByIDs :many
SELECT id, email, display_name, handle FROM users WHERE id = ANY(@ids::uuid[]);

-- name: GetUsersByEmails :many
SELECT id, email, display_name, handle FROM users WHERE email = ANY(@emails::text[]);

-- name: GetChatBySourceKey :one
SELECT id, author_id, source, external_key, title, status, vessel, created_at, last_message_at
FROM chats WHERE source = $1 AND external_key = $2;

-- name: GetChatByID :one
SELECT id, author_id, source, external_key, title, status, vessel, created_at, last_message_at
FROM chats WHERE id = $1;

-- name: UpsertChatBySourceKey :one
-- Idempotent get-or-create keyed on (source, external_key); on conflict no-ops and returns the row.
INSERT INTO chats (id, author_id, source, external_key, title, vessel)
VALUES (COALESCE(sqlc.narg('id')::text, new_chat_id(now())), @author_id, @source, @external_key, @title,
  sqlc.narg('vessel'))
ON CONFLICT (source, external_key) DO UPDATE SET
  last_message_at = chats.last_message_at,
  vessel = COALESCE(chats.vessel, EXCLUDED.vessel)
RETURNING id, author_id, source, external_key, title, status, vessel, created_at, last_message_at;

-- name: TouchChat :exec
-- Bump last_message_at (and optionally a freshly-summarized title) after a turn.
UPDATE chats
SET last_message_at = now(),
    title = COALESCE(sqlc.narg('title'), title)
WHERE id = $1;

-- name: SetChatTitle :exec
-- Set a chat's title to a user-chosen label WITHOUT bumping last_message_at.
-- Distinct from TouchChat (the agent's auto-summary path, which also advances
-- last_message_at): a manual rename must not reorder the sidebar.
UPDATE chats SET title = $2 WHERE id = $1;

-- name: SetChatTitleIfUnsetBySourceKey :execrows
-- Give an untitled chat its vessel's generated title. Never overwrites a title
-- (a rename or a retitle) and never bumps last_message_at.
UPDATE chats SET title = @title
WHERE source = @source AND external_key = @external_key
  AND (title IS NULL OR btrim(title) = '');

-- name: SetChatStatus :exec
UPDATE chats SET status = $2 WHERE id = $1;

-- name: ArchiveQuietChats :execrows
-- A module's retention sweep: each named chat that is active, once it had no message and no agent
-- turn for its quiet seconds (0 = at once). Modules' keepers already left out what they keep.
UPDATE chats c SET status = 'archived'
FROM (SELECT unnest(@ids::text[]) AS id, unnest(@quiet_secs::float8[]) AS secs) AS q
WHERE c.id = q.id
  AND c.status = 'active'
  AND (q.secs <= 0 OR GREATEST(c.last_message_at, c.last_agent_turn_at, c.created_at) < now() - make_interval(secs => q.secs));

-- name: SurfaceChat :one
-- Back in the author's sidebar, unread.
UPDATE chats SET status = 'active', last_agent_turn_at = now()
WHERE id = $1
RETURNING id;

-- name: MarkChatAgentTurnBySourceKey :exec
-- Stamp "the agent just finished responding here", the trigger that flips a chat
-- unread for everyone who hasn't read it since. Keyed on (source, external_key)
-- rather than chats.id so the caller — the agent activity callback, which knows
-- only its vessel and session key — needs no separate resolution round-trip; a
-- vessel with no chat row is a clean no-op.
UPDATE chats SET last_agent_turn_at = now()
WHERE source = $1 AND external_key = $2;

-- name: MarkChatRead :exec
-- Record that a user has read a chat up to now. Idempotent: re-reading an
-- already-read chat just advances the marker.
INSERT INTO chat_members (chat_id, user_id, read_at)
VALUES ($1, $2, now())
ON CONFLICT (chat_id, user_id) DO UPDATE SET read_at = now();

-- name: MarkChatUnreadSince :exec
-- A module's wake (a snooze ending at since): unread again for this reader unless they read it after.
UPDATE chat_members m SET read_at = NULL
WHERE m.chat_id = @chat_id AND m.user_id = @user_id AND m.read_at < @since;

-- name: MarkChatUnread :exec
-- "Mark as unread": forget that this user read the chat, so it goes back to
-- being unread relative to the last agent turn and stays that way until they
-- open it again. A chat the agent has never finished a turn in has nothing to be
-- unread relative to and simply stays calm.
UPDATE chat_members SET read_at = NULL WHERE chat_id = $1 AND user_id = $2;

-- name: CompleteChat :exec
-- Close a conversation: it leaves the sidebar's open set and falls back into its
-- day bucket. Deliberately NOT the board's work-state — a chat that never earned
-- a product item must not mint one just to be marked finished. Idempotent; a
-- re-complete re-stamps the timestamp.
UPDATE chats SET completed_at = now() WHERE id = $1;

-- name: ReopenChat :exec
-- Re-open a completed conversation. Two callers: the explicit "Reopen" action,
-- and the user's own next turn in the chat — talking in a chat you closed is
-- what re-opening means, so the append path clears the flag rather than making
-- the user undo it by hand. Idempotent on an already-open chat.
UPDATE chats SET completed_at = NULL WHERE id = $1 AND completed_at IS NOT NULL;

-- name: SetChatUnlisted :exec
UPDATE chats SET unlisted = @unlisted WHERE id = @id;

-- name: SetChatTaint :exec
UPDATE chats SET taint = @taint::text WHERE id = @id;

-- name: SetChatParent :exec
-- Link a child chat to its parent (decomposition lineage on the chat plane).
-- Idempotent; the child keeps its own external_key/host so it stays addressable.
UPDATE chats SET parent_chat_id = $2 WHERE id = $1;

-- name: LockChatAuthorBySourceKey :one
-- The chat's id and author, row-locked so a concurrent transfer reads the author this one replaces.
SELECT id, author_id FROM chats WHERE source = @source AND external_key = @external_key FOR UPDATE;

-- name: ReassignChatByVessel :execrows
-- Hand the dashboard chat keyed on a vessel (external_key = vessel name) to a new author; the
-- caller then shares it back to the previous one. A reassign-to-self updates no row.
UPDATE chats
SET author_id = $2
WHERE chats.source = 'dashboard' AND chats.external_key = $1 AND chats.author_id <> $2;

-- name: ShareChatWithPreviousAuthor :exec
-- A transferred chat stays editable for its previous author, as a share the new author gave.
INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
VALUES (@chat_id, @previous_author_id, 'collaborator', @new_author_id, now())
ON CONFLICT (chat_id, user_id) DO UPDATE SET share_role = 'collaborator', shared_by = EXCLUDED.shared_by,
  shared_at = EXCLUDED.shared_at, access_requested_at = NULL;

-- name: ListChatDescendants :many
-- Every chat descended (at any depth) from $1 within one author's chats — the
-- decomposition subtree below a chat. Each row carries the host coordinates
-- (source, external_key) and status so a delete can archive the still-active
-- ones and tear down their backing hosts. The chat tree is acyclic (a child is
-- always parented to an already-existing ancestor), so the recursion terminates
-- on the finite chat set.
WITH RECURSIVE descendants AS (
  SELECT chats.id, chats.source, chats.external_key, chats.vessel, chats.status
  FROM chats
  WHERE chats.parent_chat_id = $1 AND chats.author_id = $2
  UNION ALL
  SELECT c.id, c.source, c.external_key, c.vessel, c.status
  FROM chats c
  JOIN descendants d ON c.parent_chat_id = d.id
  WHERE c.author_id = $2
)
SELECT id, source, external_key, vessel, status FROM descendants;

-- name: LockChatSeq :exec
-- Serializes seq allocation for one chat within the caller's transaction so concurrent
-- AppendMessage / CopyMessages calls cannot compute overlapping MAX(seq)+1 values.
SELECT pg_advisory_xact_lock(hashtextextended('chat-seq:' || $1::text, 0));

-- name: AppendMessage :one
-- Append a message with a per-chat monotonic seq computed in the same statement.
-- Callers must invoke LockChatSeq first in the same transaction.
-- transcript_uuid anchors the row to the agent-transcript record it came from.
-- Empty (stored as NULL) for a system note, or a dashboard prompt whose echo dedup backfills it later.
INSERT INTO messages (chat_id, seq, role, author_id, content, transcript_uuid)
SELECT $1, COALESCE(MAX(seq), 0) + 1, $2, $3, $4, sqlc.narg('transcript_uuid')
FROM messages WHERE chat_id = $1
RETURNING id, chat_id, seq, role, author_id, content, created_at;

-- name: CopyMessages :execrows
-- Copy a chat's transcript (all of it, or up to @through_seq) into another, renumbering seq from the destination's max.
-- created_at is kept so the copied history stays on the day it was said.
INSERT INTO messages (chat_id, seq, role, author_id, content, created_at, transcript_uuid)
SELECT @dest_chat_id,
       (SELECT COALESCE(MAX(seq), 0) FROM messages WHERE chat_id = @dest_chat_id)
         + ROW_NUMBER() OVER (ORDER BY m.seq ASC),
       m.role, m.author_id, m.content, m.created_at, m.transcript_uuid
FROM messages m
WHERE m.chat_id = @source_chat_id AND m.rewound_at IS NULL
  AND (@through_seq::bigint = 0 OR m.seq <= @through_seq::bigint);

-- name: RewindMessages :execrows
-- Rewind a chat to just before @from_seq: that message and everything after leave the transcript.
UPDATE messages SET rewound_at = now()
WHERE chat_id = @chat_id AND seq >= @from_seq AND rewound_at IS NULL;

-- name: RewindTarget :one
-- The message a rewind starts at, and the newest anchored record before it — the
-- point the agent's conversation resumes from ('' when nothing before it is anchored).
SELECT (CASE WHEN COALESCE(m.content->>'origin', '') <> '' THEN 'relay' ELSE m.role END)::text AS role,
  COALESCE((SELECT p.transcript_uuid FROM messages p
            WHERE p.chat_id = m.chat_id AND p.seq < m.seq AND p.rewound_at IS NULL AND p.transcript_uuid IS NOT NULL
            ORDER BY p.seq DESC LIMIT 1), '')::text AS anchor
FROM messages m
WHERE m.chat_id = @chat_id AND m.seq = @seq AND m.rewound_at IS NULL;

-- name: MessageAnchor :one
-- The agent-transcript record a message was relayed from; empty means it can't be forked at.
SELECT COALESCE(transcript_uuid, '')::text AS transcript_uuid
FROM messages WHERE chat_id = @chat_id AND seq = @seq;

-- name: SetMessageTranscriptUUID :exec
-- Backfill the transcript anchor onto an already-recorded message. The one
-- caller is the echo dedup: a prompt sent from the dashboard is recorded at
-- enqueue time, BEFORE the agent has written its transcript record, so its
-- anchor can only be learned when the tailer relays that record back and the
-- dedup recognises it as this row's echo.
-- Never clears an anchor: an empty value is ignored, and a row that somehow
-- already has one keeps it (the first record to claim a row is the right one).
UPDATE messages SET transcript_uuid = @transcript_uuid
WHERE chat_id = @chat_id AND seq = @seq
  AND transcript_uuid IS NULL AND @transcript_uuid::text <> '';

-- name: RecentMessages :many
-- Most-recent-first window for feeding the LLM loop its context. Callers
-- reverse into chronological order before prompting.
SELECT id, chat_id, seq, role, author_id, content, created_at
FROM messages
WHERE chat_id = $1 AND rewound_at IS NULL
ORDER BY seq DESC
LIMIT $2;

-- name: ListMessages :many
-- Chronological transcript for display. The author join surfaces who sent each
-- user turn (email keys the avatar), so a chat shared across people renders
-- messages from someone other than the viewer attributed to their sender.
-- COALESCE keeps the row shape NULL-safe for authorless turns (assistant,
-- system, relays).
SELECT m.id, m.chat_id, m.seq, m.role, m.author_id, m.content, m.created_at,
  COALESCE(m.transcript_uuid, '')::text AS transcript_uuid,
  COALESCE(u.email, '')::text AS author_email,
  COALESCE(u.display_name, '')::text AS author_name
FROM messages m
LEFT JOIN users u ON u.id = m.author_id
WHERE m.chat_id = $1 AND m.rewound_at IS NULL
ORDER BY m.seq ASC;

-- name: ContextBaselineUsage :one
-- The usage of the first metered assistant turn since the chat's last compaction note.
SELECT m.content
FROM messages m
WHERE m.chat_id = @chat_id AND m.rewound_at IS NULL AND m.role = 'assistant' AND m.content ? 'usage'
  AND m.seq > COALESCE((
    SELECT max(c.seq) FROM messages c
    WHERE c.chat_id = @chat_id AND c.rewound_at IS NULL AND c.role = 'system'
      AND starts_with(c.content->>'text', @compaction_prefix::text)
  ), 0)
ORDER BY m.seq
LIMIT 1;

-- name: ListMessagePage :many
-- One newest-first window of the display transcript, ending just before the
-- @before cursor (0 = start at the newest message, since seq is 1-based). Same
-- author join and NULL-safety as ListMessages; callers reverse into
-- chronological order. Fetch one more row than the page size to learn whether
-- an older page exists without a second COUNT.
SELECT m.id, m.chat_id, m.seq, m.role, m.author_id, m.content, m.created_at,
  COALESCE(m.transcript_uuid, '')::text AS transcript_uuid,
  COALESCE(u.email, '')::text AS author_email,
  COALESCE(u.display_name, '')::text AS author_name
FROM messages m
LEFT JOIN users u ON u.id = m.author_id
WHERE m.chat_id = @chat_id AND m.rewound_at IS NULL AND (@before::bigint = 0 OR m.seq < @before::bigint)
ORDER BY m.seq DESC
LIMIT @page_size;

-- name: ListMessagesAfter :many
-- One oldest-first window of the display transcript after the @after cursor
-- (0 = from the first message). Same author join and NULL-safety as ListMessages.
SELECT m.id, m.chat_id, m.seq, m.role, m.author_id, m.content, m.created_at,
  COALESCE(m.transcript_uuid, '')::text AS transcript_uuid,
  COALESCE(u.email, '')::text AS author_email,
  COALESCE(u.display_name, '')::text AS author_name
FROM messages m
LEFT JOIN users u ON u.id = m.author_id
WHERE m.chat_id = @chat_id AND m.rewound_at IS NULL AND m.seq > @after::bigint
ORDER BY m.seq ASC
LIMIT @page_size;

-- name: InsertAttachment :exec
-- Record an upload whose bytes are already in the attachments blob store under @id, unbound to any
-- chat yet. chat_id/vessel are filled in by BindAttachments when the message is sent.
INSERT INTO message_attachments (id, author_id, mime, filename, size)
VALUES (@id, @author_id, @mime, @filename, @size);

-- name: BindAttachments :exec
-- Claim a user's still-unbound uploads for a chat on send: set chat_id + vessel
-- on exactly the rows the caller owns that aren't already bound. The author_id
-- + chat_id IS NULL guard makes this safe to call with any id list — another
-- user's ids, or already-bound ids, are silently skipped.
UPDATE message_attachments
SET chat_id = @chat_id, vessel = @vessel
WHERE id = ANY(@ids::uuid[]) AND author_id = @author_id AND chat_id IS NULL;

-- name: LinkAttachmentsToMessage :exec
-- The author's own uploads named by a message they just wrote now belong to it.
UPDATE message_attachments
SET message_id = @message_id, message_created_at = @message_created_at
WHERE id = ANY(@ids::uuid[]) AND author_id = @author_id AND message_id IS NULL;

-- name: DeleteUnsentAttachments :execrows
-- Uploads no message sent and no chat claimed, made before @before; SweepAttachmentBlobs drops their bytes.
DELETE FROM message_attachments
WHERE message_id IS NULL AND chat_id IS NULL AND created_at < @before;

-- name: CountAttachmentsHoldingBytes :one
SELECT count(*) FROM message_attachments WHERE data IS NOT NULL;

-- name: ListAttachmentsHoldingBytes :many
SELECT id FROM message_attachments WHERE data IS NOT NULL ORDER BY id LIMIT @lim;

-- name: GetAttachmentBytes :one
SELECT mime, data FROM message_attachments WHERE id = @id AND data IS NOT NULL;

-- name: ClearAttachmentBytes :exec
-- The row's bytes are in the blob store now.
UPDATE message_attachments SET size = octet_length(data), data = NULL WHERE id = @id AND data IS NOT NULL;

-- name: ExistingAttachmentIDs :many
SELECT id FROM message_attachments WHERE id = ANY(@ids::uuid[]);

-- name: GetAttachment :one
-- The attachment row, with its bytes while they are still in Postgres, for the display-serve and
-- agent-fetch paths. The handlers apply their own owner / bound-vessel gate on top of this.
SELECT id, author_id, chat_id, vessel, mime, filename, data, size, created_at
FROM message_attachments WHERE id = $1;

-- name: ChatShowsAttachment :one
-- Whether @chat_id holds a copy of the message that sent the attachment, as a fork or restore copies it.
SELECT EXISTS (
  SELECT 1 FROM message_attachments a
  JOIN messages sent ON sent.id = a.message_id AND sent.created_at = a.message_created_at
  JOIN messages m ON m.created_at = sent.created_at AND m.content = sent.content
  WHERE a.id = @attachment_id AND m.chat_id = @chat_id AND m.rewound_at IS NULL
);

-- name: SetUserAvatar :exec
-- Store (or replace) a user's profile avatar. avatar_updated_at doubles as the
-- dashboard's cache-buster for the serve URL.
UPDATE users
SET avatar_data = $2, avatar_mime = $3, avatar_updated_at = now()
WHERE id = $1;

-- name: ClearUserAvatar :exec
-- Remove a user's profile avatar; the dashboard falls back to coloured initials.
UPDATE users
SET avatar_data = NULL, avatar_mime = NULL, avatar_updated_at = NULL
WHERE id = $1;

-- name: GetUserAvatarByEmail :one
-- The avatar bytes for one user, by email — the cross-user serve path so the
-- board can render a teammate's avatar on their cards.
SELECT avatar_data, avatar_mime, avatar_updated_at
FROM users WHERE email = $1;

-- name: ListUsersWithAvatar :many
-- Emails (+ version) of every user that has an avatar. The dashboard fetches this
-- once and only renders an <img> for those emails, avoiding a 404 per board card.
SELECT email, avatar_updated_at
FROM users WHERE avatar_data IS NOT NULL;

-- name: ListUsers :many
-- Every known Poseidon user (email + display name), ordered for display. Powers
-- the reassign picker so any teammate can be chosen, not just those who already
-- own a card on the board.
SELECT id, email, display_name, handle, created_at
FROM users
ORDER BY COALESCE(NULLIF(display_name, ''), email);

-- name: ListChatsForUser :many
-- The sidebar feed: the caller's own chats plus every chat shared with them,
-- merged into one newest-first list so a shared chat sits inline among their
-- own (no separate section). owner_email is the empty string for the caller's
-- own rows and the owner's email for a shared-with-me row, so the dashboard can
-- render the owner's avatar only on shared rows. preview
-- mirrors ListChatsByAuthor's first-user-message fallback label. unread is
-- per-caller: the agent has finished a turn the caller hasn't read since (a
-- NULL read_at reads as never-read, which is also what "mark as
-- unread" leaves behind). completed_at is the chat's own open/done flag, NULL
-- while the conversation is still open — the board's work-state is a separate
-- axis resolved per vessel.
WITH own AS (
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at, c.last_agent_turn_at, c.preview, c.taint
  FROM chats c
  WHERE c.author_id = @user_id AND c.status = 'active' AND NOT c.unlisted
),
shared AS (
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at, c.last_agent_turn_at, c.preview, c.taint
  FROM chat_members cm
  JOIN chats c ON c.id = cm.chat_id
  WHERE cm.user_id = @user_id AND cm.share_role IS NOT NULL
    AND c.author_id <> @user_id AND c.status = 'active' AND NOT c.unlisted
    AND (cm.shared_by IS DISTINCT FROM cm.user_id OR c.visibility = 'org'
      OR (c.source <> 'dashboard'
          AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = c.id AND m.author_id = @user_id AND m.role <> 'system'))
      OR EXISTS (SELECT 1 FROM vessels v WHERE v.name = c.vessel AND v.owner_id = @user_id))
),
page AS (
  SELECT id, author_id, source, external_key, title, status, vessel, parent_chat_id,
    created_at, last_message_at, completed_at, last_agent_turn_at, preview, taint
  FROM own
  UNION ALL
  SELECT id, author_id, source, external_key, title, status, vessel, parent_chat_id,
    created_at, last_message_at, completed_at, last_agent_turn_at, preview, taint
  FROM shared
  ORDER BY last_message_at DESC, id DESC
  LIMIT @lim OFFSET @off
)
SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
  c.created_at, c.last_message_at, c.completed_at,
  c.author_id::text AS owner_id,
  CASE WHEN c.author_id = @user_id THEN '' ELSE owner.email END::text AS owner_email,
  (c.author_id <> @user_id AND r.share_role = 'viewer'
    AND NOT (c.source <> 'dashboard'
      AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = c.id AND m.author_id = @user_id AND m.role <> 'system')))::bool AS view_only,
  (c.last_agent_turn_at IS NOT NULL
    AND (r.read_at IS NULL OR r.read_at < c.last_agent_turn_at))::bool AS unread,
  c.preview::text AS preview,
  c.taint
FROM page c
JOIN users owner ON owner.id = c.author_id
LEFT JOIN chat_members r ON r.chat_id = c.id AND r.user_id = @user_id
ORDER BY c.last_message_at DESC, c.id DESC;

-- name: ListOwnChatsBetween :many
-- The agent's own-session listing: archived chats stay (their work happened), unlisted forks share a listed
-- chat's vessel. by_activity picks chats active in [since, until): created before until, last active from since.
SELECT c.id, c.title, c.preview, c.vessel, c.status, c.created_at, c.last_message_at,
  COALESCE((SELECT jsonb_agg(jsonb_build_object('provider', p.provider, 'repo', p.repo, 'number', p.number,
    'state', p.state, 'draft', p.draft, 'url', p.url) ORDER BY p.position)
    FROM prs p WHERE p.vessel = c.vessel), '[]')::jsonb AS prs
FROM chats c
WHERE c.author_id = @user_id AND NOT c.unlisted
  AND (sqlc.narg(since)::timestamptz IS NULL OR
    CASE WHEN sqlc.arg(by_activity)::bool THEN c.last_message_at ELSE c.created_at END >= sqlc.narg(since))
  AND (sqlc.narg(until)::timestamptz IS NULL OR c.created_at < sqlc.narg(until))
ORDER BY c.last_message_at DESC, c.id DESC
LIMIT @lim OFFSET @off;

-- name: UpsertChatShareTree :exec
-- Shares the chat and every same-author chat below it; empty role keeps existing or defaults to viewer.
WITH RECURSIVE tree AS (
  SELECT c.id, c.author_id FROM chats c WHERE c.id = @chat_id
  UNION ALL
  SELECT c.id, c.author_id FROM chats c JOIN tree t ON c.parent_chat_id = t.id WHERE c.author_id = t.author_id
)
INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
SELECT tree.id, @shared_with_id, COALESCE(NULLIF(@role::text, ''), 'viewer'), @shared_by_id, now() FROM tree WHERE tree.author_id <> @shared_with_id
ON CONFLICT (chat_id, user_id) DO UPDATE SET
  share_role = CASE WHEN @role::text = '' THEN COALESCE(chat_members.share_role, EXCLUDED.share_role) ELSE EXCLUDED.share_role END,
  shared_by = CASE WHEN chat_members.shared_by = chat_members.user_id THEN EXCLUDED.shared_by
    ELSE COALESCE(chat_members.shared_by, EXCLUDED.shared_by) END,
  shared_at = COALESCE(chat_members.shared_at, EXCLUDED.shared_at),
  access_requested_at = NULL;

-- name: DeleteChatShareTree :execrows
-- DeleteChatShare on the chat and every same-author chat below it.
WITH RECURSIVE tree AS (
  SELECT c.id, c.author_id FROM chats c WHERE c.id = @chat_id
  UNION ALL
  SELECT c.id, c.author_id FROM chats c JOIN tree t ON c.parent_chat_id = t.id WHERE c.author_id = t.author_id
)
UPDATE chat_members SET share_role = NULL, shared_by = NULL, shared_at = NULL
WHERE chat_id IN (SELECT id FROM tree) AND user_id = @shared_with_id AND share_role IS NOT NULL;

-- name: InheritParentChatShares :exec
-- A child chat takes the shares its author gave on its parent; self-added rows ("Add to my list") stay put.
INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
SELECT child.id, s.user_id, s.share_role, s.shared_by, s.shared_at
FROM chats child
JOIN chats parent ON parent.id = child.parent_chat_id AND parent.author_id = child.author_id
JOIN chat_members s ON s.chat_id = parent.id AND s.share_role IS NOT NULL AND s.shared_by IS DISTINCT FROM s.user_id
WHERE child.id = @child_id AND s.user_id <> child.author_id
ON CONFLICT (chat_id, user_id) DO UPDATE SET share_role = EXCLUDED.share_role,
  shared_by = EXCLUDED.shared_by, shared_at = EXCLUDED.shared_at
  WHERE chat_members.share_role IS NULL;

-- name: InsertSelfChatShare :exec
-- "Add to my list": a viewer row that never changes an existing share's role.
-- Only while the chat keeps the visibility the access gate saw: a switch to private clears self-shares.
INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
SELECT c.id, sqlc.arg(user_id)::uuid, 'viewer', sqlc.arg(user_id)::uuid, now()
FROM chats c
WHERE c.id = sqlc.arg(chat_id) AND c.visibility = sqlc.arg(seen_visibility)
FOR SHARE
ON CONFLICT (chat_id, user_id) DO UPDATE
  SET share_role = EXCLUDED.share_role, shared_by = EXCLUDED.shared_by, shared_at = EXCLUDED.shared_at
  WHERE chat_members.share_role IS NULL;

-- name: SetChatVisibility :execrows
UPDATE chats SET visibility = @visibility WHERE id = @id;

-- name: DeleteSelfChatShares :exec
-- Drops the "Add to my list" rows only an org-visible chat could grant, here and on every private unlisted
-- same-author chat below it within access.chat's 16 hops (they inherit its viewers); an author's share stays.
WITH RECURSIVE tree AS (
  SELECT c.id, c.author_id, 0 AS depth FROM chats c WHERE c.id = @chat_id
  UNION ALL
  SELECT c.id, c.author_id, t.depth + 1 FROM chats c JOIN tree t ON c.parent_chat_id = t.id
  WHERE c.author_id = t.author_id AND c.unlisted AND c.visibility = 'private' AND t.depth < 16
)
UPDATE chat_members SET share_role = NULL, shared_by = NULL, shared_at = NULL
WHERE chat_id IN (SELECT id FROM tree) AND share_role = 'viewer' AND shared_by = user_id;

-- name: DeleteChatShare :execrows
-- Remove one user's access to a shared chat. Used both by the author un-sharing
-- and by a recipient dismissing a shared chat from their own feed; the rows
-- count lets the caller tell a real removal from a no-op.
UPDATE chat_members SET share_role = NULL, shared_by = NULL, shared_at = NULL
WHERE chat_id = @chat_id AND user_id = @shared_with_id AND share_role IS NOT NULL;

-- name: ChatShareExists :one
-- Whether a chat is already in a user's list via a share row — the "in your
-- list" check behind the self-service "Add to my list" affordance, so a chat a
-- non-author has already added doesn't offer to add it again.
SELECT EXISTS (
  SELECT 1 FROM chat_members WHERE chat_id = @chat_id AND user_id = @shared_with_id AND share_role IS NOT NULL
);

-- name: ListChatShareRecipients :many
-- Who the chat is shared with (self-added list rows are not shares), counting rows on the unlisted same-author
-- chats below it that inherit its shares, strongest role per person; in a channel thread a poster lists as posted.
WITH RECURSIVE chat AS (
  SELECT c.id, c.author_id, c.source FROM chats c WHERE c.id = @chat_id
),
tree AS (
  SELECT chat.id, chat.author_id, 0 AS depth FROM chat
  UNION ALL
  SELECT c.id, c.author_id, t.depth + 1 FROM chats c JOIN tree t ON c.parent_chat_id = t.id
  WHERE c.author_id = t.author_id AND c.unlisted AND t.depth < 16
),
posters AS (
  SELECT m.author_id, min(m.created_at) AS first_at
  FROM messages m JOIN chat ON chat.id = m.chat_id
  WHERE chat.source <> 'dashboard' AND m.author_id IS NOT NULL AND m.role <> 'system'
  GROUP BY m.author_id
),
r AS (
  SELECT s.user_id, s.share_role::text AS role, 'share'::text AS via, s.shared_by, s.shared_at, t.depth
  FROM chat_members s JOIN tree t ON t.id = s.chat_id
  WHERE s.share_role IS NOT NULL AND s.shared_by IS DISTINCT FROM s.user_id
    AND NOT EXISTS (SELECT 1 FROM posters p WHERE p.author_id = s.user_id)
  UNION ALL
  SELECT p.author_id, 'collaborator', 'posted', NULL::uuid, p.first_at, 0 FROM posters p
),
best AS (
  SELECT DISTINCT ON (r.user_id) r.user_id, r.role, r.via, r.shared_by, r.shared_at
  FROM r ORDER BY r.user_id, r.role = 'collaborator' DESC, r.depth, r.shared_at
)
SELECT u.id::text AS user_id, u.email, u.display_name, r.role, r.via,
  COALESCE(by.id::text, '')::text AS shared_by_id, COALESCE(by.email, '')::text AS shared_by_email,
  COALESCE(by.display_name, '')::text AS shared_by_name, r.shared_at::timestamptz AS shared_at
FROM best r
CROSS JOIN chat
JOIN users u ON u.id = r.user_id
LEFT JOIN users by ON by.id = r.shared_by
WHERE u.id <> chat.author_id
ORDER BY COALESCE(NULLIF(u.display_name, ''), u.email);

-- name: SearchMyChats :many
-- Chat search over the caller's own feed — their chats plus the ones shared with
-- them, the set the sidebar lists. The team-wide scope is SearchTeamChats.
-- Scope messages to the caller's visible chats before ranking, and headline only the final page.
WITH visible AS (
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at
  FROM chats c
  WHERE c.author_id = @user_id AND c.status = 'active' AND NOT c.unlisted
  UNION ALL
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at
  FROM chat_members cm
  JOIN chats c ON c.id = cm.chat_id
  WHERE cm.user_id = @user_id AND cm.share_role IS NOT NULL
    AND c.author_id <> @user_id AND c.status = 'active' AND NOT c.unlisted
    AND (cm.shared_by IS DISTINCT FROM cm.user_id OR c.visibility = 'org'
      OR (c.source <> 'dashboard'
          AND EXISTS (SELECT 1 FROM messages m WHERE m.chat_id = c.id AND m.author_id = @user_id AND m.role <> 'system'))
      OR EXISTS (SELECT 1 FROM vessels v WHERE v.name = c.vessel AND v.owner_id = @user_id))
),
hits AS (
  SELECT DISTINCT ON (m.chat_id) m.chat_id, m.id AS msg_id, m.created_at AS msg_at,
    ts_rank_cd(m.content_tsv, websearch_to_tsquery('english', @query::text)) AS rank
  FROM visible v
  JOIN messages m ON m.chat_id = v.id
  WHERE m.role IN ('user', 'assistant')
    AND m.rewound_at IS NULL
    AND m.content_tsv @@ websearch_to_tsquery('english', @query::text)
  ORDER BY m.chat_id, rank DESC
)
SELECT t.id, t.source, t.external_key, t.title, t.status, t.vessel, t.parent_chat_id,
  t.created_at, t.last_message_at, t.completed_at, t.owner_email, t.mine, t.rank,
  COALESCE(ts_headline('english', m.content->>'text', websearch_to_tsquery('english', @query::text),
    'MaxWords=28, MinWords=12, MaxFragments=1, StartSel=<<, StopSel=>>'), '')::text AS snippet
FROM (
  SELECT c.id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at,
    owner.email::text AS owner_email,
    (c.author_id = @user_id)::bool AS mine,
    k.rank::real AS rank, k.msg_id, k.msg_at
  FROM (
    SELECT h.chat_id, h.rank, h.msg_id, h.msg_at FROM hits h
    UNION ALL
    SELECT tc.id, 0, NULL, NULL FROM visible tc
    WHERE tc.title ILIKE @title_like::text
      AND NOT EXISTS (SELECT 1 FROM hits h WHERE h.chat_id = tc.id)
  ) k
  JOIN visible c ON c.id = k.chat_id
  JOIN users owner ON owner.id = c.author_id
  ORDER BY mine DESC, rank DESC, c.last_message_at DESC
  LIMIT @lim
) t
LEFT JOIN messages m ON m.id = t.msg_id AND m.created_at = t.msg_at
ORDER BY t.mine DESC, t.rank DESC, t.last_message_at DESC;

-- name: SearchTeamChats :many
-- Every active chat the caller may open — authored, shared with them or posted
-- in (channel threads only) — or, for an admin (all_chats), every chat in the deployment.
WITH visible_non_admin AS (
  SELECT c.id FROM chats c
  WHERE NOT @all_chats::bool AND c.author_id = @user_id AND c.status = 'active' AND NOT c.unlisted
  UNION
  SELECT s.chat_id AS id FROM chat_members s JOIN chats sc ON sc.id = s.chat_id
  WHERE NOT @all_chats::bool AND s.user_id = @user_id AND s.share_role IS NOT NULL
    AND (s.shared_by IS DISTINCT FROM s.user_id OR sc.visibility = 'org'
      OR EXISTS (SELECT 1 FROM vessels v WHERE v.name = sc.vessel AND v.owner_id = @user_id))
  UNION
  SELECT pm.chat_id AS id FROM messages pm JOIN chats pc ON pc.id = pm.chat_id
  WHERE NOT @all_chats::bool AND pm.author_id = @user_id AND pm.role <> 'system' AND pc.source <> 'dashboard'
),
visible AS (
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at
  FROM chats c
  WHERE @all_chats::bool AND c.status = 'active' AND NOT c.unlisted
  UNION ALL
  SELECT c.id, c.author_id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at
  FROM visible_non_admin vna
  JOIN chats c ON c.id = vna.id
  WHERE NOT @all_chats::bool AND c.status = 'active' AND NOT c.unlisted
),
hits AS (
  SELECT DISTINCT ON (m.chat_id) m.chat_id, m.id AS msg_id, m.created_at AS msg_at,
    ts_rank_cd(m.content_tsv, websearch_to_tsquery('english', @query::text)) AS rank
  FROM visible v
  JOIN messages m ON m.chat_id = v.id
  WHERE m.role IN ('user', 'assistant')
    AND m.rewound_at IS NULL
    AND m.content_tsv @@ websearch_to_tsquery('english', @query::text)
  ORDER BY m.chat_id, rank DESC
)
SELECT t.id, t.source, t.external_key, t.title, t.status, t.vessel, t.parent_chat_id,
  t.created_at, t.last_message_at, t.completed_at, t.owner_email, t.mine, t.rank,
  COALESCE(ts_headline('english', m.content->>'text', websearch_to_tsquery('english', @query::text),
    'MaxWords=28, MinWords=12, MaxFragments=1, StartSel=<<, StopSel=>>'), '')::text AS snippet
FROM (
  SELECT c.id, c.source, c.external_key, c.title, c.status, c.vessel, c.parent_chat_id,
    c.created_at, c.last_message_at, c.completed_at,
    owner.email::text AS owner_email,
    (c.author_id = @user_id)::bool AS mine,
    k.rank::real AS rank, k.msg_id, k.msg_at
  FROM (
    SELECT h.chat_id, h.rank, h.msg_id, h.msg_at FROM hits h
    UNION ALL
    SELECT tc.id, 0, NULL, NULL FROM visible tc
    WHERE tc.title ILIKE @title_like::text
      AND NOT EXISTS (SELECT 1 FROM hits h WHERE h.chat_id = tc.id)
  ) k
  JOIN visible c ON c.id = k.chat_id
  JOIN users owner ON owner.id = c.author_id
  ORDER BY mine DESC, rank DESC, c.last_message_at DESC
  LIMIT @lim
) t
LEFT JOIN messages m ON m.id = t.msg_id AND m.created_at = t.msg_at
ORDER BY t.mine DESC, t.rank DESC, t.last_message_at DESC;

-- name: SetChatPRsOpenReady :exec
UPDATE chats c SET prs_open_ready = true
WHERE c.id = @id AND (@forced::bool OR EXISTS (SELECT 1 FROM chats p WHERE p.id = @parent_id::text AND p.prs_open_ready));

-- name: ClaimChatVessel :one
-- Replicas opening one channel chat race here: the first name to land is the vessel it runs on.
UPDATE chats SET vessel = @vessel::text
WHERE id = @id AND vessel IS NOT DISTINCT FROM sqlc.narg('old')::text
RETURNING vessel;

-- name: GetChatAuthorBySourceKey :one
SELECT c.author_id::text AS author_id, c.prs_open_ready
FROM chats c
WHERE c.source = $1 AND c.external_key = $2;

-- name: ListChatIDsOnVessel :many
SELECT id FROM chats WHERE vessel = $1;

-- name: ListDashboardChatVessels :many
SELECT external_key FROM chats
WHERE source = $1 AND status = $2 AND external_key = ANY(@names::text[]);
