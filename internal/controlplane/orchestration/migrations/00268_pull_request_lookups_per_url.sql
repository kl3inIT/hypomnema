-- A Dispatch may have several pull requests (issue #2278): a Task can open one in each of two repositories and name
-- both in its report. pull_request_lookups keeps a row per Dispatch and pull request; url '' is the row of a branch
-- looked up with none found yet, removed once one is. SQLite cannot change a primary key in place, so the table is
-- rebuilt (no other table references it).

-- +goose Up
CREATE TABLE pull_request_lookups_new (
    dispatch_id     TEXT    NOT NULL REFERENCES dispatches (id),
    url             TEXT    NOT NULL DEFAULT '',
    since           INTEGER NOT NULL,
    state           TEXT    NOT NULL DEFAULT '',
    checks          TEXT    NOT NULL DEFAULT '',
    review_decision TEXT    NOT NULL DEFAULT '',
    read_at         INTEGER,
    next_read_at    INTEGER,
    read_tries      INTEGER NOT NULL DEFAULT 0,
    unreadable_at   INTEGER,
    state_changes   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (dispatch_id, url)
) STRICT, WITHOUT ROWID;

INSERT INTO pull_request_lookups_new (
    dispatch_id, url, since, state, checks, review_decision, read_at, next_read_at, read_tries, unreadable_at,
    state_changes
)
SELECT dispatch_id, url, since, state, checks, review_decision, read_at, next_read_at, read_tries, unreadable_at,
       state_changes
FROM pull_request_lookups;

DROP TABLE pull_request_lookups;
ALTER TABLE pull_request_lookups_new RENAME TO pull_request_lookups;

-- +goose Down
CREATE TABLE pull_request_lookups_old (
    dispatch_id     TEXT    NOT NULL PRIMARY KEY REFERENCES dispatches (id),
    url             TEXT    NOT NULL DEFAULT '',
    since           INTEGER NOT NULL,
    state           TEXT    NOT NULL DEFAULT '',
    checks          TEXT    NOT NULL DEFAULT '',
    review_decision TEXT    NOT NULL DEFAULT '',
    read_at         INTEGER,
    next_read_at    INTEGER,
    read_tries      INTEGER NOT NULL DEFAULT 0,
    unreadable_at   INTEGER,
    state_changes   INTEGER NOT NULL DEFAULT 0
) STRICT, WITHOUT ROWID;

-- One row a Dispatch: the pull request read last.
INSERT INTO pull_request_lookups_old (
    dispatch_id, url, since, state, checks, review_decision, read_at, next_read_at, read_tries, unreadable_at,
    state_changes
)
SELECT dispatch_id, url, since, state, checks, review_decision, read_at, next_read_at, read_tries, unreadable_at,
       state_changes
FROM (SELECT *, row_number() OVER (
          PARTITION BY dispatch_id ORDER BY url <> '' DESC, coalesce(read_at, 0) DESC, url) AS n
      FROM pull_request_lookups)
WHERE n = 1;

DROP TABLE pull_request_lookups;
ALTER TABLE pull_request_lookups_old RENAME TO pull_request_lookups;
