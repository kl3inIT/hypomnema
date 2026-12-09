-- name: ListReviewFindings :many
-- Every finding of a pull request's reviews, in the order they were found.
SELECT * FROM review_findings
WHERE pull_request = @pull_request
ORDER BY created_at, rowid;

-- name: InsertReviewFinding :exec
-- An id two reviews would share keeps the first finding: a review's success is not refused for it.
INSERT INTO review_findings (pull_request, id, task_id, head_sha, priority, path, line, body, created_at)
VALUES (@pull_request, @id, @task_id, @head_sha, @priority, @path, @line, @body, @now)
ON CONFLICT (pull_request, id) DO NOTHING;

-- name: CloseReviewFinding :exec
UPDATE review_findings
SET state = @state, closed_by = @closed_by, closed_head = @closed_head, reason = @reason, closed_at = @now
WHERE pull_request = @pull_request AND id = @id AND state = 'open';
