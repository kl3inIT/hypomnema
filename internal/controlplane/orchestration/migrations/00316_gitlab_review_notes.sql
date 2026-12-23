-- Review comments on GitLab merge requests (issue #2930): one switch per repository, off for existing and new ones,
-- apart from review_status. GitHub's comments do not read it.

-- +goose Up
ALTER TABLE repos ADD COLUMN gitlab_review_comments INTEGER NOT NULL DEFAULT 0
    CHECK (gitlab_review_comments IN (0, 1));

-- The verdicts whose summary note waits to be written on their merge request, or what became of it. A row is made
-- only while the switch is on, so an older verdict has none. It holds what the note needs that review_findings does
-- not keep, as a follow-up replaces its Task's result.
CREATE TABLE gitlab_review_notes (
    -- The canonical URL of the merge request.
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head_sha     TEXT    NOT NULL CHECK (length(head_sha) = 40),
    repo_host    TEXT    NOT NULL,
    repo         TEXT    NOT NULL COLLATE NOCASE,
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    verdict      TEXT    NOT NULL CHECK (verdict IN ('correct', 'incorrect', 'blocked')),
    -- What the review said when it listed no finding, '' otherwise.
    reason       TEXT    NOT NULL DEFAULT '',
    -- JSON arrays of texts: this verdict's findings that name no line, and those of the verdicts before it.
    unplaced         TEXT NOT NULL DEFAULT '[]',
    earlier_unplaced TEXT NOT NULL DEFAULT '[]',
    queued_at    INTEGER NOT NULL,
    done_at      INTEGER,
    outcome      TEXT CHECK (outcome IN ('posted', 'closed', 'moved', 'switched_off', 'unfollowed', 'refused',
                                         'expired')),
    -- The last failure, without what the host answered beyond its status.
    error        TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (pull_request, head_sha)
) STRICT;

CREATE INDEX gitlab_review_notes_waiting ON gitlab_review_notes (queued_at) WHERE done_at IS NULL;

-- +goose Down
DROP TABLE gitlab_review_notes;
ALTER TABLE repos DROP COLUMN gitlab_review_comments;
