-- The steps the control plane takes when a reviewed pull request would otherwise stall (issue #2804): a same-head
-- re-review after a fix round that pushed nothing, and the ready-to-merge word for a pull request whose author Task
-- ended. fix_task_id is the fix-round Task of a fix_round step, so the re-review follows that Task's end only.

-- +goose Up
CREATE TABLE review_rounds_new (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    action       TEXT    NOT NULL CHECK (action IN ('fix_round', 'auto_merge', 'ci_fix', 'rereview', 'ready_to_merge')),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    at           INTEGER NOT NULL,
    fix_task_id  TEXT    REFERENCES tasks (id),
    PRIMARY KEY (pull_request, head, action)
) STRICT;

INSERT INTO review_rounds_new (pull_request, head, action, task_id, at, fix_task_id)
SELECT r.pull_request, r.head, r.action, r.task_id, r.at,
       CASE WHEN r.action = 'fix_round' THEN (
           SELECT t.id FROM events e
           JOIN tasks t ON t.id = json_extract(e.payload, '$.fix_task')
           WHERE e.task_id = r.task_id
             AND e.kind = 'escalation'
             AND json_extract(e.payload, '$.kind') = 'review_round'
             AND json_extract(e.payload, '$.state') = 'fix_round'
             AND lower(json_extract(e.payload, '$.pull_request')) = lower(r.pull_request)
             AND lower(json_extract(e.payload, '$.head')) = lower(r.head)
           ORDER BY e.seq DESC
           LIMIT 1
       ) END
FROM review_rounds r;

DROP TABLE review_rounds;
ALTER TABLE review_rounds_new RENAME TO review_rounds;

-- +goose Down
CREATE TABLE review_rounds_old (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    action       TEXT    NOT NULL CHECK (action IN ('fix_round', 'auto_merge', 'ci_fix')),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    at           INTEGER NOT NULL,
    PRIMARY KEY (pull_request, head, action)
) STRICT;

INSERT INTO review_rounds_old (pull_request, head, action, task_id, at)
SELECT pull_request, head, action, task_id, at FROM review_rounds
WHERE action IN ('fix_round', 'auto_merge', 'ci_fix');

DROP TABLE review_rounds;
ALTER TABLE review_rounds_old RENAME TO review_rounds;
