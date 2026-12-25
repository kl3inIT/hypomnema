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
-- The recorded verdicts on a pull request, of any Run, newest first, without those of the automatic reviews of GitLab
-- merge requests no worker made (issue #2930): these only comment, so no fix, status, round or admission reads them.
SELECT v.* FROM review_verdicts v
JOIN tasks t ON t.id = v.task_id
JOIN runs r ON r.id = t.run_id
WHERE v.pull_request = @pull_request COLLATE NOCASE AND r.created_by <> 'gitlab'
ORDER BY v.created_at DESC, v.task_id DESC;

-- name: ListAllReviewVerdicts :many
-- Every recorded verdict on a pull request, for the findings ledger and the next automatic review.
SELECT * FROM review_verdicts
WHERE pull_request = @pull_request COLLATE NOCASE
ORDER BY created_at DESC, task_id DESC;
