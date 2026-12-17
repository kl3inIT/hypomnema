package orchestration

import (
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const testDiskFloor int64 = 5 << 30

func (w *world) diskSample(free int64) nodeproto.DiskSpace {
	return nodeproto.DiskSpace{
		FreeBytes: &free, FloorBytes: testDiskFloor, TrimBytes: 15 << 30, SampleAt: w.clock.now.UnixMilli(),
	}
}

func TestDiskAdmissionAndRecovery(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	task := w.tasks(NewTask{Ref: "disk", Spec: "place only with a fresh disk sample"})[0]
	hello := Hello{
		WorktreeRoot: "/srv/wt", DiskPolicy: true, Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/bin/claude"}},
	}
	require.NoError(t, w.s.NodeHello(ctx, w.node.ID, hello))

	for _, free := range []int64{-1, 0, testDiskFloor} {
		if free >= 0 {
			require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(free)))
		}
		if free == testDiskFloor {
			w.advance(NodeOfflineAfter)
			require.NoError(t, w.s.NodeHeartbeat(ctx, w.node.ID))
		}
		out, err := w.s.Schedule(ctx)
		require.NoError(t, err)
		assert.Empty(t, out.Created)
		assert.Equal(t, ReasonNodesLowDisk, w.task(task.ID).WaitingReason)
		_, err = w.create(task.ID, w.spec())
		require.ErrorContains(t, err, ReasonNodesLowDisk)
		machine, err := w.s.GetNode(ctx, w.node.ID)
		require.NoError(t, err)
		assert.True(t, machine.Connected)
		require.NotNil(t, machine.Disk)
		if free == 0 {
			require.NotNil(t, machine.Disk.FreeBytes)
			assert.Zero(t, *machine.Disk.FreeBytes)
		} else {
			assert.Nil(t, machine.Disk.FreeBytes)
		}
	}

	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	out, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, out.Created, 1, "exactly at the floor can take work")
	dispatch := w.dispatchOf(out.Created[0])
	decline := w.call(dispatch, 0)
	require.NoError(t, w.s.DeclineLowDisk(ctx, decline, w.diskSample(0)))
	require.NoError(t, w.s.DeclineLowDisk(ctx, decline, w.diskSample(0)))
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Zero(t, w.task(task.ID).FailureCount)
	assert.Equal(t, ReasonNodesLowDisk, w.task(task.ID).WaitingReason)
	assert.Equal(t, DispatchExpired, w.dispatchOf(dispatch.ID).Status)
	_, err = w.s.AcceptDispatch(ctx, w.call(dispatch, 0))
	require.ErrorIs(t, err, ErrConflict)

	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	retry, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, retry.Created, 1)
	assert.Empty(t, w.task(task.ID).WaitingReason)
}

func TestDecliningFirstDiskOfferDoesNotPinANewConversation(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	w.tasks(NewTask{Ref: "disk", Spec: "move to a healthy node"})
	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	w.advance(time.Millisecond)
	first := w.schedule()
	require.Len(t, first.Created, 1)
	offer := w.dispatchOf(first.Created[0])
	require.Equal(t, w.node.ID, offer.NodeID)
	backup := w.addNode("node_backup", 2, "claude")
	require.NoError(t, w.s.DeclineLowDisk(ctx, w.call(offer, 0), w.diskSample(0)))
	retry := w.schedule()
	require.Len(t, retry.Created, 1)
	dispatch := w.dispatchOf(retry.Created[0])
	assert.Equal(t, backup.ID, dispatch.NodeID)
	assert.NotEqual(t, offer.ConversationID, dispatch.ConversationID)
}

func TestWorktreeCleanupDoesNotRequireAShimForAnAcceptedDiskDecline(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.s.newID = platform.NewID
	w.run = newRun(t, w.s)
	ctx := t.Context()
	task := w.tasks(NewTask{Ref: "disk", Spec: "no shim before a decline"})[0]
	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	first := w.schedule()
	require.Len(t, first.Created, 1)
	offer := w.dispatchOf(first.Created[0])
	accepted := w.accept(offer)
	require.NoError(t, w.s.DeclineLowDisk(ctx, w.again(accepted), w.diskSample(0)))
	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	retry := w.schedule()
	require.Len(t, retry.Created, 1)
	dispatch := w.dispatchOf(retry.Created[0])
	call := w.accept(dispatch)
	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:123", "session"))
	require.NoError(t, w.finish(call, success("done")))
	finished := w.clock.now
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))
	w.advance(time.Hour)
	res, err := w.s.CheckWorktreeCleanupWithProtection(ctx, w.node.ID, []nodeproto.WorktreePath{{
		RunID: w.run.ID, TaskID: task.ID, Path: path.Join("/srv/wt", w.run.ID, task.ID),
	}})
	require.NoError(t, err)
	approved := res.Approved
	require.Len(t, approved, 1)
	assert.ElementsMatch(t, []string{offer.ID, dispatch.ID}, approved[0].Dispatches)
	assert.Equal(t, []string{dispatch.ID}, approved[0].Accepted)
	// The node saves and removes a worktree that holds changes by these (issue #2702).
	assert.Equal(t, string(TaskSucceeded), approved[0].TaskEnded)
	assert.Equal(t, finished.UnixMilli(), approved[0].RunEndedAt)
}

func TestDiskReceiptUsesControlPlaneClockAndDeclineCannotReplaceNewerHeartbeat(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	task := w.tasks(NewTask{Ref: "disk", Spec: "use control plane time"})[0]
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		sample := w.diskSample(testDiskFloor)
		sample.SampleAt += skew.Milliseconds()
		require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, sample))
		node, err := w.s.GetNode(ctx, w.node.ID)
		require.NoError(t, err)
		require.NotNil(t, node.Disk.FreeBytes)
		assert.Equal(t, w.clock.now, *node.Disk.At)
	}
	dispatch := w.dispatch(task.ID)
	accepted := w.accept(dispatch)
	w.advance(time.Second)
	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	decline := w.again(accepted)
	require.NoError(t, w.s.DeclineLowDisk(ctx, decline, w.diskSample(0)))
	require.NoError(t, w.s.DeclineLowDisk(ctx, decline, w.diskSample(0)))
	node, err := w.s.GetNode(ctx, w.node.ID)
	require.NoError(t, err)
	require.NotNil(t, node.Disk.FreeBytes)
	assert.Equal(t, testDiskFloor, *node.Disk.FreeBytes)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	require.Len(t, w.schedule().Created, 1)
}

func TestDiskDoesNotHidePinnedAccountRevocation(t *testing.T) {
	t.Parallel()
	w := newSchedWorld(t)
	ctx := t.Context()
	_, _, err := w.s.Profiles().ApplyProfile(ctx, "", "name: own-codex\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)
	node := w.addNode("node_codex", 4, "codex")
	account := w.addAccount("codex", "acct_revoked")
	task := w.tasks(NewTask{Ref: "revoked", Profile: "own-codex", Spec: "start pinned"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureWorkerError}))
	w.advance(BackoffBase)
	w.alive(node)
	require.NoError(t, w.s.DisableAccount(ctx, account.ID))
	require.NoError(t, w.s.NodeDisk(ctx, node.ID, w.diskSample(0)))
	assert.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNoAccount, w.task(task.ID).WaitingReason)
}

func TestWorktreeCleanupRequiresClosedRunAndSettledDispatches(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.s.newID = platform.NewID
	w.run = newRun(t, w.s)
	ctx := t.Context()
	task := w.tasks(NewTask{Ref: "disk", Spec: "keep my worktree for follow-ups"})[0]
	tree := nodeproto.WorktreePath{RunID: w.run.ID, TaskID: task.ID, Path: path.Join("/srv/wt", w.run.ID, task.ID)}
	unknown := nodeproto.WorktreePath{RunID: w.run.ID, TaskID: platform.NewID("tsk")}
	unknown.Path = path.Join("/srv/wt", unknown.RunID, unknown.TaskID)
	check := func() []nodeproto.CleanupWorktree {
		t.Helper()
		res, err := w.s.CheckWorktreeCleanupWithProtection(ctx, w.node.ID, []nodeproto.WorktreePath{tree, unknown})
		require.NoError(t, err)
		return res.Approved
	}

	first, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, first.Created, 1)
	dispatch := w.dispatchOf(first.Created[0])
	call := w.accept(dispatch)
	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:123", "session"))
	require.NoError(t, w.finish(call, success("ready for review")))
	assert.Empty(t, check(), "a succeeded Task in an open Run can receive a follow-up")
	_, err = w.s.FollowUpTask(ctx, task.ID, AddressOwner, "add the tests")
	require.NoError(t, err)
	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(0)))
	_, err = w.create(task.ID, DispatchSpec{Continue: true})
	require.ErrorContains(t, err, ReasonNodesLowDisk)
	waiting, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	assert.Empty(t, waiting.Created)
	assert.Equal(t, ReasonNodesLowDisk, w.task(task.ID).WaitingReason)

	require.NoError(t, w.s.NodeDisk(ctx, w.node.ID, w.diskSample(testDiskFloor)))
	next, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, next.Created, 1)
	nextDispatch := w.dispatchOf(next.Created[0])
	assert.Equal(t, dispatch.ConversationID, nextDispatch.ConversationID)
	nextCall := w.accept(nextDispatch)
	require.NoError(t, w.s.CancelRun(ctx, w.run.ID, AddressOwner))
	assert.Empty(t, check(), "canceling the Run has not yet stopped the Dispatch")
	require.NoError(t, w.s.ReportStopped(ctx, w.again(nextCall)))
	approved := check()
	require.Len(t, approved, 1, "the unknown path is never approved")
	assert.Equal(t, tree, approved[0].WorktreePath)
	assert.ElementsMatch(t, []string{dispatch.ID, nextDispatch.ID}, approved[0].Accepted)
}

// Issue #1017: a node that stays below its floor after trimming reports it in every heartbeat; the owner is told
// once for the episode, once when it recovers, and a new episode within the debounce is not told, as Coder's
// volume monitor (coderd/database/modelmethods.go:1012-1024).
func TestBlockedNodeIsToldOncePerEpisodeAndOnRecovery(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	require.NoError(t, w.s.NodeHello(ctx, w.node.ID, Hello{WorktreeRoot: "/srv/wt", DiskPolicy: true}))
	report := func(free int64, blocked bool) *DiskAlert {
		t.Helper()
		sample := w.diskSample(free)
		sample.Blocked = blocked
		alert, err := w.s.ReportNodeDisk(ctx, w.node.ID, sample)
		require.NoError(t, err)
		w.advance(nodeproto.HeartbeatEvery)
		return alert
	}

	assert.Nil(t, report(1<<30, false), "below the floor before the trim ran is not told")
	alert := report(1<<30, true)
	require.NotNil(t, alert)
	assert.Equal(t, DiskAlert{NodeID: w.node.ID, Node: w.node.Name, FreeBytes: 1 << 30, FloorBytes: testDiskFloor},
		*alert)
	for range 10 {
		assert.Nil(t, report(1<<30, true), "the same episode is told once")
	}
	assert.Nil(t, report(-1+testDiskFloor, false), "below the floor stays the episode")

	recovered := report(testDiskFloor, false)
	require.NotNil(t, recovered)
	assert.True(t, recovered.Recovered)
	assert.Equal(t, w.node.Name, recovered.Node)
	assert.Nil(t, report(20<<30, false))

	assert.Nil(t, report(1<<30, true), "a new episode within the debounce is not told")
	assert.Nil(t, report(20<<30, false), "nor its recovery")

	w.advance(DiskAlertDebounce)
	again := report(1<<30, true)
	require.NotNil(t, again)
	assert.False(t, again.Recovered)
}

func TestWorktreeCleanupDeletedNodeIdentity(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.s.newID = platform.NewID
	ctx := t.Context()

	const root = "/srv/wt"
	// Current node registered later on the same machine with the same worktree root.
	current, _, err := w.s.AddNode(ctx, "aioffice-new", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, current.ID, Hello{
		WorktreeRoot: root, Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))

	specFor := func(nodeID, worktree string) DispatchSpec {
		s := w.spec()
		s.NodeID = nodeID
		s.Worktree = worktree
		return s
	}

	// Helper to run one Task to completion on a given node and optionally finish/cancel its Run.
	runOn := func(nodeID, wtRoot string, finishRun bool) (runID, taskID, dispatchID string, tree nodeproto.WorktreePath) {
		t.Helper()
		run := newRun(t, w.s)
		tasks, err := w.s.CreateTasks(t.Context(), run.ID, []NewTask{{Ref: "work", Spec: "do work"}})
		require.NoError(t, err)
		task := tasks[0]
		tree = nodeproto.WorktreePath{RunID: run.ID, TaskID: task.ID, Path: path.Join(wtRoot, run.ID, task.ID)}
		d, err := w.s.CreateDispatch(t.Context(), task.ID, specFor(nodeID, tree.Path))
		require.NoError(t, err)
		call := w.accept(d)
		require.NoError(t, w.s.ReportStarted(t.Context(), w.again(call), "pid:1", "sess"))
		require.NoError(t, w.finish(call, success("done")))
		if finishRun {
			require.NoError(t, w.s.FinishRun(t.Context(), run.ID))
		}
		return run.ID, task.ID, d.ID, tree
	}

	// 1. Earlier node deleted, same worktree root, finished Run, settled Dispatch -> approved.
	oldSame, _, err := w.s.AddNode(ctx, "aioffice-old", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, oldSame.ID, Hello{
		WorktreeRoot: root, Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	_, _, oldFinishedDsp, oldFinishedTree := runOn(oldSame.ID, root, true)
	// 2. Earlier node deleted, same worktree root, OPEN Run -> not approved AND protected.
	_, _, _, oldOpenTree := runOn(oldSame.ID, root, false)
	require.NoError(t, w.s.RemoveNode(ctx, oldSame.ID))

	// 3. Non-deleted other node with the same worktree root, finished Run -> never approved.
	liveOther, _, err := w.s.AddNode(ctx, "other-live", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, liveOther.ID, Hello{
		WorktreeRoot: root, Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	_, _, _, liveOtherTree := runOn(liveOther.ID, root, true)

	// 4. Deleted node with a different worktree root -> never approved.
	oldDiffRoot, _, err := w.s.AddNode(ctx, "old-diff-root", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, oldDiffRoot.ID, Hello{
		WorktreeRoot: "/other/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	_, _, _, diffRootTree := runOn(oldDiffRoot.ID, root, true)
	require.NoError(t, w.s.RemoveNode(ctx, oldDiffRoot.ID))

	// 5. Path held by BOTH a deleted node (same root) and a non-deleted other node -> never approved.
	oldShared, _, err := w.s.AddNode(ctx, "old-shared", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, oldShared.ID, Hello{
		WorktreeRoot: root, Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	sharedRun := newRun(t, w.s)
	sharedTasks, err := w.s.CreateTasks(ctx, sharedRun.ID, []NewTask{{Ref: "shared", Spec: "ran on two nodes"}})
	require.NoError(t, err)
	sharedTask := sharedTasks[0]
	sharedTree := nodeproto.WorktreePath{
		RunID: sharedRun.ID, TaskID: sharedTask.ID, Path: path.Join(root, sharedRun.ID, sharedTask.ID),
	}
	d1, err := w.s.CreateDispatch(ctx, sharedTask.ID, specFor(oldShared.ID, sharedTree.Path))
	require.NoError(t, err)
	c1 := w.accept(d1)
	require.NoError(t, w.s.ReportStarted(ctx, w.again(c1), "pid:1", "sess1"))
	require.NoError(t, w.finish(c1, Outcome{Class: FailureWorkerError}))
	w.advance(BackoffBase)
	w.alive(liveOther)
	d2, err := w.s.CreateDispatch(ctx, sharedTask.ID, specFor(liveOther.ID, sharedTree.Path))
	require.NoError(t, err)
	c2 := w.accept(d2)
	require.NoError(t, w.s.ReportStarted(ctx, w.again(c2), "pid:2", "sess2"))
	require.NoError(t, w.finish(c2, success("done")))
	require.NoError(t, w.s.FinishRun(ctx, sharedRun.ID))
	require.NoError(t, w.s.RemoveNode(ctx, oldShared.ID))

	// 6. Deleted node with same root, canceled Run, UNSETTLED Dispatch -> not approved AND protected.
	oldUnsettled, _, err := w.s.AddNode(ctx, "old-unsettled", 2)
	require.NoError(t, err)
	require.NoError(t, w.s.NodeHello(ctx, oldUnsettled.ID, Hello{
		WorktreeRoot: root, Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	unsettledRun := newRun(t, w.s)
	unsettledTasks, err := w.s.CreateTasks(ctx, unsettledRun.ID, []NewTask{{Ref: "unsettled", Spec: "stopping"}})
	require.NoError(t, err)
	unsettledTask := unsettledTasks[0]
	unsettledTree := nodeproto.WorktreePath{
		RunID: unsettledRun.ID, TaskID: unsettledTask.ID, Path: path.Join(root, unsettledRun.ID, unsettledTask.ID),
	}
	du, err := w.s.CreateDispatch(ctx, unsettledTask.ID, specFor(oldUnsettled.ID, unsettledTree.Path))
	require.NoError(t, err)
	w.accept(du)
	require.NoError(t, w.s.CancelRun(ctx, unsettledRun.ID, AddressOwner))
	_, err = w.s.db.ExecContext(ctx, "UPDATE nodes SET status = 'deleted', deleted_at = 1 WHERE id = ?", oldUnsettled.ID)
	require.NoError(t, err)

	res, err := w.s.CheckWorktreeCleanupWithProtection(ctx, current.ID, []nodeproto.WorktreePath{
		oldFinishedTree, oldOpenTree, liveOtherTree, diffRootTree, sharedTree, unsettledTree,
	})
	require.NoError(t, err)
	require.Len(t, res.Approved, 1, "only the finished, settled worktree on a deleted same-root node is approved")
	assert.Equal(t, oldFinishedTree, res.Approved[0].WorktreePath)
	assert.Equal(t, []string{oldFinishedDsp}, res.Approved[0].Dispatches)
	assert.Equal(t, []string{oldFinishedDsp}, res.Approved[0].Accepted)
	assert.Equal(t, []nodeproto.KeptWorktree{
		{WorktreePath: oldOpenTree, Reason: nodeproto.KeepOpenRun},
		{WorktreePath: liveOtherTree, Reason: nodeproto.KeepOtherNode},
		{WorktreePath: diffRootTree, Reason: nodeproto.KeepOtherNode},
		{WorktreePath: sharedTree, Reason: nodeproto.KeepOtherNode},
		{WorktreePath: unsettledTree, Reason: nodeproto.KeepDispatchNotSettled},
	}, res.Kept)
	assert.Contains(t, res.Protected, oldOpenTree.Path,
		"open Run on deleted same-root identity must stay protected")
	assert.Contains(t, res.Protected, unsettledTree.Path,
		"unsettled Dispatch on deleted same-root identity must stay protected")
}
