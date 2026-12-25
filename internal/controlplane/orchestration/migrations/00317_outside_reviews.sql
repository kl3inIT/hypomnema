-- Automatic review of the merge requests no worker made (issue #2930): what the control plane has seen of them on each
-- GitLab repository whose switch (repos.gitlab_review_comments) is on.

-- +goose Up
-- One row per time the switch is on: written in the transaction that turns it on, deleted in the one that turns it off.
CREATE TABLE outside_review_repos (
    host         TEXT    NOT NULL,
    path         TEXT    NOT NULL COLLATE NOCASE,
    activated_at INTEGER NOT NULL,
    -- The start of the activation in GitLab's time (RFC 3339), NULL until a listing gave a usable Date. A merge request
    -- created before it is baseline: only its next change is reviewed.
    boundary     TEXT,
    -- The first complete listing after boundary was set; NULL while initializing, when nothing starts. Later listings do
    -- not touch it: a pass that finds nothing new writes nothing (issue #2921).
    listed_at    INTEGER,
    -- Why the last listing failed, '' when it did not.
    error        TEXT    NOT NULL DEFAULT '',
    error_at     INTEGER,
    PRIMARY KEY (host, path)
) STRICT;

-- A merge request seen while the switch is on, as it was last seen.
CREATE TABLE outside_requests (
    pull_request TEXT    NOT NULL COLLATE NOCASE PRIMARY KEY,
    host         TEXT    NOT NULL,
    path         TEXT    NOT NULL COLLATE NOCASE,
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    draft        INTEGER NOT NULL CHECK (draft IN (0, 1)),
    target       TEXT    NOT NULL,
    found_at     INTEGER NOT NULL,
    -- Read as merged, closed or gone; cleared when it is listed again.
    ended_at     INTEGER,
    -- When its quiet time ends; NULL when there is nothing to start.
    due_at       INTEGER,
    -- The review assigned to this head and target.
    task_id      TEXT REFERENCES tasks (id),
    -- Completed reviews, kept across close and reopen.
    reviews      INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (host, path) REFERENCES outside_review_repos (host, path) ON DELETE CASCADE
) STRICT;

CREATE INDEX outside_requests_due ON outside_requests (due_at) WHERE due_at IS NOT NULL;
CREATE INDEX outside_requests_open ON outside_requests (host, path) WHERE ended_at IS NULL;
CREATE UNIQUE INDEX outside_requests_task ON outside_requests (task_id) WHERE task_id IS NOT NULL;
CREATE INDEX pull_request_lookups_url ON pull_request_lookups (url COLLATE NOCASE) WHERE url <> '';

-- A repository whose switch is on already is on from now.
INSERT INTO outside_review_repos (host, path, activated_at)
SELECT r.host, min(r.path), CAST(unixepoch('subsec') * 1000 AS INTEGER)
FROM repos r
WHERE r.host = 'gitlab.com' OR EXISTS (SELECT 1 FROM git_hosts h WHERE h.host = r.host AND h.kind = 'gitlab')
GROUP BY r.host, r.path COLLATE NOCASE
HAVING min(r.gitlab_review_comments) = 1;

-- +goose Down
DROP INDEX pull_request_lookups_url;
DROP TABLE outside_requests;
DROP TABLE outside_review_repos;
