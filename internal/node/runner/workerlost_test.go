//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #2576, item 6 replaced): the shim dies while a process of its worker is still in
// its scope and the stop is not proven. The Supervisor has already reported that nothing ended
// (TestAnUnverifiableKillReportsNothing); now it must also say the worker is lost, with the live
// process count of its verified scope, so the daemon can put it on the lease heartbeat. Nothing
// is killed here: the kill stays the owner's, through the verified scope (#1705).
func TestADeadShimWithProcessesLeftInItsScopeIsWorkerLost(t *testing.T) {
	t.Parallel()

	g := newRig(t, "linger")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	g.sup.scopes = scopes
	r := newReporter()
	g.lingering(r)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	killShim(t, dir)

	require.Eventually(t, func() bool {
		lost, procs, ok := g.sup.WorkerLost("dsp_1")
		return ok && lost && procs == 1
	}, 10*time.Second, 20*time.Millisecond, "the dead shim's lingering process is counted in its scope")
	assert.Zero(t, scopes.killed(), "seeing the loss kills nothing")
}

// Scenario (issue #2576): a shim that died but whose verified scope is already empty is a proven
// stop, not a lost worker: no count, no alert upstream.
func TestADeadShimWithAnEmptyScopeIsNotWorkerLost(t *testing.T) {
	t.Parallel()

	g := newRig(t, "linger")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", false)}
	g.sup.scopes = scopes
	r := newReporter()
	g.lingering(r)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	// The one lingering process is the worker's own; the fake scope holds no process of its own.
	// A proven stop here means the count lookup reports the scope empty over its subtree, which
	// the fake scope says with populated 0.
	killShim(t, dir)

	require.Eventually(t, func() bool {
		return g.sup.get("dsp_1") == nil || g.sup.get("dsp_1").isConfirming()
	}, 10*time.Second, 20*time.Millisecond)

	lost, procs, ok := g.sup.WorkerLost("dsp_1")
	assert.False(t, ok, "a proven stop is not a lost worker")
	assert.False(t, lost)
	assert.Zero(t, procs)
}

// Scenario (issue #2576): a worker whose shim still lives is never lost, whatever its scope holds.
func TestALiveShimIsNeverWorkerLost(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	g.sup.scopes = scopes
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(), r))
	require.Eventually(t, func() bool { return r.startedCount() == 1 }, 10*time.Second, 20*time.Millisecond)
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	lost, _, ok := g.sup.WorkerLost("dsp_1")
	assert.False(t, lost)
	assert.False(t, ok)
}

// A Dispatch the node does not follow is no lost worker.
func TestAnUnfollowedDispatchIsNotWorkerLost(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	lost, procs, ok := g.sup.WorkerLost("dsp_missing")
	assert.False(t, lost)
	assert.Zero(t, procs)
	assert.False(t, ok)
}

// The count is the scope's live processes minus the holder an adopted worker's scope keeps: the
// holder proves nothing against the worker, as in every other scope read.
func TestWorkerLostCountsTheScopeWithoutItsHolder(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), holder: 424242}
	g.sup.scopes = scopes
	dir := g.sup.dir("dsp_1")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(deadPID(t))), 0o600))

	w := &Worker{id: "dsp_1", dir: dir, adopted: true, logger: g.sup.Logger}
	w.confirm()
	require.True(t, g.sup.put(w))
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	lost, procs, ok := g.sup.WorkerLost("dsp_1")
	assert.True(t, ok)
	assert.True(t, lost)
	// fakeScope wrote 4242 as the scope's one process; the holder 424242 is not in it.
	assert.Equal(t, 1, procs)
}

// Scenario (issue #2576): once the stop is proven — the scope emptied by the owner's verified-scope kill or by the
// node's own stop — the state ends and the Dispatch's lifecycle moves on as before. Proven here by the stop record
// the verified kill keeps (#1705) and the shim's session gone.
func TestAProvenStopEndsTheLostWorkerState(t *testing.T) {
	t.Parallel()

	g := newRig(t, "linger")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	g.sup.scopes = scopes
	r := newReporter()
	g.lingering(r)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	killShim(t, dir)

	require.Eventually(t, func() bool {
		lost, _, ok := g.sup.WorkerLost("dsp_1")
		return ok && lost
	}, 10*time.Second, 20*time.Millisecond)

	require.NoError(t, writeStopRecord(dir, proofScopeEmptied))

	require.Eventually(t, func() bool {
		lost, _, ok := g.sup.WorkerLost("dsp_1")
		return !lost && !ok
	}, 10*time.Second, 20*time.Millisecond, "a proven stop is no lost worker")
	lost, processes, ok := g.sup.WorkerLost("dsp_1")
	assert.False(t, lost, "a proven stop is no lost worker")
	assert.False(t, ok)
	assert.Zero(t, processes)
}
