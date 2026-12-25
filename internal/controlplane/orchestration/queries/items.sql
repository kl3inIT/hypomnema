-- name: InsertDispatchItem :execrows
INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at)
VALUES (@dispatch_id, @seq, @kind, @data, @now)
ON CONFLICT (dispatch_id, seq) DO NOTHING;

-- name: LastDispatchItemSeq :one
SELECT CAST(coalesce(max(seq), 0) AS INTEGER) AS seq FROM dispatch_items WHERE dispatch_id = @dispatch_id;

-- name: ListDispatchItemsAfter :many
SELECT * FROM dispatch_items WHERE dispatch_id = @dispatch_id AND seq > @after ORDER BY seq LIMIT @lim;

-- name: ListDispatchItemsBefore :many
SELECT * FROM dispatch_items WHERE dispatch_id = @dispatch_id AND seq < @before ORDER BY seq DESC LIMIT @lim;

-- name: ListEarlierDispatchMessages :many
-- Messages of earlier Dispatches of the Task, newest first, paged by (cursor_dispatch_id, cursor_seq) for
-- hand-off selection (issues #689, #2819). Pass empty cursor_dispatch_id for the first batch.
SELECT i.dispatch_id, i.seq, i.kind, i.data, i.created_at
FROM dispatches p
JOIN dispatches d ON d.task_id = p.task_id
JOIN dispatch_items i ON i.dispatch_id = p.id
LEFT JOIN dispatches c ON c.id = @cursor_dispatch_id
WHERE d.id = @id AND p.declined_low_disk = 0
  AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
  AND (
      c.id IS NULL
      OR p.created_at < c.created_at
      OR (p.created_at = c.created_at AND p.rowid < c.rowid)
      OR (p.created_at = c.created_at AND p.rowid = c.rowid AND i.seq < @cursor_seq)
  )
  AND i.kind = 'message'
ORDER BY p.created_at DESC, p.rowid DESC, i.seq DESC
LIMIT @lim;

-- name: LatestEarlierDispatchItemByKind :one
-- The newest item of one kind across earlier Dispatches of the Task (issues #689, #2819).
SELECT i.dispatch_id, i.seq, i.kind, i.data, i.created_at
FROM dispatches p
JOIN dispatches d ON d.task_id = p.task_id
JOIN dispatch_items i ON i.dispatch_id = p.id
WHERE d.id = @id AND p.declined_low_disk = 0
  AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
  AND i.kind = @kind
ORDER BY p.created_at DESC, p.rowid DESC, i.seq DESC
LIMIT 1;

-- name: LatestEarlierFileChange :one
-- The newest successful file-changing tool call across earlier Dispatches of the Task (issues #689, #2819).
-- Materializing failed (dispatch_id, call_id) once avoids O(N^2) correlated scans when a Dispatch has many failed edits.
WITH failed_calls AS (
    SELECT DISTINCT r.dispatch_id, json_extract(r.data, '$.call_id') AS call_id
    FROM dispatches p
    JOIN dispatches d ON d.task_id = p.task_id
    JOIN dispatch_items r ON r.dispatch_id = p.id
    WHERE d.id = @id AND p.declined_low_disk = 0
      AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
      AND r.kind = 'tool_result'
      AND json_valid(r.data)
      AND coalesce(json_extract(r.data, '$.failed'), 0) <> 0
      AND coalesce(json_extract(r.data, '$.call_id'), '') <> ''
)
SELECT i.dispatch_id, i.seq, i.kind, i.data, i.created_at
FROM dispatches p
JOIN dispatches d ON d.task_id = p.task_id
JOIN dispatch_items i ON i.dispatch_id = p.id
LEFT JOIN failed_calls f
  ON f.dispatch_id = i.dispatch_id
 AND f.call_id = json_extract(i.data, '$.call_id')
WHERE d.id = @id AND p.declined_low_disk = 0
  AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
  AND i.kind = 'tool_call'
  AND json_valid(i.data)
  AND lower(coalesce(json_extract(i.data, '$.tool'), '')) IN ('write', 'edit', 'multiedit', 'notebookedit', 'apply_patch', 'patch')
  AND f.dispatch_id IS NULL
ORDER BY p.created_at DESC, p.rowid DESC, i.seq DESC
LIMIT 1;

-- name: ListEarlierNonMessageDispatchItems :many
-- Non-reasoning, non-message items of earlier Dispatches of the Task, newest first, paged by
-- (cursor_dispatch_id, cursor_seq) for hand-off selection (issues #689, #2819). Pass empty cursor_dispatch_id
-- for the first batch.
SELECT i.dispatch_id, i.seq, i.kind, i.data, i.created_at
FROM dispatches p
JOIN dispatches d ON d.task_id = p.task_id
JOIN dispatch_items i ON i.dispatch_id = p.id
LEFT JOIN dispatches c ON c.id = @cursor_dispatch_id
WHERE d.id = @id AND p.declined_low_disk = 0
  AND (p.created_at < d.created_at OR (p.created_at = d.created_at AND p.rowid < d.rowid))
  AND (
      c.id IS NULL
      OR p.created_at < c.created_at
      OR (p.created_at = c.created_at AND p.rowid < c.rowid)
      OR (p.created_at = c.created_at AND p.rowid = c.rowid AND i.seq < @cursor_seq)
  )
  AND i.kind NOT IN ('reasoning', 'message')
ORDER BY p.created_at DESC, p.rowid DESC, i.seq DESC
LIMIT @lim;

-- name: SetDispatchActivity :exec
UPDATE dispatches SET activity = @activity WHERE id = @id;

-- name: ListDispatchesWithOldItems :many
-- The Dispatches settled before @settled_before not yet found without items: the condition is that of the partial index
-- dispatches_items_kept, so a Dispatch already cleaned is not read (issue #2921).
SELECT id FROM dispatches
WHERE settled_at < CAST(@settled_before AS INTEGER) AND items_dropped_at IS NULL
ORDER BY settled_at, id LIMIT @lim;

-- name: DeleteOldDispatchItems :execrows
DELETE FROM dispatch_items
WHERE dispatch_items.dispatch_id = @dispatch_id AND dispatch_items.seq IN (
    SELECT i.seq FROM dispatch_items i JOIN dispatches d ON d.id = i.dispatch_id
    WHERE i.dispatch_id = @dispatch_id AND d.settled_at < CAST(@settled_before AS INTEGER)
    ORDER BY i.seq LIMIT @lim);

-- name: MarkDispatchItemsDropped :exec
UPDATE dispatches SET items_dropped_at = CAST(@now AS INTEGER)
WHERE id = @id AND settled_at < CAST(@settled_before AS INTEGER) AND items_dropped_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM dispatch_items i WHERE i.dispatch_id = dispatches.id);

-- name: DispatchHasToolCalls :one
SELECT CAST(EXISTS (
    SELECT 1 FROM dispatch_items
    WHERE dispatch_id = @dispatch_id AND kind IN ('tool_call', 'tool_result')
) AS INTEGER) AS has_tools;
