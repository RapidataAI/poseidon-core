-- name: CreateDecomposition :one
INSERT INTO splits.decompositions (vessel_name) VALUES (@vessel::text) RETURNING id;

-- name: InsertSubtask :exec
INSERT INTO splits.proposed_subtasks (decomposition_id, repo, goal, seed_prompt, model, effort, detached, ordinal, machine)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: SupersedePending :execrows
-- A fresh proposal replaces the vessel's pending one rather than queueing behind it.
UPDATE splits.decompositions SET status = 'superseded', decided_at = now()
WHERE vessel_name = @vessel::text AND status = 'pending';

-- name: HasPending :one
SELECT EXISTS (SELECT 1 FROM splits.decompositions WHERE vessel_name = @vessel::text AND status = 'pending');

-- name: PendingSubtasks :many
SELECT d.vessel_name::text AS vessel, d.requested_at, s.repo, s.goal, s.seed_prompt, s.model, s.effort, s.detached, s.machine
FROM splits.proposed_subtasks s
JOIN splits.decompositions d ON d.id = s.decomposition_id
WHERE d.vessel_name = ANY(@vessels::text[]) AND d.status = 'pending'
ORDER BY d.vessel_name, s.ordinal;

-- name: MarkPendingAuto :exec
-- An auto-approval counts against the budget from its first spawned child, even if a later one fails.
UPDATE splits.decompositions SET auto = true WHERE vessel_name = @vessel::text AND status = 'pending';

-- name: DecideLatest :exec
UPDATE splits.decompositions SET status = sqlc.arg(status), decided_at = now(), decided_by = sqlc.narg(decided_by),
  auto = sqlc.arg(auto), auto_grant = sqlc.arg(auto_grant)
WHERE id = (
  SELECT d.id FROM splits.decompositions d
  WHERE d.vessel_name = sqlc.arg(vessel)::text AND d.status = 'pending'
  ORDER BY d.requested_at DESC
  LIMIT 1
);

-- name: PlaceChild :exec
-- Names the child a subtask of parent's pending decomposition spawned: the first unspawned
-- subtask with its goal, else a new row for one the approver added. A placed child stays put.
WITH d AS (
  SELECT id FROM splits.decompositions WHERE vessel_name = @parent::text AND status = 'pending'
  ORDER BY requested_at DESC LIMIT 1
), hit AS (
  UPDATE splits.proposed_subtasks SET vessel = @child::text, detached = @detached
  WHERE id = (SELECT s.id FROM splits.proposed_subtasks s, d WHERE s.decomposition_id = d.id AND s.vessel IS NULL
              AND s.goal = @goal ORDER BY s.ordinal LIMIT 1)
    AND NOT EXISTS (SELECT 1 FROM splits.proposed_subtasks p WHERE p.vessel = @child::text)
  RETURNING id
)
INSERT INTO splits.proposed_subtasks (decomposition_id, repo, goal, seed_prompt, model, effort, detached, ordinal, vessel, machine)
SELECT d.id, sqlc.narg('repo'), @goal, sqlc.narg('seed_prompt'), sqlc.narg('model'), sqlc.narg('effort'), @detached,
  (SELECT COALESCE(max(ordinal), -1) + 1 FROM splits.proposed_subtasks WHERE decomposition_id = d.id), @child::text,
  sqlc.narg('machine')
FROM d WHERE NOT EXISTS (SELECT 1 FROM hit)
ON CONFLICT (vessel) DO NOTHING;

-- name: Parents :many
-- The vessel each child was spawned under; a detached root has none.
SELECT s.vessel::text AS child, d.vessel_name::text AS parent
FROM splits.proposed_subtasks s
JOIN splits.decompositions d ON d.id = s.decomposition_id
WHERE s.vessel = ANY(@vessels::text[]) AND NOT s.detached AND d.vessel_name IS NOT NULL;

-- name: Lineages :many
-- Each of vessels' parent and the root of its tree; a root of no tree is absent.
WITH RECURSIVE up(child, parent, node, depth) AS (
  SELECT s.vessel, d.vessel_name, d.vessel_name, 0
  FROM splits.proposed_subtasks s
  JOIN splits.decompositions d ON d.id = s.decomposition_id
  WHERE s.vessel = ANY(@vessels::text[]) AND NOT s.detached AND d.vessel_name IS NOT NULL
  UNION
  SELECT u.child, u.parent, d.vessel_name, u.depth + 1 FROM up u
  JOIN splits.proposed_subtasks s ON s.vessel = u.node AND NOT s.detached
  JOIN splits.decompositions d ON d.id = s.decomposition_id AND d.vessel_name IS NOT NULL
  WHERE u.depth < 16
)
SELECT DISTINCT ON (child) child::text AS child, parent::text AS parent, node::text AS root
FROM up ORDER BY child, depth DESC;

-- name: Children :many
SELECT s.vessel::text AS child
FROM splits.proposed_subtasks s
JOIN splits.decompositions d ON d.id = s.decomposition_id
WHERE d.vessel_name = @parent::text AND NOT s.detached AND s.vessel IS NOT NULL;

-- name: Root :one
-- Walks up from vessel to the root of its tree (stopping on a cycle or max_depth).
WITH RECURSIVE up(node, depth, visited) AS (
  SELECT @vessel::text, 0, ARRAY[@vessel::text]
  UNION ALL
  SELECT d.vessel_name, u.depth + 1, u.visited || d.vessel_name
  FROM up u
  JOIN splits.proposed_subtasks s ON s.vessel = u.node AND NOT s.detached
  JOIN splits.decompositions d ON d.id = s.decomposition_id AND d.vessel_name IS NOT NULL
  WHERE u.depth < @max_depth::int AND NOT (d.vessel_name = ANY(u.visited))
)
SELECT node::text AS root, depth::int AS depth
FROM up
ORDER BY depth DESC
LIMIT 1;

-- name: Tree :many
-- Every vessel under root, root included, with its depth below it.
WITH RECURSIVE tree(name, depth) AS (
  SELECT @root::text, 0
  UNION
  SELECT s.vessel, t.depth + 1 FROM tree t
  JOIN splits.decompositions d ON d.vessel_name = t.name
  JOIN splits.proposed_subtasks s ON s.decomposition_id = d.id
  WHERE NOT s.detached AND s.vessel IS NOT NULL AND t.depth < 16
)
SELECT name::text AS name, min(depth)::int AS depth FROM tree GROUP BY name;

-- name: Budget :one
-- Children auto-approval spawned anywhere under the root, and the extra auto-approvals humans granted there.
WITH RECURSIVE tree(name) AS (
  SELECT @root::text
  UNION
  SELECT s.vessel FROM tree t
  JOIN splits.decompositions d ON d.vessel_name = t.name
  JOIN splits.proposed_subtasks s ON s.decomposition_id = d.id
  WHERE NOT s.detached AND s.vessel IS NOT NULL
), auto AS (
  SELECT d.id, d.status FROM splits.decompositions d
  WHERE d.auto AND d.vessel_name IN (SELECT name FROM tree)
)
SELECT
  (SELECT count(*) FROM splits.proposed_subtasks s JOIN auto a ON a.id = s.decomposition_id
   WHERE NOT s.detached AND (a.status = 'approved' OR s.vessel IS NOT NULL))::int AS spawned,
  (SELECT coalesce(sum(d.auto_grant), 0) FROM splits.decompositions d
   WHERE d.status = 'approved' AND d.vessel_name IN (SELECT name FROM tree))::int AS granted;

-- name: MarkStallNoticed :execrows
-- Claims the one notice to child's parent that it stopped without finishing a turn.
UPDATE splits.proposed_subtasks SET stall_noticed_at = now()
WHERE vessel = @child::text AND NOT detached AND stall_noticed_at IS NULL;
