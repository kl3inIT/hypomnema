-- +goose Up
-- Keep retired vault versions read by a Routine's script for masking while the run still exists (issue #2444).
DROP VIEW vault_mask_read_contexts;

CREATE VIEW vault_mask_read_contexts AS
SELECT sr.version_id, CAST(NULL AS INTEGER) AS settled_at
FROM secret_reads sr JOIN chats c ON c.id = sr.chat_id
WHERE sr.tool = 1 AND sr.version_id <> ''
UNION ALL
SELECT sr.version_id, CASE
    WHEN (c.status = 'open' AND r.status = 'open')
      OR d.result IS NOT NULL OR d.activity IS NOT NULL
      OR EXISTS (SELECT 1 FROM chats rc WHERE rc.id = r.chat_id)
      OR EXISTS (SELECT 1 FROM dispatch_items i WHERE i.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM dispatch_effects e WHERE e.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM questions q WHERE q.dispatch_id = d.id)
    THEN NULL ELSE d.settled_at END AS settled_at
FROM secret_reads sr
JOIN dispatches d ON d.id = sr.dispatch_id
JOIN conversations c ON c.id = d.conversation_id
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE sr.tool = 1 AND sr.version_id <> ''
UNION ALL
SELECT sr.version_id, CAST(NULL AS INTEGER) AS settled_at
FROM secret_reads sr JOIN routine_runs rr ON rr.id = sr.routine_run_id
WHERE sr.tool = 1 AND sr.version_id <> '';

-- +goose Down
DROP VIEW vault_mask_read_contexts;

CREATE VIEW vault_mask_read_contexts AS
SELECT sr.version_id, CAST(NULL AS INTEGER) AS settled_at
FROM secret_reads sr JOIN chats c ON c.id = sr.chat_id
WHERE sr.tool = 1 AND sr.version_id <> ''
UNION ALL
SELECT sr.version_id, CASE
    WHEN (c.status = 'open' AND r.status = 'open')
      OR d.result IS NOT NULL OR d.activity IS NOT NULL
      OR EXISTS (SELECT 1 FROM chats rc WHERE rc.id = r.chat_id)
      OR EXISTS (SELECT 1 FROM dispatch_items i WHERE i.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM dispatch_effects e WHERE e.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM questions q WHERE q.dispatch_id = d.id)
    THEN NULL ELSE d.settled_at END AS settled_at
FROM secret_reads sr
JOIN dispatches d ON d.id = sr.dispatch_id
JOIN conversations c ON c.id = d.conversation_id
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE sr.tool = 1 AND sr.version_id <> '';
