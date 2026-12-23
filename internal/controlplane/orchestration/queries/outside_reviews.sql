-- name: SwitchedOnReviewRepos :many
-- The registered repositories whose switch is on under every name, as GitLabReviewCommentsOfRepo reads it.
SELECT host, CAST(min(path) AS TEXT) AS path FROM repos
GROUP BY host, path COLLATE NOCASE
HAVING min(gitlab_review_comments) = 1
ORDER BY 1, 2;

-- name: ListOutsideReviewRepos :many
SELECT * FROM outside_review_repos ORDER BY host, path;

-- name: OutsideReviewRepoActive :one
-- Whether the activation a pass started with is still the one there is.
SELECT count(*) FROM outside_review_repos WHERE host = @host AND path = @path AND activated_at = @activated_at;

-- name: InsertOutsideReviewRepo :exec
INSERT INTO outside_review_repos (host, path, activated_at) VALUES (@host, @path, @now);

-- name: DeleteOutsideReviewRepo :exec
-- Its merge requests go with it.
DELETE FROM outside_review_repos WHERE host = @host AND path = @path;

-- name: UpdateOutsideReviewRepo :exec
UPDATE outside_review_repos SET boundary = @boundary, listed_at = @listed_at, error = @error, error_at = @error_at
WHERE host = @host AND path = @path;

-- name: BaseOfRepo :one
-- The base branch a repository registered at this host and path names; several names may register one repository.
SELECT base FROM repos
WHERE host = @host AND path = @path COLLATE NOCASE AND base IS NOT NULL ORDER BY name LIMIT 1;

-- name: OpenOutsideRequests :many
SELECT * FROM outside_requests WHERE host = @host AND path = @path AND ended_at IS NULL;

-- name: OutsideRequestsOfRepo :many
SELECT * FROM outside_requests WHERE host = @host AND path = @path AND task_id IS NOT NULL;

-- name: OutsideRequestsOffBase :many
-- Those that wait for a review or have one, into another branch than the base.
SELECT pull_request FROM outside_requests
WHERE host = @host AND path = @path AND target <> @base AND (due_at IS NOT NULL OR task_id IS NOT NULL)
ORDER BY pull_request;

-- name: OutsideRequestOf :one
SELECT * FROM outside_requests WHERE pull_request = @pull_request;

-- name: OutsideRequestOfTask :one
SELECT * FROM outside_requests WHERE task_id = @task_id;

-- name: InsertOutsideRequest :exec
INSERT INTO outside_requests (pull_request, host, path, head, draft, target, found_at, due_at)
VALUES (@pull_request, @host, @path, @head, @draft, @target, @now, @due_at);

-- name: ChangeOutsideRequest :exec
-- The merge request as it is listed now.
UPDATE outside_requests
SET head = @head, draft = @draft, target = @target, ended_at = NULL, due_at = @due_at, task_id = @task_id
WHERE pull_request = @pull_request;

-- name: EndOutsideRequest :exec
UPDATE outside_requests SET ended_at = @now, due_at = @due_at, task_id = NULL WHERE pull_request = @pull_request;

-- name: ReleaseOutsideRequest :exec
-- Nothing to start and no review assigned, until its next change.
UPDATE outside_requests SET due_at = NULL, task_id = NULL WHERE pull_request = @pull_request;

-- name: AssignOutsideReview :exec
UPDATE outside_requests SET due_at = NULL, task_id = @task_id WHERE pull_request = @pull_request;

-- name: CountOutsideReviewDone :exec
UPDATE outside_requests SET reviews = reviews + 1 WHERE task_id = @task_id;

-- name: DueOutsideRequests :many
-- The merge requests whose quiet time has ended, on repositories with a complete listing, the oldest due first.
SELECT o.* FROM outside_requests o
JOIN outside_review_repos r ON r.host = o.host AND r.path = o.path
WHERE o.due_at IS NOT NULL AND o.due_at <= @now AND o.ended_at IS NULL AND r.listed_at IS NOT NULL
ORDER BY o.due_at, o.found_at, o.pull_request;

-- name: LiveOutsideReviews :many
-- The reviews of merge requests no worker made that have not ended.
SELECT t.* FROM runs r CROSS JOIN tasks t ON t.run_id = r.id
WHERE r.status = 'open' AND r.created_by = 'gitlab' AND t.status NOT IN ('succeeded', 'failed', 'canceled')
ORDER BY t.created_at, t.id;

-- name: OutsideReviewsStartedSince :one
SELECT count(*) FROM runs
WHERE created_at > @since AND created_by = 'gitlab' AND repo_host = @host AND repo = @path COLLATE NOCASE;

-- name: IsOutsideReviewTask :one
SELECT count(*) FROM tasks t JOIN runs r ON r.id = t.run_id WHERE t.id = @task_id AND r.created_by = 'gitlab';

-- name: VerdictsOfTask :one
SELECT count(*) FROM review_verdicts WHERE task_id = @task_id;

-- name: WorkerTasksOfRequest :many
-- The Tasks a merge request was found for, that are no reviewer's, whatever became of their Runs.
SELECT DISTINCT t.* FROM pull_request_lookups l
JOIN dispatches d ON d.id = l.dispatch_id
JOIN tasks t ON t.id = d.task_id
WHERE l.url = @url COLLATE NOCASE AND l.url <> ''
  AND t.profile <> 'reviewer' AND substr(t.profile, 1, 9) <> 'reviewer-';

-- name: WorkersThatMayPublish :one
-- The workers of a repository, no reviewer's, that started before a time and whose process may still run.
SELECT count(*) FROM dispatches d
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE d.status IN ('running', 'stopping', 'unknown', 'stop_unknown') AND d.started_at < @before
  AND r.repo_host = @host AND r.repo = @path COLLATE NOCASE
  AND t.profile <> 'reviewer' AND substr(t.profile, 1, 9) <> 'reviewer-';

-- name: SucceededWorkerTasksOfRepo :many
-- The succeeded Tasks of a repository's open Runs, no reviewer's: those whose branch is still looked up.
SELECT t.* FROM runs r CROSS JOIN tasks t ON t.run_id = r.id
WHERE r.status = 'open' AND r.repo_host = @host AND r.repo = @path COLLATE NOCASE AND t.status = 'succeeded'
  AND t.profile <> 'reviewer' AND substr(t.profile, 1, 9) <> 'reviewer-'
ORDER BY t.created_at, t.id;

-- name: CountOutsideRequests :one
-- What a repository's open merge requests wait for: their quiet time, or a free place; and those that had their last
-- automatic review.
SELECT CAST(coalesce(sum(due_at > @now), 0) AS INTEGER) AS waiting_quiet,
       CAST(coalesce(sum(due_at <= @now), 0) AS INTEGER) AS waiting_capacity,
       CAST(coalesce(sum(reviews >= @most), 0) AS INTEGER) AS stopped
FROM outside_requests WHERE host = @host AND path = @path AND ended_at IS NULL;

-- name: LatestOutsideReviewNote :one
SELECT n.* FROM gitlab_review_notes n
JOIN tasks t ON t.id = n.task_id
JOIN runs r ON r.id = t.run_id
WHERE n.repo_host = @host AND n.repo = @path COLLATE NOCASE AND r.created_by = 'gitlab'
ORDER BY n.queued_at DESC, n.pull_request LIMIT 1;
