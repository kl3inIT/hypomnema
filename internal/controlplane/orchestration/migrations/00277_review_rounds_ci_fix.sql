-- The step the control plane takes on a pull request with auto-merge off that conflicts or failed a required check
-- (issue #2370): a Task continuing its author, once per head, kept beside the steps after a verdict.

-- +goose Up
CREATE TABLE review_rounds_new (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    action       TEXT    NOT NULL CHECK (action IN ('fix_round', 'auto_merge', 'ci_fix')),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    at           INTEGER NOT NULL,
    PRIMARY KEY (pull_request, head, action)
) STRICT;

INSERT INTO review_rounds_new (pull_request, head, action, task_id, at)
SELECT pull_request, head, action, task_id, at FROM review_rounds;

DROP TABLE review_rounds;
ALTER TABLE review_rounds_new RENAME TO review_rounds;

-- +goose Down
CREATE TABLE review_rounds_old (
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    head         TEXT    NOT NULL CHECK (length(head) = 40),
    action       TEXT    NOT NULL CHECK (action IN ('fix_round', 'auto_merge')),
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    at           INTEGER NOT NULL,
    PRIMARY KEY (pull_request, head, action)
) STRICT;

INSERT INTO review_rounds_old (pull_request, head, action, task_id, at)
SELECT pull_request, head, action, task_id, at FROM review_rounds WHERE action <> 'ci_fix';

DROP TABLE review_rounds;
ALTER TABLE review_rounds_old RENAME TO review_rounds;
