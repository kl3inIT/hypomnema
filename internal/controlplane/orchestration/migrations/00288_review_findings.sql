-- +goose Up
-- The findings of a pull request's reviews, each with the id its line comment's hidden marker carries, and what a
-- later review said of it (issue #2503, row 2). Kept rather than replayed from the reviewer Tasks' results: a
-- follow-up that reviews the same head again replaces its Task's result, and the ids its first result's findings
-- were given must survive it (review round 1 of PR #2507). pr-agent keeps its finding state too, in what its earlier
-- review stored (pr_agent/algo/review_finding_state.py).
CREATE TABLE review_findings (
    -- The canonical URL of the pull or merge request.
    pull_request TEXT    NOT NULL COLLATE NOCASE CHECK (length(pull_request) > 0),
    id           TEXT    NOT NULL CHECK (length(id) > 0),
    -- The review that found it, and the head it covered.
    task_id      TEXT    NOT NULL REFERENCES tasks (id),
    head_sha     TEXT    NOT NULL,
    priority     TEXT    NOT NULL DEFAULT '',
    path         TEXT    NOT NULL,
    line         INTEGER NOT NULL,
    body         TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    state        TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'fixed', 'withdrawn')),
    -- The review that said fixed or withdrawn, the commit that fixed it and why it was withdrawn.
    closed_by    TEXT REFERENCES tasks (id),
    closed_head  TEXT    NOT NULL DEFAULT '',
    reason       TEXT    NOT NULL DEFAULT '',
    closed_at    INTEGER,
    PRIMARY KEY (pull_request, id)
) STRICT;

-- +goose Down
DROP TABLE review_findings;
