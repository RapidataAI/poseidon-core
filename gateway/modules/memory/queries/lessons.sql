-- name: OwnLessons :many
SELECT l.id, l.target, l.body, l.status, l.trigger, l.failed_trigger, l.reason
FROM memory.lessons l JOIN memory.lesson_hits h ON h.lesson_id = l.id AND h.owner_id = $1
ORDER BY l.id DESC;

-- name: SearchLessons :many
-- The lessons in any status that share the most words with q.
SELECT l.id, l.target, l.body, l.status, l.trigger, l.failed_trigger, l.reason
FROM memory.lessons l
CROSS JOIN (SELECT replace(plainto_tsquery('english', sqlc.arg(q)::text)::text, '&', '|')::tsquery AS any_word) q
WHERE to_tsvector('english', l.body) @@ q.any_word
ORDER BY ts_rank(to_tsvector('english', l.body), q.any_word) DESC, l.id DESC
LIMIT 20;

-- name: LessonStandings :many
-- How the org's lessons are doing, in people. An open one counts only who learned it since it last changed.
SELECT l.id, l.target, l.body, l.status, l.trigger, l.reason, l.since, v.helped, v.off, v.wrong,
       (SELECT count(*) FROM memory.lesson_hits h
        WHERE h.lesson_id = l.id AND (l.status <> 'open' OR h.verified AND h.at > l.since))::bigint AS holders
FROM memory.lessons l JOIN memory.lesson_votes v ON v.lesson_id = l.id
WHERE sqlc.arg(all_statuses)::bool OR l.status = 'live'
ORDER BY l.status = 'live' DESC, l.since DESC, l.id DESC
LIMIT 1000;

-- name: ListLiveLessons :many
-- What sessions match commands against, the freshest first: a new lesson outranks an old one nobody confirms.
SELECT id, round, target, body, trigger FROM memory.lessons
WHERE status = 'live'
ORDER BY greatest(since, confirmed_at) DESC, id DESC
LIMIT 1000;

-- name: LiveLessonIDs :many
SELECT id FROM memory.lessons WHERE status = 'live' ORDER BY id;

-- name: CreateLesson :one
INSERT INTO memory.lessons (target, body) VALUES ($1, $2) RETURNING id;

-- name: LockLesson :one
SELECT id, round, status, trigger, failed_trigger, reason FROM memory.lessons WHERE id = $1 FOR UPDATE;

-- name: SetLessonTrigger :exec
UPDATE memory.lessons SET trigger = $2, reason = '' WHERE id = $1;

-- name: SharedWords :one
-- How many words, stop words aside, quote and the lesson's body have in common.
SELECT count(*) FROM (
  SELECT unnest(tsvector_to_array(to_tsvector('english', l.body))) FROM memory.lessons l WHERE l.id = $1
  INTERSECT
  SELECT unnest(tsvector_to_array(to_tsvector('english', sqlc.arg(quote)::text)))
) shared;

-- name: AddLessonHit :exec
INSERT INTO memory.lesson_hits (lesson_id, owner_id, memory_path, verified, at) VALUES ($1, $2, $3, true, clock_timestamp())
ON CONFLICT (lesson_id, owner_id) DO UPDATE SET memory_path = EXCLUDED.memory_path, verified = true, at = EXCLUDED.at;

-- name: PutLessonReport :exec
INSERT INTO memory.lesson_reports (lesson_id, owner_id, verdict, at) VALUES ($1, $2, $3, clock_timestamp())
ON CONFLICT (lesson_id, owner_id) DO UPDATE SET verdict = EXCLUDED.verdict, at = EXCLUDED.at;

-- name: ConfirmLesson :exec
UPDATE memory.lessons SET confirmed_at = clock_timestamp() WHERE id = $1;

-- name: PauseLiveLessons :exec
-- Moves every live lesson's clock along by the time since the last sweep.
UPDATE memory.lessons SET confirmed_at = greatest(since, confirmed_at) + make_interval(secs => sqlc.arg(seconds)::float8)
WHERE status = 'live';

-- name: LessonEvidence :one
-- What counts for a lesson since its last change of status, in people.
SELECT v.helped, v.off, v.wrong, greatest(l.since, l.confirmed_at)::timestamptz AS confirmed_at,
       (SELECT count(*) FROM memory.lesson_hits h WHERE h.lesson_id = l.id AND h.verified AND h.at > l.since)::bigint AS holders
FROM memory.lessons l JOIN memory.lesson_votes v ON v.lesson_id = l.id
WHERE l.id = $1;

-- name: MoveLesson :exec
UPDATE memory.lessons SET status = $2, trigger = $3, failed_trigger = $4, reason = $5, since = clock_timestamp(),
  confirmed_at = NULL, round = round + ($2 = 'live')::int
WHERE id = $1;

-- name: DecideLesson :one
UPDATE memory.lessons SET status = sqlc.arg(status), decided_by = sqlc.arg(decided_by), decided_at = now(),
  vessel = sqlc.narg(vessel), since = clock_timestamp(), reason = ''
WHERE id = sqlc.arg(id) AND status = ANY (sqlc.arg(from_status)::text[])
RETURNING id, target, body;

-- name: OptedOut :one
SELECT EXISTS (SELECT 1 FROM memory.lesson_optouts WHERE owner_id = $1)::bool;

-- name: OptOut :exec
INSERT INTO memory.lesson_optouts (owner_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: OptIn :exec
DELETE FROM memory.lesson_optouts WHERE owner_id = $1;

-- name: GetLesson :one
SELECT target, body, status FROM memory.lessons WHERE id = $1;
