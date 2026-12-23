-- name: RecordReviewVerdict :exec
-- A follow-up on the same review Task that reviews the same head again replaces its verdict.
INSERT INTO review_verdicts (task_id, pull_request, head_sha, verdict, created_at, body_sha256)
VALUES (@task_id, @pull_request, @head_sha, @verdict, @now, @body_sha256)
ON CONFLICT (task_id, head_sha) DO UPDATE SET pull_request = excluded.pull_request,
                                              verdict      = excluded.verdict,
                                              created_at   = excluded.created_at,
                                              body_sha256  = excluded.body_sha256;

-- name: SnapshotReviewBody :exec
-- A reviewer Task's first Dispatch since its last verdict started: later ones may go on from what it read.
INSERT INTO review_body_snapshots (task_id, body_sha256) VALUES (@task_id, @body_sha256)
ON CONFLICT (task_id) DO NOTHING;

-- name: TakeReviewBodySnapshot :one
DELETE FROM review_body_snapshots WHERE task_id = @task_id RETURNING body_sha256;

-- name: ListReviewVerdicts :many
-- Every recorded verdict on a pull request, of any Run, newest first.
SELECT * FROM review_verdicts
WHERE pull_request = @pull_request COLLATE NOCASE
ORDER BY created_at DESC, task_id DESC;
