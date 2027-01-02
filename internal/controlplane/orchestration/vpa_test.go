package orchestration

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const mib = int64(1) << 20

func vpaSampleRow(profile, host, repo string, startedAt, settledAt, waitedMs, reqMem, peakMem, cpuUsec int64, oom bool,
) store.ListRecentDispatchResourceSamplesRow {
	var oomInt int64
	if oom {
		oomInt = 1
	}
	return store.ListRecentDispatchResourceSamplesRow{
		Profile:         profile,
		RepoHost:        host,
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
		empty.recommend("implementer", "github.com", "kl3inIT/hypomnema", 0))

	// >= 1 finished Dispatch applies p90 * 1.15 immediately (no 1 CPU / 3 GiB fallback).
	// 10s wall time, 10s CPU time => 1000m; 1 GiB peak => ceil(1 GiB * 1.15).
	one := newVPARecommender(now, []store.ListRecentDispatchResourceSamplesRow{
		vpaSampleRow("implementer", "github.com", "kl3inIT/hypomnema",
			now-10_000, now, 0, VPAMinMemoryBytes, 1*gib, 10_000_000, false),
	})
	assert.Equal(t, request{
		cpuMillis:   int64(math.Ceil(1000 * (1 + VPASafetyMarginFraction))),
		memoryBytes: int64(math.Ceil(float64(1*gib) * (1 + VPASafetyMarginFraction))),
	}, one.recommend("implementer", "github.com", "kl3inIT/hypomnema", 0))
}

// Scenario (issue #2700): a worker is placed by its series' typical use and capped at its high mark, as Nomad keeps
// memory (placement) apart from memory_max (ceiling): the request is the decayed p60 times VPA's safety margin, the
// ceiling the p95 (VPA's upperBound percentile) times the same margin.
func TestVPARecommenderPlacesByTypicalUseAndCapsAtTheHighMark(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	// 10 equal-weight samples (all at now): CPU 100m..1000m, memory 500Mi..5000Mi. The p60 of 10 equal-weight samples
	// is the 6th value (600m, 3000Mi), the p95 the 10th (5000Mi).
	rows := make([]store.ListRecentDispatchResourceSamplesRow, 0, 10)
	for i := int64(1); i <= 10; i++ {
		cpuUsec := i * 100 * 10_000 // over 10_000ms => i*100 millicores
		rows = append(rows, vpaSampleRow("implementer", "github.com", "org/app",
			now-10_000, now, 0, 512*mib, i*500*mib, cpuUsec, false))
	}

	vpa := newVPARecommender(now, rows)
	rec := vpa.recommend("implementer", "github.com", "org/app", 0)
	assert.Equal(t, int64(math.Ceil(600*1.15)), rec.cpuMillis)
	assert.Equal(t, int64(math.Ceil(float64(3000*mib)*1.15)), rec.memoryBytes)
	high, learned := vpa.ceiling("implementer", "github.com", "org/app")
	assert.Equal(t, int64(math.Ceil(float64(5000*mib)*1.15)), high)
	assert.Equal(t, high, learned, "no OOM kill raises it")

	// No history: no learned ceiling, so the node's default applies.
	high, learned = newVPARecommender(now, nil).ceiling("implementer", "github.com", "org/app")
	assert.Zero(t, high)
	assert.Zero(t, learned)
}

func TestVPARecommenderDecayAndWindow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()
	dayMs := (24 * time.Hour).Milliseconds()

	t.Run("samples older than 8 days are ignored", func(t *testing.T) {
		t.Parallel()

		old := now - 8*dayMs - 1
		rec := newVPARecommender(now, []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "github.com", "org/app", old-10_000, old, 0, 512*mib, 4*gib, 40_000_000, false),
		}).recommend("implementer", "github.com", "org/app", 0)
		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes}, rec)
	})

	t.Run("old spike decays with 24h half-life", func(t *testing.T) {
		t.Parallel()

		// Old 4 GiB spike 4 days ago has weight 2^-4 = 0.0625.
		// Recent 1 GiB sample at now has weight 1.0.
		// Total weight = 1.0625, threshold 0.9 * 1.0625 = 0.95625 <= 1.0 => p90 is 1 GiB!
		fourDaysAgo := now - 4*dayMs
		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "github.com", "org/app",
				fourDaysAgo-10_000, fourDaysAgo, 0, 512*mib, 4*gib, 40_000_000, false),
			vpaSampleRow("implementer", "github.com", "org/app", now-10_000, now, 0, 512*mib, 1*gib, 5_000_000, false),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "github.com", "org/app", 0)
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
			vpaSampleRow("implementer", "github.com", "org/small", now-10_000, now, 0, 300*mib, 280*mib, 5_000_000, true),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "github.com", "org/small", 0)
		assert.Equal(t, int64(math.Ceil(float64(400*mib)*1.15)), rec.memoryBytes)
	})

	t.Run("large memory OOM uses 1.2x bump over max(requested, peak)", func(t *testing.T) {
		t.Parallel()

		// Peak 2 GiB > requested 1 GiB -> used = 2 GiB; 2 GiB * 1.2 = 2.4 GiB > 2 GiB + 100 MiB.
		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "github.com", "org/big", now-10_000, now, 0, 1*gib, 2*gib, 5_000_000, true),
		}
		rec := newVPARecommender(now, rows).recommend("implementer", "github.com", "org/big", 0)
		want := int64(math.Ceil(float64(2*gib) * VPAOOMBumpUpRatio * (1 + VPASafetyMarginFraction)))
		assert.Equal(t, want, rec.memoryBytes)
	})
}

func TestVPARecommenderHierarchyAndClamping(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()

	t.Run("fallback (profile, host, repo) -> profile -> cold-start floor", func(t *testing.T) {
		t.Parallel()

		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("implementer", "github.com", "org/heavy", now-10_000, now, 0, 512*mib, 2*gib, 20_000_000, false),
			vpaSampleRow("implementer", "gitlab.com", "org/heavy", now-10_000, now, 0, 512*mib, 400*mib, 2_000_000, false),
		}
		vpa := newVPARecommender(now, rows)

		// Exact (profile, host, repo) match (case-insensitive) separates identical repo paths across Git hosts.
		ghHeavy := vpa.recommend("implementer", "GITHUB.COM", "ORG/HEAVY", 0)
		assert.Equal(t, int64(math.Ceil(2000*1.15)), ghHeavy.cpuMillis)
		assert.Equal(t, int64(math.Ceil(float64(2*gib)*1.15)), ghHeavy.memoryBytes)

		glLight := vpa.recommend("implementer", "gitlab.com", "org/heavy", 0)
		assert.Equal(t, int64(math.Ceil(200*1.15)), glLight.cpuMillis)
		assert.Equal(t, int64(math.Ceil(float64(400*mib)*1.15)), glLight.memoryBytes)

		// Unseen repo under same profile falls back to profile-wide samples (p90 of {light, heavy} = heavy).
		unseen := vpa.recommend("implementer", "github.com", "org/new-repo", 0)
		assert.Equal(t, ghHeavy, unseen)

		// Unseen profile falls back to VPA cold-start floor.
		unknown := vpa.recommend("brand-new-profile", "github.com", "org/heavy", 0)
		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes}, unknown)
	})

	t.Run("clamp to [minAllowed, maxAllowed] and profile memoryLimit", func(t *testing.T) {
		t.Parallel()

		rows := []store.ListRecentDispatchResourceSamplesRow{
			vpaSampleRow("tiny", "github.com", "org/t", now-10_000, now, 0, 250*mib, 50*mib, 50_000, false),
			vpaSampleRow("huge", "github.com", "org/h", now-10_000, now, 0, 1*gib, 32*gib, 200_000_000, false),
		}
		vpa := newVPARecommender(now, rows)

		assert.Equal(t, request{cpuMillis: VPAMinCPUMillis, memoryBytes: VPAMinMemoryBytes},
			vpa.recommend("tiny", "github.com", "org/t", 0))
		assert.Equal(t, request{cpuMillis: VPAMaxCPUMillis, memoryBytes: VPAMaxMemoryBytes},
			vpa.recommend("huge", "github.com", "org/h", 0))
		// Profile limits.memory caps VPA memory recommendation below VPAMaxMemoryBytes.
		assert.Equal(t, request{cpuMillis: VPAMaxCPUMillis, memoryBytes: 4 * gib},
			vpa.recommend("huge", "github.com", "org/h", 4*gib))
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

func TestVPAWithLiveHeartbeatsDoesNotDeadlockIdleNode(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	ctx := t.Context()
	// 4-CPU, 16 GiB node: allocatable = 4000m CPU, 15 GiB memory.
	n := w.sized("node_4cpu", 4, 16*gib)
	w.stats(n, SystemStats{CPUPercent: 0, MemoryUsedBytes: 1 * gib})

	// Finish one Dispatch averaging 3 CPU cores over 10s -> VPA learns 3450m CPU.
	// 85% * 3450m = 2932.5m / 4000m = 73.3% > LoadCPUThreshold (65%), yet fits allocatable (3450m <= 4000m).
	run1, err := w.s.CreateRun(ctx, NewRun{Objective: "heavy-cpu", Repo: "org/cpu", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, run1.ID, []NewTask{{Ref: "t1", Profile: "implementer", Spec: "cpu-1"}})
	require.NoError(t, err)

	created1 := w.schedule().Created
	require.Len(t, created1, 1)
	call1 := w.begin(created1[0])
	w.advance(10 * time.Second)
	w.stats(n, SystemStats{CPUPercent: 0, MemoryUsedBytes: 1 * gib})
	peak, cpuUsec := 1*gib, int64(30_000_000)
	call1.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &cpuUsec}
	require.NoError(t, w.finish(call1, success("done")))

	// Next Task on the same idle node (0% CPU) MUST place instead of deadlocking with nodes_busy.
	run2, err := w.s.CreateRun(ctx, NewRun{Objective: "heavy-cpu-2", Repo: "org/cpu", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, run2.ID, []NewTask{{Ref: "t2", Profile: "implementer", Spec: "cpu-2"}})
	require.NoError(t, err)

	created2 := w.schedule().Created
	require.Len(t, created2, 1, "idle 4-CPU node must not deadlock on a 3450m learned VPA request")
	row2, err := store.New(w.db).GetDispatch(ctx, created2[0])
	require.NoError(t, err)
	assert.Equal(t, int64(3450), row2.CpuMillis)

	// Finish run2, then put external host load at 60% CPU (below 65% alone, but 60% + 73.3% = 133.3% > 100%):
	// must reject as nodes_busy so external load + large worker estimate never oversubscribe the host.
	call2 := w.begin(created2[0])
	w.advance(10 * time.Second)
	require.NoError(t, w.finish(call2, success("done")))
	w.advance(StatsWindow)
	w.stats(n, SystemStats{CPUPercent: 60, MemoryUsedBytes: 1 * gib})

	run3, err := w.s.CreateRun(ctx, NewRun{Objective: "heavy-cpu-3", Repo: "org/cpu", CreatedBy: "owner"})
	require.NoError(t, err)
	tasks3, err := w.s.CreateTasks(ctx, run3.ID, []NewTask{{Ref: "t3", Profile: "implementer", Spec: "cpu-3"}})
	require.NoError(t, err)
	assert.Empty(t, w.schedule().Created, "60%-busy host + 73.3% worker estimate exceeds 100% and must reject")
	assert.Equal(t, ReasonNodesBusy, w.task(tasks3[0].ID).WaitingReason)

	// Host at 70% CPU (over LoadCPUThreshold itself) also rejects.
	w.advance(StatsWindow)
	w.stats(n, SystemStats{CPUPercent: 70, MemoryUsedBytes: 1 * gib})
	assert.Empty(t, w.schedule().Created, "genuinely busy node at 70% CPU still rejects")
	assert.Equal(t, ReasonNodesBusy, w.task(tasks3[0].ID).WaitingReason)
}

func TestVPASamplesMatchResolvedProfileVersion(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	ctx := t.Context()
	n := w.sized("node_fb", 16, 32*gib)

	// Create a backup profile without explicit requests.
	backupProf, _, err := w.s.Profiles().ApplyProfile(ctx, "", "name: backup-worker\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\n")
	require.NoError(t, err)

	// Run an implementer Task, then point its settled Dispatch's profile_version_id at backup-worker
	// (as a fallback Dispatch stores the executed profile version while tasks.profile stays the original).
	run, err := w.s.CreateRun(ctx, NewRun{Objective: "fb", Repo: "org/fb", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "t", Profile: "implementer", Spec: "work"}})
	require.NoError(t, err)

	created := w.schedule().Created
	require.Len(t, created, 1)
	call := w.begin(created[0])
	w.advance(10 * time.Second)
	w.alive(n)
	peak, cpuUsec := 2*gib, int64(20_000_000)
	call.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &cpuUsec}
	require.NoError(t, w.finish(call, success("done")))

	_, err = w.db.ExecContext(ctx, "UPDATE dispatches SET profile_version_id = ? WHERE id = ?",
		backupProf.VersionID, created[0])
	require.NoError(t, err)

	// A new Task under backup-worker inherits the learned 2 GiB * 1.15 / 2000m * 1.15 request.
	run2, err := w.s.CreateRun(ctx, NewRun{Objective: "fb2", Repo: "org/fb", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, run2.ID, []NewTask{{Ref: "t2", Profile: "backup-worker", Spec: "work2"}})
	require.NoError(t, err)

	created2 := w.schedule().Created
	require.Len(t, created2, 1)
	row2, err := store.New(w.db).GetDispatch(ctx, created2[0])
	require.NoError(t, err)
	assert.Equal(t, int64(math.Ceil(2000*1.15)), row2.CpuMillis)
	assert.Equal(t, int64(math.Ceil(float64(2*gib)*1.15)), row2.MemoryBytes)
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

// Scenario (issue #2700): each worker's offer carries its series' learned ceiling only where it is above the node's
// default (half the workers' slice, at least 4 GiB), never above the slice; a light series, a cold start and a profile
// with its own limits.memory keep what they had. An OOM kill raises the next worker's ceiling past the wall it hit.
func TestALearnedCeilingCapsEachWorkerAboveTheNodeDefault(t *testing.T) {
	t.Parallel()

	w := newScoreWorld(t)
	ctx := t.Context()
	// 8 GiB node: allocatable and the workers' slice 7 GiB, so the node's default ceiling is 4 GiB.
	n := w.sized("node_ceiling", 16, 8*gib)

	offered := func(id string) int64 {
		t.Helper()

		p, err := w.s.NodePending(ctx, n.ID)
		require.NoError(t, err)
		for _, o := range p.Offers {
			if o.DispatchID == id {
				return o.MemoryLimit
			}
		}
		t.Fatalf("no offer of %s", id)

		return 0
	}
	place := func(profile, repo string) string {
		t.Helper()

		run, err := w.s.CreateRun(t.Context(), NewRun{Objective: repo, Repo: repo, CreatedBy: "owner"})
		require.NoError(t, err)
		_, err = w.s.CreateTasks(t.Context(), run.ID, []NewTask{{Ref: "t", Profile: profile, Spec: "work"}})
		require.NoError(t, err)
		created := w.schedule().Created
		require.Len(t, created, 1)

		return created[0]
	}
	finish := func(id string, peak int64, o Outcome) {
		t.Helper()

		call := w.begin(id)
		w.advance(10 * time.Second)
		w.alive(n)
		cpu := int64(1_000_000)
		call.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &cpu}
		require.NoError(t, w.finish(call, o))
	}

	cold := place("implementer", "org/big")
	assert.Zero(t, offered(cold), "a cold start keeps the node's default")
	finish(cold, 4*gib, success("done"))

	big := place("implementer", "org/big")
	assert.Equal(t, int64(math.Ceil(float64(4*gib)*1.15)), offered(big), "above the default: the learned high mark")
	finish(big, 4*gib, success("done"))

	finish(place("implementer", "org/small"), 1*gib, success("done"))
	small := place("implementer", "org/small")
	assert.Zero(t, offered(small), "under the default: the node's default")
	finish(small, 1*gib, success("done"))

	// A bimodal series (mostly 1 GiB, once 10 GiB) is placed by its typical use and capped at the slice.
	for _, peak := range []int64{1 * gib, 1 * gib, 10 * gib} {
		finish(place("implementer", "org/bimodal"), peak, success("done"))
	}
	bimodal := place("implementer", "org/bimodal")
	row, err := store.New(w.db).GetDispatch(ctx, bimodal)
	require.NoError(t, err)
	assert.Equal(t, int64(math.Ceil(float64(1*gib)*1.15)), row.MemoryBytes, "placed by the p60")
	assert.Equal(t, 7*gib, offered(bimodal), "capped at the p95, never above the workers' slice")
	finish(bimodal, 1*gib, success("done"))

	// An OOM kill at the default's wall bumps the series' sample (VPA's max(used*1.2, used+100 MiB)), so the next
	// worker of it gets a ceiling past the wall rather than dying at it again.
	oom := place("implementer", "org/oom")
	finish(oom, 4*gib, Outcome{
		Class:  FailureWorkerError,
		Result: Result{Summary: "killed", Exit: Exit{Kind: "signal", Signal: "SIGKILL", Reason: "oom_killed"}},
	})
	again := place("implementer", "org/oom")
	assert.Greater(t, offered(again), 4*gib, "after an OOM kill the ceiling rises past the default")
	finish(again, 1*gib, success("done"))

	// A profile's own limits.memory is its ceiling, whatever the history.
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: capped\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\nlimits: {memory: 3Gi}\n")
	require.NoError(t, err)
	finish(place("capped", "org/big"), 6*gib, success("done"))
	assert.Equal(t, 3*gib, offered(place("capped", "org/big")), "the profile's own limit")
}

// ceilingWorld is two sized nodes and helpers to place, offer and finish Dispatches of a profile on a repository.
type ceilingWorld struct {
	*world
	t *testing.T
}

func (w ceilingWorld) offered(nodeID, id string) int64 {
	w.t.Helper()

	p, err := w.s.NodePending(w.t.Context(), nodeID)
	require.NoError(w.t, err)
	for _, o := range p.Offers {
		if o.DispatchID == id {
			return o.MemoryLimit
		}
	}
	w.t.Fatalf("no offer of %s on %s", id, nodeID)

	return 0
}

// place creates a Task of the profile on the repository and schedules; it returns the Dispatch created, "" for none.
func (w ceilingWorld) place(profile, repo string) string {
	w.t.Helper()

	run, err := w.s.CreateRun(w.t.Context(), NewRun{Objective: repo, Repo: repo, CreatedBy: "owner"})
	require.NoError(w.t, err)
	_, err = w.s.CreateTasks(w.t.Context(), run.ID, []NewTask{{Ref: "t", Profile: profile, Spec: "work"}})
	require.NoError(w.t, err)
	created := w.schedule().Created
	require.LessOrEqual(w.t, len(created), 1)
	if len(created) == 0 {
		return ""
	}

	return created[0]
}

func (w ceilingWorld) nodeOf(id string) string {
	w.t.Helper()

	row, err := store.New(w.db).GetDispatch(w.t.Context(), id)
	require.NoError(w.t, err)

	return row.NodeID
}

func (w ceilingWorld) finish(id string, peak int64, o Outcome, nodes ...Node) {
	w.t.Helper()

	call := w.begin(id)
	w.advance(10 * time.Second)
	w.aliveAll(nodes...)
	cpu := int64(1_000_000)
	call.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &cpu}
	require.NoError(w.t, w.world.finish(call, o))
}

func oomKilled() Outcome {
	return Outcome{
		Class:  FailureWorkerError,
		Result: Result{Summary: "killed", Exit: Exit{Kind: "signal", Signal: "SIGKILL", Reason: "oom_killed"}},
	}
}

// Scenario (review of #2703): a series with a long history learns a ceiling above the node's default; one worker of it
// is OOM-killed at that ceiling, its sampled working set a little under it. One bumped sample among 25 moves neither
// its p60 nor its p95, yet the next worker must not get the ceiling the last one died at: VPA's OOM bump is taken
// from the memory the container was killed at (model/container.go:205-231), and the next ceiling is at least it.
func TestAnOOMKillRaisesTheNextCeilingOverAnEstablishedHistory(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	// 8 GiB node: the workers' slice is 7 GiB, the node's default ceiling 4 GiB.
	n := w.sized("node_ceiling", 16, 8*gib)

	for i := range 24 {
		peak := 2 * gib
		if i%6 == 5 {
			peak = 4 * gib
		}
		w.finish(w.place("implementer", "org/app"), peak, success("done"), n)
	}

	wall := int64(math.Ceil(float64(4*gib) * 1.15))
	died := w.place("implementer", "org/app")
	require.Equal(t, wall, w.offered(n.ID, died), "the learned p95 ceiling, above the node's default")
	w.finish(died, wall-300*mib, oomKilled(), n)

	next := w.place("implementer", "org/app")
	assert.Equal(t, int64(math.Ceil(float64(wall)*VPAOOMBumpUpRatio)), w.offered(n.ID, next),
		"the next ceiling is the OOM bump of the ceiling the last worker was killed at")
}

// Scenario (review of #2703): a bimodal series (mostly 1 GiB, at times 9 GiB) has a learned ceiling over the small
// node's slice. While the big node is full it waits rather than run on the small node at a ceiling under its high
// mark, and goes to the big node once it has room.
func TestAWorkerWaitsForASliceThatHoldsItsLearnedCeiling(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 8*gib)

	for i := range 14 {
		peak := 1 * gib
		if i%4 == 3 {
			peak = 9 * gib
		}
		w.finish(w.place("implementer", "org/bimodal"), peak, success("done"), big, small)
	}
	hogCall := w.hog(big)

	assert.Empty(t, w.place("implementer", "org/bimodal"),
		"its p95 ceiling is over the small node's slice and the big node is full: the Task waits")

	w.advance(10 * time.Second)
	w.aliveAll(big, small)
	require.NoError(t, w.world.finish(hogCall, success("done")))
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, big.ID, w.nodeOf(created[0]))
	assert.GreaterOrEqual(t, w.effective(big.ID, created[0], 23*gib), int64(math.Ceil(float64(9*gib)*1.15)),
		"its ceiling holds its high mark")
}

// Scenario (review of #2703): a series whose learned ceiling fits the small node runs there; once a worker of it is
// OOM-killed at that ceiling, the bumped ceiling is over the small node's slice, so the next one waits for the big
// node rather than go back to the same wall.
func TestAfterAnOOMKillTheNextWorkerWaitsForASliceThatHoldsTheBump(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 8*gib)
	hogCall := w.hog(big)

	for i := range 10 {
		peak := 2 * gib
		if i == 9 {
			peak = 5*gib + 512*mib
		}
		w.finish(w.place("implementer", "org/app"), peak, success("done"), big, small)
	}

	wall := int64(math.Ceil(float64(5*gib+512*mib) * 1.15))
	before := w.place("implementer", "org/app")
	require.Equal(t, small.ID, w.nodeOf(before), "placed by its typical use on the node with room")
	require.Equal(t, wall, w.offered(small.ID, before), "its learned ceiling fits the small node's 7 GiB slice")
	w.finish(before, wall-300*mib, oomKilled(), big, small)

	assert.Empty(t, w.place("implementer", "org/app"),
		"the bumped ceiling is over the small node's slice and the big node is full: the Task waits")

	w.advance(10 * time.Second)
	w.aliveAll(big, small)
	require.NoError(t, w.world.finish(hogCall, success("done")))
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, big.ID, w.nodeOf(created[0]))
	assert.GreaterOrEqual(t, w.effective(big.ID, created[0], 23*gib), int64(math.Ceil(float64(wall)*VPAOOMBumpUpRatio)),
		"its ceiling holds the bump")
}

// Scenario (issue #3098): one worker of a series that uses 4 GiB is OOM-killed at 13 GiB. One sample of 31 does not
// move the p95, so the floor the kill leaves, over the small node's slice, does not keep the next worker from that
// node while the big one is full: it runs there, and its ceiling is the whole slice.
func TestOneOOMKillRaisesTheCeilingButDoesNotChooseTheNode(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 16*gib)

	for range 30 {
		w.finish(w.place("implementer", "org/app"), 4*gib, success("done"), big, small)
	}
	w.finish(w.place("implementer", "org/app"), 13*gib, oomKilled(), big, small)
	w.hog(big)

	next := w.place("implementer", "org/app")
	require.NotEmpty(t, next, "the small node's slice holds the series' p95 ceiling")
	assert.Equal(t, small.ID, w.nodeOf(next))
	assert.Equal(t, 15*gib, w.offered(small.ID, next), "the OOM floor, clamped to the slice")
}

// Scenario (issue #3098): a series' p95 ceiling is over the small node's slice and the big node is full. The Task says
// the large machines are full only while the small one would take it but for that ceiling; a Task no free node would
// take, one that names the full node, and one whose profile declares its memory limit say what they said before.
func TestATaskSaysOnlyTheLargeNodesAreFull(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name  string
		setup func(w ceilingWorld, big, small Node) NewTask
		want  string // "" for a Task placed on the small node
	}{
		{name: "the small node is free", want: ReasonLargeNodesFull},
		{name: "the small node is full too", want: ReasonNodesFull, setup: func(w ceilingWorld, _, small Node) NewTask {
			w.tasks(NewTask{Ref: "filler", Spec: "work", Node: small.Name})
			require.Len(w.t, w.schedule().Created, 1)
			w.exec(`UPDATE nodes SET max_dispatches = 1 WHERE id = ?`, small.ID)
			return NewTask{}
		}},
		{name: "the small node is low on disk", want: ReasonNodesFull, setup: func(w ceilingWorld, _, small Node) NewTask {
			require.NoError(w.t, w.s.NodeDisk(w.t.Context(), small.ID, w.diskSample(2<<30)))
			return NewTask{}
		}},
		{name: "the small node is busy", want: ReasonNodesFull, setup: func(w ceilingWorld, _, small Node) NewTask {
			w.advance(StatsWindow + time.Second)
			w.stats(small, SystemStats{CPUPercent: 90, MemoryUsedBytes: 2 * gib})
			return NewTask{}
		}},
		{name: "the Task names the big node", want: ReasonNodesFull, setup: func(_ ceilingWorld, big, _ Node) NewTask {
			return NewTask{Node: big.Name}
		}},
		// A declared limit alone is the request too, as in Kubernetes, and the small node never holds it.
		{name: "the profile declares its limit", want: ReasonNodesFull, setup: func(w ceilingWorld, _, _ Node) NewTask {
			return w.limited("limits: {memory: 12Gi}")
		}},
		{name: "the profile declares its request and limit", setup: func(w ceilingWorld, _, _ Node) NewTask {
			return w.limited("requests: {memory: 1Gi}\nlimits: {memory: 12Gi}")
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			w := ceilingWorld{world: newScoreWorld(t), t: t}
			big := w.sized("node_big", 16, 24*gib)
			small := w.sized("node_small", 16, 8*gib)
			for i := range 14 {
				peak := 1 * gib
				if i%4 == 3 {
					peak = 9 * gib
				}
				w.finish(w.place("implementer", "org/bimodal"), peak, success("done"), big, small)
			}
			w.hog(big)

			task := NewTask{}
			if scenario.setup != nil {
				task = scenario.setup(w, big, small)
			}
			task.Ref, task.Spec, task.Profile = "t", "work", or(task.Profile, "implementer")
			run, err := w.s.CreateRun(t.Context(), NewRun{Objective: "bimodal", Repo: "org/bimodal", CreatedBy: "owner"})
			require.NoError(t, err)
			made, err := w.s.CreateTasks(t.Context(), run.ID, []NewTask{task})
			require.NoError(t, err)
			w.alive(big)
			w.alive(small)

			out := w.schedule()
			if scenario.want == "" {
				require.Len(t, out.Created, 1, "wait: %s", w.task(made[0].ID).WaitingReason)
				assert.Equal(t, small.ID, w.nodeOf(out.Created[0]))
				return
			}
			assert.Empty(t, out.Created)
			assert.Equal(t, scenario.want, w.task(made[0].ID).WaitingReason)
		})
	}
}

// limited is a Task of the profile the series ran under, now with the given resources in its YAML, so that its history
// would still choose the node if the limit did not win.
func (w ceilingWorld) limited(resources string) NewTask {
	w.t.Helper()

	_, _, err := w.s.Profiles().ApplyProfile(w.t.Context(), "", "name: implementer\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\n"+resources+"\n")
	require.NoError(w.t, err)

	return NewTask{Profile: "implementer"}
}

// hog fills the node with one running Dispatch that asks for 22 GiB.
func (w ceilingWorld) hog(n Node) NodeCall {
	w.t.Helper()

	_, _, err := w.s.Profiles().ApplyProfile(w.t.Context(), "", "name: hog\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway}\nrequests: {cpu: 1, memory: 22Gi}\n")
	require.NoError(w.t, err)
	id := w.place("hog", "org/hog")
	require.Equal(w.t, n.ID, w.nodeOf(id))

	return w.begin(id)
}

// effective is the ceiling a Dispatch's worker runs under on a node of the slice: its offer, else the node's default.
func (w ceilingWorld) effective(nodeID, id string, slice int64) int64 {
	w.t.Helper()

	if c := w.offered(nodeID, id); c > 0 {
		return c
	}

	return nodeproto.DefaultScopeMemory(slice)
}

// Scenario (review of #2703): the same bimodal series, its learned ceiling over the small node's slice, while the big
// node is drained. The drained node takes no work, so the slice the Task asks for is the largest of the nodes that may
// run it: it runs on the small node at once rather than wait for a node the owner took out of service.
func TestADrainedLargeNodeDoesNotStrandAWorkerItsCeilingAskedFor(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 8*gib)

	for i := range 14 {
		peak := 1 * gib
		if i%4 == 3 {
			peak = 9 * gib
		}
		w.finish(w.place("implementer", "org/bimodal"), peak, success("done"), big, small)
	}
	require.NoError(t, w.s.DrainNode(t.Context(), big.ID))

	id := w.place("implementer", "org/bimodal")
	require.NotEmpty(t, id, "the small node is the only one that may run it: the Task does not wait")
	assert.Equal(t, small.ID, w.nodeOf(id))
}

// Scenario (review of #2703): the same bimodal series, its learned ceiling over the small node's slice, while the big
// node cannot run this Task for a reason of its own or of the Task: the big node is named-only, the Task names the
// small node, the big node lacks a tool the Run uses, lacks Task branch settings the Task asks for, or has no worktree
// root. Only the small node may run the Task, so its slice is the most room there is: the Task runs there at once.
func TestTheSliceATaskAsksForIsOfTheNodesThatMayRunIt(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name  string
		setup func(w ceilingWorld, big, small Node) (NewRun, NewTask)
	}{
		{name: "big node named-only", setup: func(w ceilingWorld, big, _ Node) (NewRun, NewTask) {
			w.namedOnly(big, true)
			return NewRun{}, NewTask{}
		}},
		{name: "Task names the small node", setup: func(_ ceilingWorld, _, small Node) (NewRun, NewTask) {
			return NewRun{}, NewTask{Node: small.Name}
		}},
		{name: "big node lacks a tool the Run uses", setup: func(w ceilingWorld, _, small Node) (NewRun, NewTask) {
			_, err := w.s.SaveServiceConnection(w.t.Context(),
				Connection{Integration: "google", Label: "work", Secret: "vault:work"}, nil)
			require.NoError(w.t, err)
			require.NoError(w.t, w.s.NodeTools(w.t.Context(), small.ID, []NodeTool{{Name: "gws", Version: "1.0.0"}}))
			return NewRun{Uses: []string{"google:work"}}, NewTask{}
		}},
		{name: "big node lacks Task branch settings", setup: func(w ceilingWorld, big, small Node) (NewRun, NewTask) {
			w.helloWith(big, 24*gib, "/srv/wt", false)
			w.helloWith(small, 8*gib, "/srv/wt", true)
			return NewRun{}, NewTask{StartFrom: "feature", PRBase: PRBaseRunBase}
		}},
		{name: "big node has no worktree root", setup: func(w ceilingWorld, big, _ Node) (NewRun, NewTask) {
			w.helloWith(big, 24*gib, "", false)
			return NewRun{}, NewTask{}
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			w := ceilingWorld{world: newScoreWorld(t), t: t}
			big := w.sized("node_big", 16, 24*gib)
			small := w.sized("node_small", 16, 8*gib)
			for i := range 14 {
				peak := 1 * gib
				if i%4 == 3 {
					peak = 9 * gib
				}
				w.finish(w.place("implementer", "org/bimodal"), peak, success("done"), big, small)
			}

			run, task := scenario.setup(w, big, small)
			run.Objective, run.Repo, run.CreatedBy = "bimodal", "org/bimodal", "owner"
			task.Ref, task.Profile, task.Spec = "t", "implementer", "work"
			made, err := w.s.CreateRun(t.Context(), run)
			require.NoError(t, err)
			_, err = w.s.CreateTasks(t.Context(), made.ID, []NewTask{task})
			require.NoError(t, err)
			w.aliveAll(big, small)

			created := w.schedule().Created
			require.Len(t, created, 1, "the small node is the only one that may run it: the Task does not wait")
			assert.Equal(t, small.ID, w.nodeOf(created[0]))
		})
	}
}

// helloWith says the node's size again with its worktree root and whether it supports Task branch settings.
func (w ceilingWorld) helloWith(n Node, memory int64, root string, branches bool) {
	w.t.Helper()

	require.NoError(w.t, w.s.NodeHello(w.t.Context(), n.ID, Hello{
		WorktreeRoot: root, TaskBranches: branches, System: SystemInfo{CPUs: 16, MemoryBytes: memory},
		Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}},
	}))
}

// Scenario (issue #2714): a Task whose Conversation is open on a small node continues on that node when the series'
// learned ceiling rises above the small node's slice while a larger eligible node exists. Its ceiling falls back to
// the small node's slice rather than stranding the Task in no_node_fits.
func TestAnOpenConversationContinuesOnItsOwnNodeWhenTheLearnedCeilingExceedsItsSlice(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 8*gib)

	// Start the Task on small while big is full, leaving its Conversation open there.
	hogCall := w.hog(big)
	firstID := w.place("implementer", "org/app")
	require.NotEmpty(t, firstID)
	first := w.dispatchOf(firstID)
	require.Equal(t, small.ID, first.NodeID)
	w.finish(firstID, 2*gib, success("done"), big, small)

	// Free big and OOM-kill a Dispatch of the same series there so the learned ceiling exceeds small's 7 GiB slice.
	require.NoError(t, w.world.finish(hogCall, success("done")))
	oomID := w.place("implementer", "org/app")
	require.Equal(t, big.ID, w.nodeOf(oomID))
	w.finish(oomID, 9*gib, oomKilled(), big, small)

	// Follow up on the Task with an open Conversation on small: it must continue on small with small's 7 GiB slice.
	_, err := w.s.FollowUpTask(t.Context(), first.TaskID, AddressCoordinator, "one more thing")
	require.NoError(t, err)
	w.aliveAll(big, small)

	created := w.schedule().Created
	require.Len(t, created, 1, "open Conversation must continue on its own node, not wait no_node_fits")
	next := w.dispatchOf(created[0])
	assert.Equal(t, small.ID, next.NodeID)
	assert.Equal(t, first.ConversationID, next.ConversationID)
	assert.Equal(t, 7*gib, w.offered(small.ID, next.ID), "ceiling falls back to the node's own slice")
}

// Scenario (issue #2714): a same-worktree hand-off on the Conversation's node (here after ResumeFailed) caps its ask
// to that node's slice when the series' learned ceiling exceeds it while a larger eligible node exists.
func TestAHandoffOnTheConversationsNodeCapsItsAskToThatNodesSlice(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 16, 8*gib)

	hogCall := w.hog(big)
	firstID := w.place("implementer", "org/app")
	require.NotEmpty(t, firstID)
	first := w.dispatchOf(firstID)
	require.Equal(t, small.ID, first.NodeID)
	w.finish(firstID, 2*gib, success("done"), big, small)

	// Resume on small fails with ResumeFailed so the next placement hands off in-place on small via placeHandoff.
	_, err := w.s.FollowUpTask(t.Context(), first.TaskID, AddressCoordinator, "one more thing")
	require.NoError(t, err)
	w.aliveAll(big, small)
	resumed := w.schedule().Created
	require.Len(t, resumed, 1)
	require.Equal(t, small.ID, w.nodeOf(resumed[0]))

	// Free big and OOM-kill a Dispatch of the same series there so the learned ceiling exceeds small's 7 GiB slice.
	require.NoError(t, w.world.finish(hogCall, success("done")))
	oomID := w.place("implementer", "org/app")
	require.Equal(t, big.ID, w.nodeOf(oomID))
	w.finish(oomID, 9*gib, oomKilled(), big, small)

	// Settle the resumed Dispatch on small with ResumeFailed so the Task is ready for an in-place hand-off on small.
	w.finish(resumed[0], 2*gib, Outcome{
		Class: FailureWorkerError, ResumeFailed: true,
		Result: Result{Summary: "session not found", Exit: Exit{Kind: "exit"}},
	}, big, small)

	created := w.schedule().Created
	require.Len(t, created, 1, "in-place handoff must stay on its node, not fall back to another node or wait")
	handoff := w.dispatchOf(created[0])
	assert.Equal(t, small.ID, handoff.NodeID)
	assert.True(t, handoff.Handoff)
	assert.NotEqual(t, first.ConversationID, handoff.ConversationID)
	assert.Equal(t, 7*gib, w.offered(small.ID, handoff.ID), "ceiling falls back to the node's own slice")
}

// Scenario (issue #2714): VPA-learned CPU and memory requests grown from Dispatches on a larger node must not strand
// an open Conversation on a smaller node in no_node_fits; the Dispatch's CPU and memory asks fall back to that node's
// allocatable limits.
func TestAnOpenConversationCapsLearnedCPUAndMemoryRequestsToItsOwnNode(t *testing.T) {
	t.Parallel()

	w := ceilingWorld{world: newScoreWorld(t), t: t}
	big := w.sized("node_big", 16, 24*gib)
	small := w.sized("node_small", 2, 4*gib) // allocatable: 2000m CPU, 3 GiB memory

	hogCall := w.hog(big)
	firstID := w.place("implementer", "org/heavy")
	require.NotEmpty(t, firstID)
	first := w.dispatchOf(firstID)
	require.Equal(t, small.ID, first.NodeID)
	w.finish(firstID, 1*gib, success("done"), big, small)

	// Free big and record heavy CPU (5 cores) and memory (6 GiB) samples on big so VPA's p60*1.15 exceeds small's
	// 2000m CPU and 3 GiB allocatable memory.
	require.NoError(t, w.world.finish(hogCall, success("done")))
	for range 4 {
		id := w.place("implementer", "org/heavy")
		require.Equal(t, big.ID, w.nodeOf(id))
		call := w.begin(id)
		w.advance(10 * time.Second)
		w.aliveAll(big, small)
		peak := 6 * gib
		cpu := int64(50_000_000) // 50s CPU over 10s wall = 5000m avg CPU
		call.Used = &WorkerUsage{MemoryPeakBytes: &peak, CPUUsec: &cpu}
		require.NoError(t, w.world.finish(call, success("done")))
	}

	_, err := w.s.FollowUpTask(t.Context(), first.TaskID, AddressCoordinator, "finish up")
	require.NoError(t, err)
	w.aliveAll(big, small)

	created := w.schedule().Created
	require.Len(t, created, 1, "open Conversation must continue on small with capped CPU and memory requests")
	row, err := store.New(w.db).GetDispatch(t.Context(), created[0])
	require.NoError(t, err)
	assert.Equal(t, small.ID, row.NodeID)
	assert.Equal(t, first.ConversationID, row.ConversationID)
	assert.Equal(t, int64(2000), row.CpuMillis)
	assert.Equal(t, 3*gib, row.MemoryBytes)
}
