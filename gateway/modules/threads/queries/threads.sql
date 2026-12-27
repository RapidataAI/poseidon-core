-- name: CreateThread :one
INSERT INTO threads.threads (subject, anchor, quote, body, author_email, author_name, vessel_name)
VALUES (@subject, @anchor, @quote, @body, @author_email, @author_name, @vessel_name)
RETURNING *;

-- name: ListThreads :many
SELECT * FROM threads.threads
WHERE subject = @subject AND (@resolved::boolean OR resolved_at IS NULL)
ORDER BY created_at, id;

-- name: GetThread :one
SELECT * FROM threads.threads WHERE id = @id;

-- name: ListReplies :many
SELECT * FROM threads.replies
WHERE thread_id = ANY(@thread_ids::uuid[])
ORDER BY created_at, id;

-- name: AddReply :one
INSERT INTO threads.replies (thread_id, author_kind, author_email, author_name, body)
VALUES (@thread_id, @author_kind, @author_email, @author_name, @body)
RETURNING *;

-- name: ResolveThread :execrows
UPDATE threads.threads
SET resolved_at = now(), resolved_by = @resolved_by
WHERE id = @id AND resolved_at IS NULL;
