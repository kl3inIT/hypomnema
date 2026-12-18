-- name: RecordReviewVerdict :exec
-- A follow-up on the same review Task that reviews the same head again replaces its verdict.
INSERT INTO review_verdicts (task_id, pull_request, head_sha, verdict, created_at)
VALUES (@task_id, @pull_request, @head_sha, @verdict, @now)
ON CONFLICT (task_id, head_sha) DO UPDATE SET pull_request = excluded.pull_request,
                                              verdict      = excluded.verdict,
                                              created_at   = excluded.created_at,
                                              body_sha256  = NULL;

-- name: SetReviewVerdictBody :exec
-- Records the PR/MR body sha256 read for a review verdict, once per verdict (issue #2833).
UPDATE review_verdicts
SET body_sha256 = @body_sha256
WHERE task_id = @task_id AND head_sha = @head_sha AND body_sha256 IS NULL;

-- name: ListReviewVerdicts :many
-- Every recorded verdict on a pull request, of any Run, newest first.
SELECT * FROM review_verdicts
WHERE pull_request = @pull_request COLLATE NOCASE
ORDER BY created_at DESC, task_id DESC;
