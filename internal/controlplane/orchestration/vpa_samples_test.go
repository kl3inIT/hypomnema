package orchestration

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: issue #2921. A worker is killed for memory after a pass read the VPA samples and before it took the
// writer, and its retry is placed in that pass: the retry is sized from the kill, as when the samples were read in the
// transaction.
func TestAnOOMKillSettledBeforeThePassTakesTheWriterSizesItsRetry(t *testing.T) {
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
	writer, _ := w.observedPools(sqlitetest.OnBegin(func() {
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
	kill = true

	sizes := map[string]int64{}
	for _, id := range w.schedule().Created {
		row, err := store.New(w.db).GetDispatch(ctx, id)
		require.NoError(t, err)
		sizes[row.TaskID] = row.MemoryBytes
	}

	require.False(t, kill, "the kill was settled")
	// max(used*1.2, used+100 MiB) with used the peak, then VPA's safety margin.
	assert.Equal(t, int64(math.Ceil(float64(peak)*VPAOOMBumpUpRatio*(1+VPASafetyMarginFraction))), sizes[killed.ID])
	assert.NotContains(t, writer.take(), "ListRecentDispatchResourceSamples",
		"the samples changed: reloaded on the read pool outside the writer")
}

// Scenario: issue #2921. What a pass reads in its transaction when nothing changed is one row by its key.
func TestTheResourceSampleVersionIsOneRow(t *testing.T) {
	t.Parallel()

	db := openMigrated(t)
	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).GetResourceSampleVersion(t.Context())
	require.NoError(t, err)

	assert.Equal(t, "SEARCH resource_sample_version USING INTEGER PRIMARY KEY (rowid=?)",
		queryPlan(t.Context(), t, db, recorder.query, recorder.args...))
}

// Scenario: issue #2921. Every change to what the VPA samples are read from moves their version, whoever writes it,
// and nothing else that happens all the time does.
func TestTheResourceSampleVersionMovesWithEveryInput(t *testing.T) {
	t.Parallel()

	a := newAnsweredRows(t)
	settled, other := a.dispatch("m", 1), a.dispatch("m", 2)
	a.exec(`UPDATE dispatches SET profile_version_id = (SELECT min(id) FROM profile_versions) WHERE id = ?`, settled)
	a.exec(`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		VALUES ('run2', 'o', 'open', 'owner', 1, 1)`)

	version := func() int64 {
		v, err := store.New(a.db).GetResourceSampleVersion(t.Context())
		require.NoError(t, err)

		return v
	}
	moves := func(want bool, query string, args ...any) {
		t.Helper()

		before := version()
		a.exec(query, args...)
		assert.Equal(t, want, version() != before, query)
	}

	for _, set := range []string{
		"started_at = 5", "settled_at = 6", "waited_ms = 7", "memory_bytes = 8", "memory_peak_bytes = 9",
		"cpu_usec = 10", `result = '{"exit":{"reason":"oom_killed"}}'`, "memory_max_bytes = 11", "declined_low_disk = 1",
		"node_id = 'elsewhere'", "profile_version_id = NULL",
	} {
		moves(true, "UPDATE dispatches SET "+set+" WHERE id = ?", settled)
	}
	a.exec("UPDATE dispatches SET node_id = 'nod' WHERE id = ?", settled)

	moves(true, "UPDATE tasks SET profile = 'q' WHERE id = ?", settled)
	moves(true, "UPDATE tasks SET push_repo = 'o/r' WHERE id = ?", settled)
	moves(true, "UPDATE tasks SET run_id = 'run2' WHERE id = ?", settled)
	moves(true, "UPDATE runs SET repo_host = 'github.com' WHERE id = 'run2'")
	moves(true, "UPDATE runs SET repo = 'o/r' WHERE id = 'run2'")
	moves(true, `UPDATE profile_versions SET profile = (SELECT max(name) FROM profiles), version = 999
		WHERE id = (SELECT min(id) FROM profile_versions)`)
	moves(true, "UPDATE nodes SET memory_bytes = 12 WHERE id = 'nod'")
	moves(true, "UPDATE nodes SET reserved_memory_bytes = 13 WHERE id = 'nod'")

	moves(true, "INSERT INTO nodes (id, name, status, created_at, updated_at) VALUES ('n2', 'n2', 'active', 1, 1)")
	moves(true, "DELETE FROM nodes WHERE id = 'n2'")

	// The task of a settled Dispatch, moved to another.
	spare := a.dispatch("m", 3)
	a.exec("DELETE FROM dispatches WHERE id = ?", spare)
	moves(true, "UPDATE dispatches SET task_id = ? WHERE id = ?", spare, settled)
	moves(true, "DELETE FROM dispatches WHERE id = ?", other)

	moves(false, "UPDATE nodes SET last_seen_at = 14, memory_bytes = 12 WHERE id = 'nod'")
	moves(false, "UPDATE dispatches SET updated_at = 15, activity = 'x', settled_at = settled_at WHERE id = ?", settled)
	a.exec("UPDATE dispatches SET settled_at = NULL WHERE id = ?", settled)
	moves(false, "UPDATE dispatches SET cpu_usec = 16, started_at = 17 WHERE id = ?", settled)
}
