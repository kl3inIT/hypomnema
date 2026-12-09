package orchestration

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

const mib = int64(1) << 20

func vpaSampleRow(profile, repo string, startedAt, settledAt, waitedMs, reqMem, peakMem, cpuUsec int64, oom bool,
) store.ListRecentDispatchResourceSamplesRow {
	var oomInt int64
	if oom {
		oomInt = 1
	}
	return store.ListRecentDispatchResourceSamplesRow{
		Profile:         profile,
		Repo:            repo,
		StartedAt:       sql.NullInt64{Int64: startedAt, Valid: startedAt > 0},
		SettledAt:       sql.NullInt64{Int64: settledAt, Valid: settledAt > 0},
		WaitedMs:        waitedMs,
		MemoryBytes:     reqMem,
		MemoryPeakBytes: sql.NullInt64{Int64: peakMem, Valid: peakMem > 0},
		CpuUsec:         sql.NullInt64{Int64: cpuUsec, Valid: cpuUsec > 0},
		OomKilled:       oomInt,
	}
}

func TestVPARecommenderColdStartAndSingleSample(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	// 0 samples: VPA Percentile(0.9) is 0, floored at PodMinCPUMillicores (25m) / PodMinMemoryMb (250 MiB).
	empty := newVPARecommender(now, nil)
	assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes},
		empty.recommend("implementer", "kl3inIT/hypomnema", 0))

	// >= 1 finished Dispatch applies p90 * 1.15 immediately (no 1 CPU / 3 GiB fallback).
	// 10s wall time, 10s CPU time => 1000m; 1 GiB peak => ceil(1 GiB * 1.15).
	one := newVPARecommender(now, []store.ListRecentDispatchResourceSamplesRow{
		vpaSampleRow("implementer", "kl3inIT/hypomnema", now-10_000, now, 0, VPAMinMemoryBytes, 1*gib, 10_000_000, false),
	})
	assert.Equal(t, request{
		cpuMillis:   int64(math.Ceil(1000 * (1 + VPASafetyMarginFraction))),
		memoryBytes: int64(math.Ceil(float64(1*gib) * (1 + VPASafetyMarginFraction))),
	}, one.recommend("implementer", "kl3inIT/hypomnema", 0))
}

func TestVPARecommenderKnownSeriesP90TimesSafetyMargin(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	// 10 equal-weight samples (all at now): CPU 100m..1000m, memory 500Mi..5000Mi.
	// Exact p90 of 10 equal-weight samples is the 9th value: 900m CPU, 4500Mi memory.
	rows := make([]store.ListRecentDispatchResourceSamplesRow, 0, 10)
	for i := int64(1); i <= 10; i++ {
		cpuUsec := i * 100 * 10_000 // over 10_000ms => i*100 millicores
		rows = append(rows, vpaSampleRow("implementer", "org/app", now-10_000, now, 0, 512*mib, i*500*mib, cpuUsec, false))
	}

	rec := newVPARecommender(now, rows).recommend("implementer", "org/app", 0)
	assert.Equal(t, int64(math.Ceil(900*1.15)), rec.cpuMillis)
	assert.Equal(t, int64(math.Ceil(float64(4500*mib)*1.15)), rec.memoryBytes)
}

func TestVPARecommenderDecayAndWindow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()
	dayMs := (24 * time.Hour).Milliseconds()

	t.Run("samples older than 8 days are ignored", func(t *testing.T) {
		t.Parallel()

		old := now - 8*dayMs - 1
		rec := newVPARecommender(now, []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "org/app", old-10_000, old, 0, 512*mib, 4*gib, 40_000_000, false),
		}).recommend("implementer", "org/app", 0)
		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes}, rec)
	})

	t.Run("old spike decays with 24h half-life", func(t *testing.T) {
		t.Parallel()

		// Old 4 GiB spike 4 days ago has weight 2^-4 = 0.0625.
		// Recent 1 GiB sample at now has weight 1.0.
		// Total weight = 1.0625, threshold 0.9 * 1.0625 = 0.95625 <= 1.0 => p90 is 1 GiB!
		fourDaysAgo := now - 4*dayMs
		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "org/app", fourDaysAgo-10_000, fourDaysAgo, 0, 512*mib, 4*gib, 40_000_000, false),
			vpaSampleRow("implementer", "org/app", now-10_000, now, 0, 512*mib, 1*gib, 5_000_000, false),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "org/app", 0)
		assert.Equal(t, int64(math.Ceil(500*1.15)), rec.cpuMillis)
		assert.Equal(t, int64(math.Ceil(float64(1*gib)*1.15)), rec.memoryBytes)
	})
}

func TestVPARecommenderOOMBump(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	t.Run("small memory OOM uses min +100 MiB bump", func(t *testing.T) {
		t.Parallel()

		// 300 MiB * 1.2 = 360 MiB < 300 MiB + 100 MiB = 400 MiB -> bumped sample is 400 MiB.
		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "org/small", now-10_000, now, 0, 300*mib, 280*mib, 5_000_000, true),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "org/small", 0)
		assert.Equal(t, int64(math.Ceil(float64(400*mib)*1.15)), rec.memoryBytes)
	})

	t.Run("large memory OOM uses 1.2x bump over max(requested, peak)", func(t *testing.T) {
		t.Parallel()

		// Peak 2 GiB > requested 1 GiB -> used = 2 GiB; 2 GiB * 1.2 = 2.4 GiB > 2 GiB + 100 MiB.
		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "org/big", now-10_000, now, 0, 1*gib, 2*gib, 5_000_000, true),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "org/big", 0)
		want := int64(math.Ceil(float64(2*gib) * VPAOOMBumpUpRatio * (1 + VPASafetyMarginFraction)))
		assert.Equal(t, want, rec.memoryBytes)
	})
}

func TestVPARecommenderHierarchyAndClamping(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	t.Run("fallback (profile, repo) -> profile -> cold-start floor", func(t *testing.T) {
		t.Parallel()

		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "org/heavy", now-10_000, now, 0, 512*mib, 2*gib, 20_000_000, false),
			vpaSampleRow("implementer", "org/light", now-10_000, now, 0, 512*mib, 400*mib, 2_000_000, false),
		}
		vpa := newVPARecommender(now, rows)

		// Exact (profile, repo) match (case-insensitive).
		heavy := vpa.recommend("implementer", "ORG/HEAVY", 0)
		assert.Equal(t, int64(math.Ceil(2000*1.15)), heavy.cpuMillis)
		assert.Equal(t, int64(math.Ceil(float64(2*gib)*1.15)), heavy.memoryBytes)

		light := vpa.recommend("implementer", "org/light", 0)
		assert.Equal(t, int64(math.Ceil(200*1.15)), light.cpuMillis)
		assert.Equal(t, int64(math.Ceil(float64(400*mib)*1.15)), light.memoryBytes)

		// Unseen repo under same profile falls back to profile-wide samples (p90 of {light, heavy} = heavy).
		unseen := vpa.recommend("implementer", "org/new-repo", 0)
		assert.Equal(t, heavy, unseen)

		// Unseen profile falls back to VPA cold-start floor.
		unknown := vpa.recommend("brand-new-profile", "org/heavy", 0)
		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes}, unknown)
	})

	t.Run("clamp to [minAllowed, maxAllowed] and profile memoryLimit", func(t *testing.T) {
		t.Parallel()

		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("tiny", "org/t", now-10_000, now, 0, 250*mib, 50*mib, 50_000, false),
			vpaSampleRow("huge", "org/h", now-10_000, now, 0, 1*gib, 32*gib, 200_000_000, false),
		}
		vpa := newVPARecommender(now, rows)

		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes},
			vpa.recommend("tiny", "org/t", 0))
		assert.Equal(t, request{cpuMillis: VPAMaxCPUMillis, memoryBytes: VPAMaxMemoryBytes},
			vpa.recommend("huge", "org/h", 0))
		// Profile limits.memory caps VPA memory recommendation below VPAMaxMemoryBytes.
		assert.Equal(t, request{cpuMillis: VPAMaxCPUMillis, memoryBytes: 4 * gib},
			vpa.recommend("huge", "org/h", 4*gib))
	})
}

func TestVPAInitialPlacementIntegration(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	ctx := t.Context()
	n := w.sized("node_vpa", 16, 32*gib)

	// Helper: read a Dispatch's recorded CPU/memory request from SQLite.
	dispatchReq := func(id string) request {
		t.Helper()

		row, err := store.New(w.db).GetDispatch(ctx, id)
		require.NoError(t, err)
		return request{cpuMillis: row.CpuMillis, memoryBytes: row.MemoryBytes}
	}

	// Helper: create a Run+Task for a repo, schedule it, run it for 10s, and finish with usage/outcome.
	runAndFinish := func(profile, repo string, peakMem, cpuUsec int64, o Outcome) request {
		t.Helper()

		run, err := w.s.CreateRun(t.Context(), NewRun{Objective: repo, Repo: repo, CreatedBy: "owner"})
		require.NoError(t, err)
		_, err = w.s.CreateTasks(t.Context(), run.ID, []NewTask{{Ref: "t", Profile: profile, Spec: "work"}})
		require.NoError(t, err)

		created := w.schedule().Created
		require.Len(t, created, 1)
		req := dispatchReq(created[0])

		call := w.begin(created[0])
		w.advance(10 * time.Second)
		w.alive(n)
		call.Used = &WorkerUsage{MemoryPeakBytes: &peakMem, CPUUsec: &cpuUsec}
		require.NoError(t, w.finish(call, o))
		return req
	}

	// 1. Cold start: first Dispatch on org/heavy gets VPA cold-start floor (25m / 250 MiB), not 1 CPU / 3 GiB.
	firstHeavy := runAndFinish("implementer", "org/heavy", 2*gib, 20_000_000, success("done"))
	assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes}, firstHeavy)

	// Record a light repo Dispatch (400 MiB peak, 200m CPU).
	_ = runAndFinish("implementer", "org/light", 400*mib, 2_000_000, success("done"))

	// 2. Next Dispatches on heavy vs light repos get different automatic VPA Initial requests at placement!
	heavyRun, err := w.s.CreateRun(ctx, NewRun{Objective: "heavy-2", Repo: "org/heavy", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, heavyRun.ID, []NewTask{{Ref: "h", Profile: "implementer", Spec: "heavy"}})
	require.NoError(t, err)

	lightRun, err := w.s.CreateRun(ctx, NewRun{Objective: "light-2", Repo: "org/light", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, lightRun.ID, []NewTask{{Ref: "l", Profile: "implementer", Spec: "light"}})
	require.NoError(t, err)

	created := w.schedule().Created
	require.Len(t, created, 2)

	byRun := map[string]request{}
	for _, id := range created {
		d := w.dispatchOf(id)
		task := w.task(d.TaskID)
		byRun[task.RunID] = dispatchReq(id)
	}

	wantHeavyCPU := int64(math.Ceil(2000 * 1.15))
	wantHeavyMem := int64(math.Ceil(float64(2*gib) * 1.15))
	wantLightCPU := int64(math.Ceil(200 * 1.15))
	wantLightMem := int64(math.Ceil(float64(400*mib) * 1.15))

	assert.Equal(t, request{cpuMillis: wantHeavyCPU, memoryBytes: wantHeavyMem}, byRun[heavyRun.ID], "heavy repo")
	assert.Equal(t, request{cpuMillis: wantLightCPU, memoryBytes: wantLightMem}, byRun[lightRun.ID], "light repo")

	// Node.Requested reflects the sum of both auto-sized active Dispatches.
	assert.Equal(t, Resources{
		CPUMillis:   wantHeavyCPU + wantLightCPU,
		MemoryBytes: wantHeavyMem + wantLightMem,
	}, w.nodeNow(n.ID).Requested)

	// 3. Explicit YAML override is respected even when VPA history exists.
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: pinned\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\nrequests: {cpu: 500m, memory: 1Gi}\n")
	require.NoError(t, err)
	_ = runAndFinish("pinned", "org/heavy", 4*gib, 40_000_000, success("done"))

	pinnedRun, err := w.s.CreateRun(ctx, NewRun{Objective: "pinned-2", Repo: "org/heavy", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, pinnedRun.ID, []NewTask{{Ref: "p", Profile: "pinned", Spec: "pinned"}})
	require.NoError(t, err)
	pinnedCreated := w.schedule().Created
	require.Len(t, pinnedCreated, 1)
	assert.Equal(t, request{cpuMillis: 500, memoryBytes: 1 * gib}, dispatchReq(pinnedCreated[0]), "explicit YAML override")

	// 3b. Partial YAML override: memory pinned in YAML, CPU still auto-sized by VPA.
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: partial\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\nrequests: {memory: 2Gi}\n")
	require.NoError(t, err)
	_ = runAndFinish("partial", "org/heavy", 4*gib, 15_000_000, success("done"))

	partialRun, err := w.s.CreateRun(ctx, NewRun{Objective: "partial-2", Repo: "org/heavy", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, partialRun.ID, []NewTask{{Ref: "pt", Profile: "partial", Spec: "partial"}})
	require.NoError(t, err)
	partialCreated := w.schedule().Created
	require.Len(t, partialCreated, 1)
	assert.Equal(t, request{cpuMillis: int64(math.Ceil(1500 * 1.15)), memoryBytes: 2 * gib},
		dispatchReq(partialCreated[0]), "partial YAML override keeps memory, auto-sizes CPU")

	// 4. OOM-killed Dispatch bumps the next Dispatch's memory request automatically over max(requested, peak).
	oomRun, err := w.s.CreateRun(ctx, NewRun{Objective: "oom", Repo: "org/oom-repo", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, oomRun.ID, []NewTask{{Ref: "o", Profile: "implementer", Spec: "oom"}})
	require.NoError(t, err)
	oomCreated := w.schedule().Created
	require.Len(t, oomCreated, 1)
	// First Dispatch on unseen repo org/oom-repo falls back to implementer's profile-wide p90 (heavy = 2 GiB * 1.15).
	oomFirstReq := dispatchReq(oomCreated[0])
	assert.Equal(t, wantHeavyMem, oomFirstReq.memoryBytes, "unseen repo falls back to profile-wide p90")

	oomCall := w.begin(oomCreated[0])
	w.advance(10 * time.Second)
	w.alive(n)
	oomPeak := 3 * gib
	oomCPU := int64(10_000_000)
	oomCall.Used = &WorkerUsage{MemoryPeakBytes: &oomPeak, CPUUsec: &oomCPU}
	require.NoError(t, w.finish(oomCall, Outcome{
		Class:  FailureWorkerError,
		Result: Result{Summary: "killed", Exit: Exit{Kind: "signal", Signal: "SIGKILL", Reason: "oom_killed"}},
	}))

	nextOOMRun, err := w.s.CreateRun(ctx, NewRun{Objective: "oom-2", Repo: "org/oom-repo", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, nextOOMRun.ID, []NewTask{{Ref: "o2", Profile: "implementer", Spec: "oom-2"}})
	require.NoError(t, err)
	nextOOMCreated := w.schedule().Created
	require.Len(t, nextOOMCreated, 1)
	nextOOM := dispatchReq(nextOOMCreated[0])
	oomUsed := max(oomFirstReq.memoryBytes, oomPeak)
	wantOOMMem := int64(math.Ceil(float64(oomUsed) * VPAOOMBumpUpRatio * (1 + VPASafetyMarginFraction)))
	assert.Equal(t, wantOOMMem, nextOOM.memoryBytes, "OOM bump 1.2x * 1.15 safety margin")
}

func TestListRecentDispatchResourceSamplesUsesSettledIndex(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	rec := &queryRecorder{DB: db}
	_, err := store.New(rec).ListRecentDispatchResourceSamples(ctx, 1)
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, rec.query, rec.args...)
	assert.Contains(t, plan, "USING INDEX dispatches_settled", plan)
	assert.NotContains(t, plan, "SCAN d\n", plan)
}
