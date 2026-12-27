-- Queries for chat_tool_events, the summarized tool calls behind a chat's "What I did".

-- name: InsertChatToolEvent :one
INSERT INTO chat_tool_events (chat_id, tool, verb, target, result, outcome, additions, deletions, plan, detail, duration_ms, summary)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING id, at;

-- name: ListChatToolEvents :many
-- A chat's tool calls after the given id, oldest first; the reader passes the last id it holds.
-- The detail stays behind: a reader fetches one when it opens that step.
SELECT id, at, tool, verb, target, result, outcome, additions, deletions, plan, duration_ms, summary, (detail IS NOT NULL)::bool AS has_detail
FROM chat_tool_events
WHERE chat_id = $1 AND id > $2
ORDER BY id
LIMIT $3;

-- name: GetChatToolEventDetail :one
SELECT detail FROM chat_tool_events WHERE chat_id = $1 AND id = $2;

-- name: CopyChatToolEvents :execrows
-- Copy the tool calls a fork keeps, keeping when each ran: those by @through_seq's message (0 = all),
-- minus a rewound branch's, which ran between a rewound message's predecessor and the rewind.
INSERT INTO chat_tool_events (chat_id, at, tool, verb, target, result, outcome, additions, deletions, plan, detail, duration_ms, summary)
SELECT @dest_chat_id, e.at, e.tool, e.verb, e.target, e.result, e.outcome, e.additions, e.deletions, e.plan, e.detail, e.duration_ms, e.summary
FROM chat_tool_events e
WHERE e.chat_id = @source_chat_id
  AND (@through_seq::bigint = 0
       OR e.at <= (SELECT c.created_at FROM messages c WHERE c.chat_id = @source_chat_id AND c.seq = @through_seq::bigint))
  AND NOT EXISTS (
    SELECT 1 FROM messages r
    LEFT JOIN messages p ON p.chat_id = r.chat_id AND p.seq = r.seq - 1
    WHERE r.chat_id = @source_chat_id AND r.rewound_at IS NOT NULL
      AND e.at > COALESCE(p.created_at, '-infinity'::timestamptz) AND e.at <= r.rewound_at)
ORDER BY e.id;
