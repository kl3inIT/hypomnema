-- name: ReviewRoundTaken :one
-- Whether the control plane already took action after the verdict of a pull request's head (issue #2091).
SELECT CAST(count(*) AS INTEGER) AS n FROM review_rounds
WHERE pull_request = @pull_request COLLATE NOCASE AND head = @head AND action = @action;

-- name: RecordReviewRound :exec
-- The control plane took action after the verdict of a pull request's head, on task_id: once per head and action.
INSERT INTO review_rounds (pull_request, head, action, task_id, at)
VALUES (@pull_request, @head, @action, @task_id, @at);

-- name: SetReviewRoundFixTask :exec
-- The fix-round Task a fix_round step created, so the same-head re-review waits for its end (issue #2804).
UPDATE review_rounds SET fix_task_id = @fix_task_id
WHERE pull_request = @pull_request COLLATE NOCASE AND head = @head AND action = 'fix_round';

-- name: FixRoundTaskOf :one
-- The fix-round Task of a pull request head's fix_round step; empty when none was made or the step predates it.
SELECT COALESCE(fix_task_id, '') AS fix_task_id FROM review_rounds
WHERE pull_request = @pull_request COLLATE NOCASE AND head = @head AND action = 'fix_round';

-- name: RereviewRoundsOf :many
-- The heads of a pull request whose review was run again on the same head, and when (issue #2804).
SELECT head, at FROM review_rounds
WHERE pull_request = @pull_request COLLATE NOCASE AND action = 'rereview';

-- name: BodyUnchangedSentForDispatch :one
-- Whether a body_unchanged send-back escalation was already emitted for this fix-round Dispatch (issue #2833).
SELECT CAST(count(*) AS INTEGER) AS n FROM events
WHERE task_id = @task_id
  AND dispatch_id = @dispatch_id
  AND kind = 'escalation'
  AND json_extract(payload, '$.kind') = 'review_round'
  AND json_extract(payload, '$.state') = 'body_unchanged';

-- name: BodyUnchangedSentForTask :one
-- How many body_unchanged escalations have been emitted for this fix-round Task (issue #2833).
SELECT CAST(count(*) AS INTEGER) AS n FROM events
WHERE task_id = @task_id
  AND kind = 'escalation'
  AND json_extract(payload, '$.kind') = 'review_round'
  AND json_extract(payload, '$.state') = 'body_unchanged';
