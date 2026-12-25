-- name: QueueGitLabReviewNote :exec
-- A later verdict on the same head replaces the one before it.
INSERT INTO gitlab_review_notes (pull_request, head_sha, repo_host, repo, task_id, verdict, reason, unplaced,
    earlier_unplaced, queued_at)
VALUES (@pull_request, @head_sha, @repo_host, @repo, @task_id, @verdict, @reason, @unplaced, @earlier_unplaced, @now)
ON CONFLICT (pull_request, head_sha) DO UPDATE SET task_id          = excluded.task_id,
                                                   verdict          = excluded.verdict,
                                                   reason           = excluded.reason,
                                                   unplaced         = excluded.unplaced,
                                                   earlier_unplaced = excluded.earlier_unplaced,
                                                   queued_at        = excluded.queued_at,
                                                   done_at          = NULL,
                                                   outcome          = NULL,
                                                   error            = '';

-- name: LatestGitLabReviewNote :one
SELECT * FROM gitlab_review_notes
WHERE pull_request = @pull_request
ORDER BY queued_at DESC, head_sha
LIMIT 1;

-- name: WaitingGitLabReviewNotes :many
SELECT * FROM gitlab_review_notes
WHERE done_at IS NULL
ORDER BY queued_at, pull_request, head_sha;

-- name: GitLabReviewNoteWaits :one
-- Whether the row as it was read still waits: switching its repository off ends it, and a newer verdict replaces it.
SELECT count(*) FROM gitlab_review_notes
WHERE pull_request = @pull_request AND head_sha = @head_sha AND task_id = @task_id AND verdict = @verdict
  AND queued_at = @queued_at AND done_at IS NULL;

-- name: FinishGitLabReviewNote :exec
-- Only the row as it was read: a verdict queued meanwhile waits to be posted.
UPDATE gitlab_review_notes
SET done_at = @now, outcome = @outcome, error = @error
WHERE pull_request = @pull_request AND head_sha = @head_sha AND task_id = @task_id AND verdict = @verdict
  AND queued_at = @queued_at AND done_at IS NULL;

-- name: FailGitLabReviewNote :exec
UPDATE gitlab_review_notes
SET error = @error
WHERE pull_request = @pull_request AND head_sha = @head_sha AND queued_at = @queued_at AND done_at IS NULL;

-- name: EndSwitchedOffGitLabReviewNotes :exec
-- After repositories change: a verdict waiting while the switch goes off is not posted when it is on again.
UPDATE gitlab_review_notes
SET done_at = @now, outcome = 'switched_off'
WHERE done_at IS NULL
  AND coalesce((SELECT min(r.gitlab_review_comments) FROM repos r
                WHERE r.host = gitlab_review_notes.repo_host
                  AND r.path = gitlab_review_notes.repo COLLATE NOCASE), 0) = 0;
