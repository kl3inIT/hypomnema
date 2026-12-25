package orchestration

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2972. Both queries run inside write transactions and read every Task, through the overflow pages
// of its spec and result, to look at its status. The plans must find the Tasks by an index that knows the status.

func taskScanExec(ctx context.Context, t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()

	_, err := db.ExecContext(ctx, query, args...)
	require.NoError(t, err, query)
}

func TestUnfinishedTaskPushingToDoesNotScanTheTasks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	run := func(id, status string, host, repo any) {
		taskScanExec(ctx, t, db, `INSERT INTO runs (id, objective, status, created_by, repo_host, repo, created_at,
			updated_at) VALUES (?, 'o', ?, 'owner', ?, ?, 1, 1)`, id, status, host, repo)
	}
	task := func(id, runID string, position int, status string, pushBranch, pushRepo any, createdAt int) {
		taskScanExec(ctx, t, db, `INSERT INTO tasks (id, run_id, position, profile, spec, status, push_branch, push_repo,
			created_at, updated_at) VALUES (?, ?, ?, 'p', 's', ?, ?, ?, ?, 1)`,
			id, runID, position, status, pushBranch, pushRepo, createdAt)
	}

	run("run_open", "open", "github.com", "o/r")
	run("run_done", "finished", "github.com", "o/r")
	run("run_bare", "open", nil, nil)

	task("tsk_named", "run_open", 1, "running", "shared", nil, 1)
	task("tsk_own", "run_open", 2, "pending", nil, nil, 1)
	task("tsk_fork", "run_open", 3, "ready", "forked", "fork/r", 1)
	task("tsk_blank", "run_open", 4, "pending", "blank", "", 1)
	task("tsk_finished_run", "run_done", 1, "ready", "left", nil, 1)
	task("tsk_late", "run_open", 5, "ready", "twice", nil, 3)
	task("tsk_early", "run_done", 2, "ready", "twice", nil, 2)
	task("tsk_bare", "run_bare", 1, "ready", "bare", "fork/r", 1)

	for i, status := range []string{"succeeded", "failed", "canceled"} {
		task("tsk_"+status, "run_open", 10+i, status, "ended", nil, 1)
	}

	for _, c := range []struct {
		name, except, host, repo, branch, want string
	}{
		{name: "push_branch set", host: "github.com", repo: "o/r", branch: "shared", want: "tsk_named"},
		{name: "host and repository in another case", host: "GitHub.com", repo: "O/R", branch: "shared", want: "tsk_named"},
		{name: "push_branch null", host: "github.com", repo: "o/r", branch: "hyp/tsk_own", want: "tsk_own"},
		{name: "push_branch set hides the own branch", host: "github.com", repo: "o/r", branch: "hyp/tsk_named"},
		{name: "push_repo set", host: "github.com", repo: "fork/r", branch: "forked", want: "tsk_fork"},
		{name: "push_repo set is not the run's", host: "github.com", repo: "o/r", branch: "forked"},
		{name: "push_repo empty", host: "github.com", repo: "o/r", branch: "blank", want: "tsk_blank"},
		{name: "a finished Run", host: "github.com", repo: "o/r", branch: "left", want: "tsk_finished_run"},
		{name: "the earliest", host: "github.com", repo: "o/r", branch: "twice", want: "tsk_early"},
		{name: "a Run with no repository", repo: "fork/r", branch: "bare", want: "tsk_bare"},
		{name: "excluded", except: "tsk_named", host: "github.com", repo: "o/r", branch: "shared"},
		{name: "ended", host: "github.com", repo: "o/r", branch: "ended"},
		{name: "another branch", host: "github.com", repo: "o/r", branch: "nobody"},
		{name: "another host", host: "gitlab.com", repo: "o/r", branch: "shared"},
	} {
		got, err := store.New(db).UnfinishedTaskPushingTo(ctx, store.UnfinishedTaskPushingToParams{
			Except: c.except, RepoHost: c.host, Repo: c.repo, Branch: c.branch,
		})
		if c.want == "" {
			require.ErrorIs(t, err, sql.ErrNoRows, c.name)

			continue
		}

		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, got, c.name)
	}

	rec := &queryRecorder{DB: db}
	_, _ = store.New(rec).UnfinishedTaskPushingTo(ctx, store.UnfinishedTaskPushingToParams{})
	plan := queryPlan(ctx, t, db, rec.query, rec.args...)
	assert.Contains(t, plan, "SEARCH t USING INDEX tasks_run_status (run_id=?)", plan)
	assert.NotContains(t, plan, "SCAN t", plan)
}

// assertReadyTasksOnly checks that a plan walks only the partial index of the ready Tasks: that good plan says SCAN.
func assertReadyTasksOnly(t *testing.T, plan string) {
	t.Helper()

	assert.Contains(t, plan, "t USING INDEX tasks_ready", plan)
	assert.Equal(t, strings.Count(plan, "SCAN t"), strings.Count(plan, "SCAN t USING INDEX tasks_ready"), plan)
}

func TestGatewayTaskReadsDoNotScanTheTasks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	const now, before = 1000, 900

	taskScanExec(ctx, t, db, `INSERT INTO nodes (id, name, status, created_at, updated_at)
		VALUES ('nod', 'nod', 'active', 1, 1)`)
	taskScanExec(ctx, t, db, `INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		VALUES ('run', 'o', 'open', 'owner', 1, 1)`)

	position := 0
	task := func(id, status string, notBefore any) {
		position++
		taskScanExec(ctx, t, db, `INSERT INTO tasks (id, run_id, position, profile, spec, status, not_before, created_at,
			updated_at) VALUES (?, 'run', ?, 'p', 's', ?, ?, 1, 1)`, id, position, status, notBefore)
	}
	dispatch := func(id, taskID, account, failure string, resetsAt any, settledAt, createdAt int) {
		taskScanExec(ctx, t, db, `INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status,
			close_reason, created_at, updated_at) VALUES (?, ?, 'nod', 'w', 'claude', ?, 'closed', 'interrupted', 1, 1)`,
			"cnv_"+id, taskID, account)
		taskScanExec(ctx, t, db, `INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, model,
			failure_class, resets_at, settled_at, created_at, updated_at)
			VALUES (?, ?, ?, 'nod', 'failed', 0, ?, ?, ?, ?, ?, 1)`,
			id, taskID, "cnv_"+id, "model_"+taskID, failure, resetsAt, settledAt, createdAt)
	}
	held := func(id, status string, notBefore, resetsAt any) {
		task(id, status, notBefore)
		dispatch("dsp_"+id, id, "gateway", "rate_limited", resetsAt, before-1, 1)
	}

	held("tsk_resets_after", "ready", nil, now+1)
	held("tsk_not_before_after", "ready", now+1, nil)
	held("tsk_resets_after_only", "ready", now-1, now+1)
	held("tsk_not_before_after_only", "ready", now+1, now-1)
	held("tsk_both_before", "ready", now-1, now-1)
	held("tsk_at_now", "ready", now, now)
	held("tsk_neither", "ready", nil, nil)
	held("tsk_pending", "pending", nil, now+1)

	task("tsk_settled_late", "ready", nil)
	dispatch("dsp_tsk_settled_late", "tsk_settled_late", "gateway", "rate_limited", now+1, before, 1)
	task("tsk_other_account", "ready", nil)
	dispatch("dsp_account", "tsk_other_account", "acc", "rate_limited", now+1, before-1, 1)
	task("tsk_other_failure", "ready", nil)
	dispatch("dsp_failure", "tsk_other_failure", "gateway", "worker_error", now+1, before-1, 1)
	held("tsk_ran_again", "ready", nil, now+1)
	dispatch("dsp_again", "tsk_ran_again", "gateway", "worker_error", nil, before-1, 2)
	task("tsk_never_ran", "ready", now+1)

	params := store.ListGatewayTasksHeldParams{
		AccountRef: "gateway", Before: sql.NullInt64{Int64: before, Valid: true},
		Now: sql.NullInt64{Int64: now, Valid: true},
	}
	rows, err := store.New(db).ListGatewayTasksHeld(ctx, params)
	require.NoError(t, err)

	var got []string
	for _, r := range rows {
		got = append(got, r.TaskID)
		assert.Equal(t, "model_"+r.TaskID, r.Model.String)
	}

	assert.Equal(t, []string{
		"tsk_not_before_after", "tsk_not_before_after_only", "tsk_resets_after", "tsk_resets_after_only",
	}, got)

	params.AccountRef = "nobody"
	rows, err = store.New(db).ListGatewayTasksHeld(ctx, params)
	require.NoError(t, err)
	assert.Empty(t, rows)

	rec := &queryRecorder{DB: db}
	_, err = store.New(rec).ListGatewayTasksHeld(ctx, params)
	require.NoError(t, err)

	assertReadyTasksOnly(t, queryPlan(ctx, t, db, rec.query, rec.args...))

	// The wait that EndUsageCooldown ends is the one that resets at the time given.
	waiting, err := store.New(rec).ListGatewayTasksWaitingUntil(ctx, store.ListGatewayTasksWaitingUntilParams{
		AccountRef: "gateway", ResetsAt: sql.NullInt64{Int64: now + 1, Valid: true},
	})
	require.NoError(t, err)

	got = nil
	for _, w := range waiting {
		got = append(got, w.TaskID)
		assert.Equal(t, "dsp_"+w.TaskID, w.DispatchID)
	}

	// Unlike a held Task's, the time the Dispatch settled does not count.
	assert.Equal(t, []string{"tsk_resets_after", "tsk_resets_after_only", "tsk_settled_late"}, got)

	assertReadyTasksOnly(t, queryPlan(ctx, t, db, rec.query, rec.args...))
}
