-- Per-repository switch for posting the review commit status (issue #2265): on by default for GitHub
-- (where hypomnema/review is required by branch protection, #1937), off by default for GitLab (where
-- commit statuses show as an external pipeline stage). Existing GitLab repositories become off.

-- +goose Up
ALTER TABLE repos ADD COLUMN review_status INTEGER NOT NULL DEFAULT 1 CHECK (review_status IN (0, 1));

UPDATE repos SET review_status = 0
WHERE host = 'gitlab.com'
   OR EXISTS (SELECT 1 FROM git_hosts WHERE git_hosts.host = repos.host AND git_hosts.kind = 'gitlab');

-- +goose Down
ALTER TABLE repos DROP COLUMN review_status;
