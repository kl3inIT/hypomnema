package orchestration

import (
	"bytes"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: issue #2972. PendingFollowUpOfTask used to check NOT EXISTS against dispatches via dispatches_status
// (status='succeeded'), scanning every succeeded Dispatch in the database inside Schedule's write transaction.
// Filtering by d.task_id with unary + on d.status keeps it on dispatches_task_created.
func TestPendingFollowUpOfTaskUsesTaskIndex(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	rec := &queryRecorder{DB: db}
	_, _ = store.New(rec).PendingFollowUpOfTask(ctx, "tsk_1")

	plan := queryPlan(ctx, t, db, rec.query, rec.args...)
	assert.Contains(t, plan, "SEARCH d USING INDEX dispatches_task_created", plan)
	assert.NotContains(t, plan, "dispatches_status", plan)

	// Verify returned rows: newest follow-up without a succeeded dispatch for the task.
	_, err := db.ExecContext(ctx, `
		INSERT INTO nodes (id, name, status, created_at, updated_at) VALUES ('nod_1', 'n1', 'active', 1, 1);
		INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
			VALUES ('run_1', 'o', 'open', 'owner', 1, 1);
		INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
			VALUES ('tsk_1', 'run_1', 1, 'implementer', 's', 'ready', 1, 1),
			       ('tsk_2', 'run_1', 2, 'implementer', 's', 'ready', 1, 1);
		INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, close_reason,
			created_at, updated_at)
			VALUES ('cnv_1', 'tsk_1', 'nod_1', '/w', 'claude', 'gateway', 'closed', 'interrupted', 1, 1);
		INSERT INTO task_follow_ups (id, task_id, note, asked_by, created_at)
			VALUES ('fup_done', 'tsk_1', 'done', 'owner', 10),
			       ('fup_retry', 'tsk_1', 'retry', 'owner', 20),
			       ('fup_other', 'tsk_2', 'other', 'owner', 30);
		INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, epoch, follow_up_id,
			created_at, updated_at, settled_at)
			VALUES ('dsp_1', 'tsk_1', 'cnv_1', 'nod_1', 'succeeded', NULL, 1, 'fup_done', 11, 12, 12),
			       ('dsp_2', 'tsk_1', 'cnv_1', 'nod_1', 'failed', 'worker_error', 1, 'fup_retry', 21, 22, 22);
	`)
	require.NoError(t, err)

	got, err := store.New(db).PendingFollowUpOfTask(ctx, "tsk_1")
	require.NoError(t, err)
	assert.Equal(t, "fup_retry", got.ID)

	// Mark fup_retry succeeded: now tsk_1 has no pending follow-up.
	_, err = db.ExecContext(ctx, `UPDATE dispatches SET status = 'succeeded', failure_class = NULL WHERE id = 'dsp_2'`)
	require.NoError(t, err)
	_, err = store.New(db).PendingFollowUpOfTask(ctx, "tsk_1")
	assert.Error(t, err)
}

// Scenario: issue #2972. When resource_sample_version moves between readVPASamples and Schedule's write transaction,
// Schedule releases the writer, re-reads ListRecentDispatchResourceSamples on the read pool, and still sizes the
// placed Dispatch from the fresh OOM kill.
func TestScheduleReloadsStaleVPASamplesOutsideTheWriter(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newScoreWorld(t)
	n := w.sized("node_vpa", 16, 32*gib)

	ready := func(repo string) Task {
		run, err := w.s.CreateRun(ctx, NewRun{Objective: repo, Repo: repo, CreatedBy: "owner"})
		require.NoError(t, err)
		tasks, err := w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "t", Profile: "implementer", Spec: "work"}})
		require.NoError(t, err)

		return tasks[0]
	}

	killed := ready("org/oom")
	created := w.schedule().Created
	require.Len(t, created, 1)
	call := w.begin(created[0])
	ready("org/other")

	peak, usec := 3*gib, int64(10_000_000)
	call.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &usec}
	direct, kill := w.s, false
	writer, reader := w.observedPools(sqlitetest.OnBegin(func() {
		if !kill {
			return
		}
		kill = false

		passing := w.s
		w.s = direct
		defer func() { w.s = passing }()

		w.advance(10 * time.Second)
		require.NoError(t, w.finish(call, Outcome{
			Class:  FailureWorkerError,
			Result: Result{Summary: "killed", Exit: Exit{Kind: "signal", Signal: "SIGKILL", Reason: "oom_killed"}},
		}))
		w.advance(time.Hour)
		w.alive(n)
	}))
	w.alive(n)
	writer.take()
	reader.take()
	kill = true

	sizes := map[string]int64{}
	for _, id := range w.schedule().Created {
		row, err := store.New(w.db).GetDispatch(ctx, id)
		require.NoError(t, err)
		sizes[row.TaskID] = row.MemoryBytes
	}

	require.False(t, kill, "the kill was settled")
	// max(used*1.2, used+100 MiB) with used the peak, then VPA's safety margin (issue #2921).
	assert.Equal(t, int64(math.Ceil(float64(peak)*VPAOOMBumpUpRatio*(1+VPASafetyMarginFraction))), sizes[killed.ID])
	assert.NotContains(t, writer.take(), "ListRecentDispatchResourceSamples",
		"VPA samples must be reloaded on the read pool, not inside the writer")
	var readerVPA int
	for _, name := range reader.take() {
		if name == "ListRecentDispatchResourceSamples" {
			readerVPA++
		}
	}
	assert.Equal(t, 2, readerVPA, "read once before the move and once after rolling back")
}

// Scenario: issue #2972. While a model sits in gateway_model_cooling and no account was freed after the wait was
// observed, Schedule does not run ListAnsweredGatewayModels.
func TestScheduleSkipsAnsweredGatewayModelsWhenNoCoolingWaitIsStale(t *testing.T) {
	t.Parallel()

	const claude = "claude-subscription/claude-opus-5-5"
	w := roleWorld(t)
	// Start an active unanswered Dispatch on a non-cooling model (claude).
	w.tasks(NewTask{Ref: "running", Runtime: "claude", Model: claude, Spec: "running"})
	running := w.next()
	require.Equal(t, claude, running.Model)

	// Another model (codex) sits in gateway_model_cooling with no account freed after it was observed.
	w.gatewayCooling("/v1/responses", codexModel, t0.Add(2*time.Hour))
	w.tasks(NewTask{Ref: "next", Runtime: "claude", Model: claude, Spec: "next"})
	writer, _ := w.observedPools()
	writer.take()

	require.Len(t, w.schedule().Created, 1)
	assert.NotContains(t, writer.take(), "ListAnsweredGatewayModels")
}

// Scenario: issue #2972 is followed on production by the operation of each sqlite.slow_write line. A pass and a
// CreateDispatch are named by themselves, not by the helper they share.
func TestAPassAndACreateDispatchNameTheirSlowWrites(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(specs(1)...)
	var out bytes.Buffer
	sqlite.ReportSlowWrites(w.db, slog.New(slog.NewJSONHandler(&out, nil)), 0)

	require.Len(t, w.schedule().Created, 1)
	assert.Contains(t, out.String(), `"operation":"controlplane/orchestration.(*Service).Schedule"`)

	require.NoError(t, w.finish(w.begin(w.dispatchFor(tasks[0].ID)), success("done")))
	next := w.tasks(NewTask{Ref: "next", Profile: "implementer", Spec: "next"})[0]
	w.alive(w.node)
	out.Reset()
	_, err := w.s.CreateDispatch(t.Context(), next.ID, w.spec())
	require.NoError(t, err)
	assert.Contains(t, out.String(), `"operation":"controlplane/orchestration.(*Service).CreateDispatch"`)
}
