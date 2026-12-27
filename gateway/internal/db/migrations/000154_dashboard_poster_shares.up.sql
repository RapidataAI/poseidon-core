-- Posting stops granting edit access on dashboard chats; each existing poster keeps it as a share from the author.
INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
SELECT c.id, p.author_id, 'collaborator', c.author_id, p.first_at
FROM chats c
JOIN (
  SELECT m.chat_id, m.author_id, min(m.created_at) AS first_at
  FROM messages m
  WHERE m.author_id IS NOT NULL AND m.role <> 'system'
  GROUP BY m.chat_id, m.author_id
) p ON p.chat_id = c.id
WHERE c.source = 'dashboard' AND p.author_id <> c.author_id
ON CONFLICT (chat_id, user_id) DO UPDATE
  SET share_role = 'collaborator', shared_by = EXCLUDED.shared_by, shared_at = EXCLUDED.shared_at, access_requested_at = NULL
  WHERE chat_members.share_role IS DISTINCT FROM 'collaborator';
