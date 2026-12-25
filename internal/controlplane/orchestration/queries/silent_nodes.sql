-- name: NodesWithWork :many
-- The nodes with unsettled Dispatches, and when each was last heard (issue #2929).
SELECT n.id, n.name, n.last_seen_at FROM nodes n
WHERE n.id IN (SELECT d.node_id FROM dispatches d WHERE d.status IN (sqlc.slice(statuses)))
ORDER BY n.name;

-- name: ListUnknownUnderCancel :many
-- The unknown Dispatches whose Task has a cancel pending (issue #2929). The reaper asks at every pass: CROSS JOIN keeps
-- the order from the few unknown ones to their Tasks.
SELECT d.id, d.node_id FROM dispatches d CROSS JOIN tasks t ON t.id = d.task_id
WHERE d.status IN ('unknown', 'stop_unknown') AND t.cancel_requested_at IS NOT NULL;

-- name: UnsettledWork :many
-- The unsettled Dispatches of a node, '' for every node, with what decides whether their work may leave it (issue
-- #2929). requested: a request to a service is pending or approved for the Task, its own or one it shares with another
-- Task of its Run (approval_tasks), or one is approved for the rest of its Run; an approval's Run is its Task's.
SELECT d.id, d.epoch, d.status, d.node_id, c.account_ref, sqlc.embed(tasks), sqlc.embed(runs),
       CAST(EXISTS (
           SELECT 1 FROM approvals a WHERE a.run_id = runs.id
             AND ((a.task_id = tasks.id AND a.status IN ('pending', 'approved'))
                  OR (a.status = 'approved' AND a.scope = 'session'))
       ) OR EXISTS (
           SELECT 1 FROM approval_tasks t JOIN approvals a ON a.id = t.approval_id
           WHERE t.task_id = tasks.id AND a.status IN ('pending', 'approved')
       ) AS INTEGER) AS requested
FROM dispatches d
JOIN conversations c ON c.id = d.conversation_id
JOIN tasks ON tasks.id = d.task_id
JOIN runs ON runs.id = tasks.run_id
WHERE (CAST(@node_id AS TEXT) = '' OR d.node_id = @node_id) AND d.status IN (sqlc.slice(statuses))
ORDER BY d.created_at, d.id;

-- name: NodesHandedOverFrom :many
-- The nodes each Task was handed over from (@handed_over is such an ending's summary) with no Dispatch of it started
-- on another node since (issue #2929). Since is by the order of creation, which a step of the wall clock does not
-- change: a Task has one unsettled Dispatch at a time. @handed_over comes before the slice, as in NodesToAvoidForTasks.
SELECT d.task_id, d.node_id FROM dispatches d
WHERE d.failure_class = 'lost' AND json_extract(d.result, '$.summary') = CAST(@handed_over AS TEXT)
  AND NOT EXISTS (SELECT 1 FROM dispatches s
                  WHERE s.task_id = d.task_id AND s.node_id <> d.node_id AND s.rowid > d.rowid
                    AND s.started_at IS NOT NULL)
  AND d.task_id IN (sqlc.slice(task_ids));
