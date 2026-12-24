package orchestration

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2921. The pull request follower reads, about each minute, the pull requests of open Runs and their
// succeeded Tasks. The lookups and every Dispatch, Task and Run behind them were read, though only open Runs count.
// The results are held to what whole-table reads say, and the plans to starting from the open Runs.

// seedPullRequestLookups adds to seedReadsWorld repositories on most Runs, lookups with several URLs a Dispatch,
// respelled between Dispatches, and the Runs' words about them.
func seedPullRequestLookups(ctx context.Context, t *testing.T, db *sql.DB, seed uint64) {
	t.Helper()

	rng := rand.New(rand.NewPCG(seed, 2921)) //nolint:gosec // made-up data from a fixed seed, so that a failure repeats
	exec := func(query string, args ...any) {
		t.Helper()

		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err, query)
	}

	exec(`UPDATE runs SET repo = CASE WHEN rowid % 7 = 0 THEN NULL WHEN rowid % 11 = 0 THEN '' ELSE 'o/r' END,
		repo_host = CASE WHEN rowid % 13 = 0 THEN NULL ELSE 'github.com' END`)

	urls := []string{""}
	for n := range 12 {
		url := fmt.Sprintf("/r/pull/%d", n)
		urls = append(urls, "https://github.com/o"+url, "https://github.com/O"+strings.ToUpper(url[:2])+url[2:])
	}

	for i, row := range readsRows(ctx, t, db, `SELECT d.id, d.task_id, t.run_id FROM dispatches d
		JOIN tasks t ON t.id = d.task_id ORDER BY d.id`) {
		for _, u := range rng.Perm(len(urls))[:rng.IntN(4)] {
			var nextRead, unreadable any
			if rng.IntN(2) == 0 {
				nextRead = []int64{0, 10, 100, 200}[rng.IntN(4)]
			}

			if rng.IntN(8) == 0 {
				unreadable = int64(1)
			}

			exec(`INSERT INTO pull_request_lookups (dispatch_id, url, since, next_read_at, unreadable_at, state_changes)
				VALUES (?, ?, ?, ?, ?, ?)`, row["id"], urls[u], rng.IntN(3), nextRead, unreadable, rng.IntN(5))

			if rng.IntN(5) == 0 {
				exec(`INSERT INTO events (kind, run_id, task_id, dispatch_id, payload, created_at)
					VALUES ('escalation', ?, ?, ?, json_object('kind', 'pull_request', 'state', ?, 'pull_request', ?), ?)`,
					row["run_id"], row["task_id"], row["id"], []string{"merged", "closed", "reopened"}[rng.IntN(3)],
					strings.ToUpper(urls[u]), i)
			}
		}
	}
}

func TestOpenRunPullRequestReads(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	seedReadsWorld(ctx, t, db, 1, 60, false)
	seedPullRequestLookups(ctx, t, db, 1)

	q := store.New(db)

	byID := func(query string) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, row := range readsRows(ctx, t, db, query) {
			out[readsText(row["id"])] = row
		}

		return out
	}
	runs := byID(`SELECT id, status, repo, repo_host FROM runs`)
	tasks := byID(`SELECT id, run_id, status, position, profile, push_branch FROM tasks`)
	dispatches := byID(`SELECT id, task_id, created_at FROM dispatches`)
	lookups := readsRows(ctx, t, db, `SELECT dispatch_id, url, since, next_read_at, unreadable_at, state_changes
		FROM pull_request_lookups`)

	// The last word of each Run about each pull request.
	said := map[string]string{}
	for _, e := range readsRows(ctx, t, db, `SELECT run_id, lower(json_extract(payload, '$.pull_request')) AS url,
		json_extract(payload, '$.state') AS state FROM events WHERE kind = 'escalation' ORDER BY seq`) {
		said[readsText(e["run_id"])+"\x00"+readsText(e["url"])] = readsText(e["state"])
	}

	t.Run("ListEndedTaskPullRequests", func(t *testing.T) {
		t.Parallel()

		var want []store.ListEndedTaskPullRequestsRow

		for _, l := range lookups {
			d := dispatches[readsText(l["dispatch_id"])]
			task := tasks[readsText(d["task_id"])]
			run := runs[readsText(task["run_id"])]
			status := readsText(task["status"])

			if readsText(run["status"]) != "open" || readsText(l["url"]) == "" || status != "failed" && status != "canceled" {
				continue
			}

			want = append(want, store.ListEndedTaskPullRequestsRow{
				DispatchID: readsText(d["id"]), Url: readsText(l["url"]), TaskID: readsText(task["id"]),
				RunID: readsText(run["id"]), RepoHost: readsNull(run["repo_host"]), Repo: readsNull(run["repo"]),
			})
		}

		slices.SortFunc(want, func(a, b store.ListEndedTaskPullRequestsRow) int {
			return cmp.Or(strings.Compare(a.DispatchID, b.DispatchID), strings.Compare(a.Url, b.Url))
		})
		require.NotEmpty(t, want)

		got, err := q.ListEndedTaskPullRequests(ctx)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("ListUnsettledPullRequestLookups", func(t *testing.T) {
		t.Parallel()

		for _, now := range []int64{0, 100, math.MaxInt64} {
			type due struct {
				next, since int64
				row         store.ListUnsettledPullRequestLookupsRow
			}

			var expected []due

			for _, l := range lookups {
				d := dispatches[readsText(l["dispatch_id"])]
				task := tasks[readsText(d["task_id"])]
				run := runs[readsText(task["run_id"])]
				url := readsText(l["url"])
				last := said[readsText(run["id"])+"\x00"+strings.ToLower(url)]
				var next int64
				if l["next_read_at"] != nil {
					next = readsInt(l["next_read_at"])
				}

				if readsText(run["status"]) != "open" || url == "" || l["unreadable_at"] != nil || next > now {
					continue
				}

				if readsNull(run["repo"]).String == "" || readsNull(run["repo_host"]).String == "" ||
					last == "merged" || last == "closed" {
					continue
				}

				expected = append(expected, due{next, readsInt(l["since"]), store.ListUnsettledPullRequestLookupsRow{
					DispatchID: readsText(d["id"]), Url: url, TaskID: readsText(task["id"]),
					DispatchCreatedAt: readsInt(d["created_at"]), RunID: readsText(run["id"]),
					RepoHost: readsNull(run["repo_host"]), Repo: readsNull(run["repo"]),
				}})
			}

			slices.SortFunc(expected, func(a, b due) int {
				return cmp.Or(cmp.Compare(a.next, b.next), cmp.Compare(a.since, b.since),
					strings.Compare(a.row.DispatchID, b.row.DispatchID), compareURL(a.row.Url, b.row.Url))
			})
			require.NotEmpty(t, expected, "now %d", now)

			want := make([]store.ListUnsettledPullRequestLookupsRow, len(expected))
			for i, e := range expected {
				want[i] = e.row
			}

			got, err := q.ListUnsettledPullRequestLookups(ctx, now)
			require.NoError(t, err)
			assert.Equal(t, want, got, "now %d", now)
		}
	})

	t.Run("PullRequestStateChanges", func(t *testing.T) {
		t.Parallel()

		asked := []string{"https://github.com/o/r/pull/99", "https://GitHub.com/o/R/pull/1"}
		for _, l := range lookups {
			if u := readsText(l["url"]); u != "" {
				asked = append(asked, u)
			}
		}

		for _, url := range asked {
			var want int64

			for _, l := range lookups {
				if strings.EqualFold(readsText(l["url"]), url) {
					want = max(want, readsInt(l["state_changes"]))
				}
			}

			got, err := q.PullRequestStateChanges(ctx, url)
			require.NoError(t, err)
			assert.Equal(t, want, got, url)
		}
	})

	t.Run("SucceededTasksOfOpenRuns", func(t *testing.T) {
		t.Parallel()

		var want []map[string]any

		for _, task := range tasks {
			if readsText(task["status"]) == "succeeded" && readsText(runs[readsText(task["run_id"])]["status"]) == "open" {
				want = append(want, task)
			}
		}

		slices.SortFunc(want, func(a, b map[string]any) int {
			return cmp.Or(strings.Compare(readsText(a["run_id"]), readsText(b["run_id"])),
				cmp.Compare(readsInt(a["position"]), readsInt(b["position"])))
		})
		require.NotEmpty(t, want)

		got, err := q.SucceededTasksOfOpenRuns(ctx)
		require.NoError(t, err)
		require.Len(t, got, len(want))

		for i, task := range got {
			assert.Equal(t, [3]string{readsText(want[i]["id"]), readsText(want[i]["run_id"]), readsText(want[i]["profile"])},
				[3]string{task.ID, task.RunID, task.Profile})
			assert.Equal(t, readsNull(want[i]["push_branch"]), task.PushBranch)
		}
	})
}

// compareURL orders two URLs of one Dispatch: without case first, as pull_request_lookups_url holds them.
func compareURL(a, b string) int {
	return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
}

func readsNull(v any) sql.NullString {
	if v == nil {
		return sql.NullString{}
	}

	return sql.NullString{String: readsText(v), Valid: true}
}

func TestOpenRunPullRequestReadPlans(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	for name, run := range map[string]func(q *store.Queries) error{
		"ListEndedTaskPullRequests": func(q *store.Queries) error {
			_, err := q.ListEndedTaskPullRequests(ctx)

			return err
		},
		"ListUnsettledPullRequestLookups": func(q *store.Queries) error {
			_, err := q.ListUnsettledPullRequestLookups(ctx, 1)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := &queryRecorder{DB: db}
			require.NoError(t, run(store.New(rec)))

			plan := queryPlan(ctx, t, db, rec.query, rec.args...)
			// Run, its Tasks, their Dispatches, their lookups: nothing of a Run that is not open is read.
			assert.Regexp(t, `(?s)SCAN r[ \n].*SEARCH t USING INDEX tasks_run_status \(run_id=\?.*`+
				`SEARCH d USING INDEX dispatches_task_created \(task_id=\?.*SEARCH l USING PRIMARY KEY \(dispatch_id=\?`, plan)
		})
	}

	t.Run("PullRequestStateChanges", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).PullRequestStateChanges(ctx, "https://github.com/o/r/pull/1")
		require.NoError(t, err)

		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		assert.Contains(t, plan, "SEARCH pull_request_lookups USING INDEX pull_request_lookups_url (url=?)", plan)
	})

	t.Run("SucceededTasksOfOpenRuns reads no spec or result", func(t *testing.T) {
		t.Parallel()

		rec := &queryRecorder{DB: db}
		_, err := store.New(rec).SucceededTasksOfOpenRuns(ctx)
		require.NoError(t, err)

		rows, err := db.QueryContext(ctx, rec.query)
		require.NoError(t, err)

		defer func() { _ = rows.Close() }()

		columns, err := rows.Columns()
		require.NoError(t, err)
		assert.Equal(t, []string{"id", "run_id", "profile", "push_branch"}, columns)
		require.NoError(t, rows.Err())
	})
}
