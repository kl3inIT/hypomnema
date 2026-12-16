package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// offerOfTask is the offer a node is sent for the Task's queued Dispatch.
func (w *world) offerOfTask(taskID string) Offer {
	w.t.Helper()

	d := w.dispatch(taskID)

	pending, err := w.s.NodePending(w.t.Context(), w.node.ID)
	require.NoError(w.t, err)

	for _, o := range pending.Offers {
		if o.DispatchID == d.ID {
			return o
		}
	}

	w.t.Fatalf("no offer for dispatch %s", d.ID)

	return Offer{}
}

func (w *world) branchHello(nodeID string, supports bool) {
	w.t.Helper()

	require.NoError(w.t, w.s.NodeHello(w.t.Context(), nodeID, Hello{
		WorktreeRoot: "/srv/wt", TaskBranches: supports,
		Runtimes: []RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}},
	}))
}

func TestOnlyNodesThatReportTaskBranchesTakeBranchTasks(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	run, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = run
	parent := w.tasks(NewTask{Ref: "parent", Spec: "parent"})[0]
	require.NoError(t, w.s.CancelTask(ctx, parent.ID, AddressOwner))
	tasks := w.tasks(
		NewTask{Ref: "plain", Spec: "plain"},
		NewTask{Ref: "continue", Spec: "continue", Continues: parent.ID},
		NewTask{Ref: "stacked", Spec: "stacked", StartFrom: "hyp/" + parent.ID, PRBase: PRBaseRunBase},
	)
	assert.Equal(t, map[string]string{"plain": w.node.ID}, w.placed(w.schedule().Created))
	for _, task := range tasks[1:] {
		assert.Equal(t, ReasonNoNode, w.task(task.ID).WaitingReason)
		_, err := w.create(task.ID, w.spec())
		require.ErrorIs(t, err, ErrUnavailable)
		require.ErrorContains(t, err, "does not support Task branch settings")
	}

	capable := w.addNode("node_capable", 4, "claude")
	w.branchHello(capable.ID, true)
	created := w.schedule().Created
	require.Len(t, created, 2)
	assert.Equal(t, map[string]string{"continue": capable.ID, "stacked": capable.ID}, w.placed(created))
	pending, err := w.s.NodePending(ctx, capable.ID)
	require.NoError(t, err)
	assert.Len(t, pending.Offers, 2)

	w.branchHello(capable.ID, false)
	pending, err = w.s.NodePending(ctx, capable.ID)
	require.NoError(t, err)
	assert.Empty(t, pending.Offers, "a node reconnecting without support is not offered already queued branch Tasks")
	dispatch := w.dispatchOf(created[0])
	_, err = w.s.AcceptDispatch(ctx, NodeCall{NodeID: capable.ID, DispatchID: dispatch.ID, RequestID: "downgraded"})
	require.ErrorIs(t, err, ErrConflict, "a stale offer cannot be accepted after the hello without support")
}

// Scenario (issue #690, case a): pull request #873's author Task was canceled in a Run that has since finished, so it
// takes no follow-up. A Task of a new Run of the same repository continues it: it starts from and pushes to that
// Task's branch, so the pull request keeps its number and reviews. While it is unfinished no other Task may push to
// that branch, nor one of another repository continue it; its push is recorded for its own Run.
func TestATaskContinuesTheBranchOfATaskOfAFinishedRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	old, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = old
	earlier := w.tasks(NewTask{Ref: "impl", Spec: "implement #867"})[0]
	require.NoError(t, w.s.CancelTask(ctx, earlier.ID, AddressOwner))
	require.NoError(t, w.s.FinishRun(ctx, old.ID))

	fresh, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = fresh
	branch := "hyp/" + earlier.ID

	fix := w.tasks(NewTask{Ref: "fix", Spec: "fix the review's findings", Continues: earlier.ID})[0]
	assert.Equal(t, [4]string{earlier.ID, branch, branch, ""}, [4]string{fix.Continues, fix.PushBranch, fix.StartFrom,
		fix.PRBase}, "it starts from and pushes to the earlier Task's branch; a new pull request would target the base")

	_, err = w.s.CreateTasks(ctx, fresh.ID, []NewTask{{Ref: "again", Spec: "x", Continues: earlier.ID}})
	require.ErrorIs(t, err, ErrConflict, "two unfinished Tasks would push to one branch")
	require.ErrorContains(t, err, fix.ID)
	_, err = w.s.CreateTasks(ctx, fresh.ID, []NewTask{{Ref: "chain", Spec: "x", Continues: fix.ID}})
	require.ErrorIs(t, err, ErrConflict, "a Task that continues fix pushes to the same branch")

	other, err := w.runOn("kl3inIT/vadan", "")
	require.NoError(t, err)
	_, err = w.s.CreateTasks(ctx, other.ID, []NewTask{{Ref: "x", Spec: "x", Continues: earlier.ID}})
	require.ErrorIs(t, err, ErrConflict, "another repository's branch")
	_, err = w.s.CreateTasks(ctx, fresh.ID, []NewTask{{Ref: "x", Spec: "x", Continues: "tsk_none"}})
	require.ErrorIs(t, err, ErrNotFound)
	_, err = w.s.CreateTasks(ctx, fresh.ID, []NewTask{{Ref: "x", Spec: "x", Continues: earlier.ID, StartFrom: "main"}})
	require.ErrorIs(t, err, ErrInvalid, "a continued branch is where it starts")
	_, err = w.s.CreateTasks(ctx, w.runNoRepo().ID, []NewTask{{Ref: "x", Spec: "x", Continues: earlier.ID}})
	require.ErrorIs(t, err, ErrInvalid, "a Run without a repository has no branch")

	offer := w.offerOfTask(fix.ID)
	assert.Equal(t, [3]string{branch, branch, ""}, [3]string{offer.PushBranch, offer.StartFrom, offer.PRBase})
	assert.Equal(t, DefaultBase, offer.Base)

	call := w.accept(w.dispatchOf(offer.DispatchID))
	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:1", "sess_1"))
	sha := "0123456789012345678901234567890123456789"
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, w.again(call), PublishedHead{Branch: "hyp/" + fix.ID, SHA: sha}),
		ErrConflict, "a continuing Task cannot claim its own local branch as Run evidence")
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, w.again(call), PublishedHead{Branch: "hyp/other", SHA: sha}),
		ErrConflict)
	require.NoError(t, w.s.RecordPublishedHead(ctx, w.again(call), PublishedHead{Branch: branch, SHA: sha}))
	heads, err := w.s.ListPublishedHeads(ctx, fresh.ID)
	require.NoError(t, err)
	assert.Equal(t, []PublishedHead{{Branch: branch, SHA: sha}}, heads,
		"the push is this Run's evidence for the pull request it updated")
	require.NoError(t, w.finish(call, success("pushed to #873")))

	next := w.tasks(NewTask{Ref: "next", Spec: "one more round", Continues: fix.ID})[0]
	assert.Equal(t, branch, next.PushBranch, "once fix is done, a Task that continues it pushes to the same branch")
}

// runNoRepo is a Run with no repository.
func (w *world) runNoRepo() Run {
	w.t.Helper()

	return newRun(w.t, w.s)
}

// Scenario (issue #690, case b): stacked work. A Task starts from its parent's branch and opens its pull request
// against it, or against the Run's base when the coordinator says so; a named branch works the same. A branch name
// git would refuse, or one read as an option, never reaches a node.
func TestAStackedTaskStartsFromItsParentsBranch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	run, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = run

	parent := w.tasks(NewTask{Ref: "api", Spec: "the endpoint"})[0]
	branch := "hyp/" + parent.ID

	created := w.tasks(
		NewTask{Ref: "stacked", Spec: "the page", StartFrom: branch, DependsOn: []string{parent.ID}},
		NewTask{Ref: "on-main", Spec: "the docs", StartFrom: branch, PRBase: PRBaseRunBase},
		NewTask{Ref: "release", Spec: "the backport", StartFrom: "release/2.0", PRBase: PRBaseStartFrom},
		NewTask{Ref: "base", Spec: "plain", StartFrom: DefaultBase},
	)
	stacked, onMain, release, plain := created[0], created[1], created[2], created[3]

	assert.Equal(t, [3]string{"", branch, branch}, [3]string{stacked.PushBranch, stacked.StartFrom, stacked.PRBase})
	assert.Equal(t, [2]string{branch, ""}, [2]string{onMain.StartFrom, onMain.PRBase})
	assert.Equal(t, [2]string{"release/2.0", "release/2.0"}, [2]string{release.StartFrom, release.PRBase})
	assert.Equal(t, [2]string{"", ""}, [2]string{plain.StartFrom, plain.PRBase}, "the Run's base is the default")

	for _, bad := range []NewTask{
		{StartFrom: "-c"}, {StartFrom: "a..b"}, {StartFrom: "a b"}, {StartFrom: "x.lock"}, {StartFrom: "a/"},
		{StartFrom: "a:b"}, {StartFrom: ".hidden"}, {StartFrom: "a@{1}"},
		{StartFrom: "/topic"}, {StartFrom: "HEAD"},
		{PRBase: PRBaseRunBase}, {StartFrom: "main2", PRBase: "elsewhere"},
	} {
		bad.Ref, bad.Spec = "bad", "x"
		_, err := w.s.CreateTasks(ctx, run.ID, []NewTask{bad})
		require.ErrorIs(t, err, ErrInvalid, "%+v", bad)
	}

	_, err = w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "x", Spec: "x", StartFrom: "hyp/tsk_none"}})
	require.ErrorIs(t, err, ErrNotFound, "hyp/ names a Task's branch")

	// The parent is done; a fix Task continues its branch, and a Task stacked on the parent's branch then starts
	// from the branch the parent's pull request is on.
	w.succeed(parent.ID, "PR #1")
	fix := w.tasks(NewTask{Ref: "fix", Spec: "fix", Continues: parent.ID})[0]
	child := w.tasks(NewTask{Ref: "child", Spec: "more", StartFrom: "hyp/" + fix.ID})[0]
	assert.Equal(t, branch, child.StartFrom)

	offer := w.offerOfTask(onMain.ID)
	assert.Equal(t, [3]string{"", branch, ""}, [3]string{offer.PushBranch, offer.StartFrom, offer.PRBase})
}

// Scenario (issue #2663): the coordinator asks for a review of a stacked pull request by hand, naming its author Task.
// The branch the author's pull request was opened against may be gone: once the parent merged and its branch was
// deleted, the host retargeted the pull request. So the review is refused until the coordinator names the pull
// request's current target as start_from, and a named one wins over the author's; a review of a pull request on the
// Run's base keeps the default.
func TestAReviewMadeByHandOfAStackedPullRequestNamesItsCurrentBase(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)

	run, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = run

	parent := w.tasks(NewTask{Ref: "api", Spec: "the endpoint"})[0]
	branch := "hyp/" + parent.ID
	stacked := w.tasks(NewTask{Ref: "page", Spec: "the page", StartFrom: branch})[0]
	require.Equal(t, branch, stacked.PRBase)
	w.succeed(parent.ID, "PR #1")
	w.succeed(stacked.ID, "PR #2")

	review := func(ref, of string) NewTask {
		return NewTask{Ref: ref, Profile: "reviewer", Kind: "narrow", ReviewOf: of, Spec: "review"}
	}

	_, err = w.s.CreateTasks(t.Context(), w.run.ID, []NewTask{review("review-page", stacked.ID)})
	require.ErrorIs(t, err, ErrInvalid, "the author's base may have been retargeted")
	require.ErrorContains(t, err, "start_from")

	stillStacked := review("review-stacked", stacked.ID)
	stillStacked.StartFrom = branch
	retargeted := review("review-retargeted", stacked.ID)
	retargeted.StartFrom, retargeted.PRBase = branch, PRBaseRunBase
	created := w.tasks(stillStacked, retargeted, review("review-api", parent.ID))
	assert.Equal(t, [3]string{branch, "", ""},
		[3]string{created[0].PRBase, created[1].PRBase, created[2].PRBase})
}

// Scenario (issue #690): while a Task continues another's branch, the other's worker takes no follow-up and a failed
// one is not reopened: both would push to the same branch at once.
func TestTheTaskWhoseBranchIsContinuedWaits(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	run, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = run

	tasks := w.tasks(NewTask{Ref: "done", Spec: "a"}, NewTask{Ref: "failed", Spec: "b"})
	done, failed := tasks[0].ID, tasks[1].ID
	w.succeed(done, "PR #1")
	w.failForGood(failed)

	w.tasks(NewTask{Ref: "fix-done", Spec: "x", Continues: done}, NewTask{Ref: "fix-failed", Spec: "y", Continues: failed})

	_, err = w.s.FollowUpTask(ctx, done, AddressCoordinator, "more")
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "hyp/"+done)
	require.ErrorIs(t, w.s.ReopenTask(ctx, failed, false), ErrConflict)
}

// Scenario (issue #2663): a review of a stacked pull request carries the request's target as its PRBase, so it needs a
// node that supports Task branches, as its author's Task did; a node without support is never offered it.
func TestAStackedPullRequestReviewWaitsForANodeWithTaskBranches(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	w.run = run

	review := NewTask{Ref: "review", Spec: "review", reviewBase: "hyp/parent"}
	task := w.tasks(review)[0]
	require.Equal(t, "hyp/parent", task.PRBase)

	assert.Empty(t, w.schedule().Created, "the only node reports no Task branch support")
	assert.Equal(t, ReasonNoNode, w.task(task.ID).WaitingReason)

	capable := w.addNode("node_capable", 4, "claude")
	w.branchHello(capable.ID, true)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, map[string]string{"review": capable.ID}, w.placed(created))
}
