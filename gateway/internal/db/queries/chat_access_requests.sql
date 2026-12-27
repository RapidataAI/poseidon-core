-- name: InsertChatAccessRequest :execrows
-- Zero rows when the requester already asked, so a repeat click notifies no one.
INSERT INTO chat_members (chat_id, user_id, access_requested_at)
VALUES (@chat_id, @requester_id, now())
ON CONFLICT (chat_id, user_id) DO UPDATE SET access_requested_at = EXCLUDED.access_requested_at
WHERE chat_members.access_requested_at IS NULL;

-- name: DeleteChatAccessRequest :execrows
UPDATE chat_members SET access_requested_at = NULL
WHERE chat_id = @chat_id AND user_id = @requester_id AND access_requested_at IS NOT NULL;

-- name: ListChatAccessRequestsForAuthor :many
-- Every open ask on the author's chats, newest first.
SELECT c.id AS chat_id, c.source, c.external_key, c.title,
       u.id::text AS requester_id, u.email AS requester_email, u.display_name AS requester_name, r.access_requested_at::timestamptz AS created_at
FROM chat_members r
JOIN chats c ON c.id = r.chat_id
JOIN users u ON u.id = r.user_id
WHERE c.author_id = @author_id AND r.access_requested_at IS NOT NULL
ORDER BY r.access_requested_at DESC;
