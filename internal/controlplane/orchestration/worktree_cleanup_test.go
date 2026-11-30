package orchestration

import (
	"context"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// openRunTree starts a Run with a repository and one implementer Task, which succeeds on the node: its worktree
// is the Run's and the Task's under the node's root.
func openRunTree(t *testing.T) (*world, Task, nodeproto.WorktreePath) {
	t.Helper()
	w := newWorld(t)
	w.s.newID = platform.NewID
	ctx := t.Context()
	run, err := w.s.CreateRun(ctx, NewRun{Objective: "Ship the fix", CreatedBy: "owner", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	w.run = run
	task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix the bug"})[0]
	first := w.schedule()
	require.Len(t, first.Created, 1)
	call := w.accept(w.dispatchOf(first.Created[0]))
	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:123", "session"))
	require.NoError(t, w.finish(call, success("done")))
	return w, task, nodeproto.WorktreePath{RunID: run.ID, TaskID: task.ID, Path: path.Join("/srv/wt", run.ID, task.ID)}
}

func checkOpenRuns(t *testing.T, w *world, tree nodeproto.WorktreePath, openRuns bool,
) ([]nodeproto.CleanupWorktree, []string) {
	t.Helper()
	approved, protected, err := w.s.CheckWorktreeCleanupFor(t.Context(), w.node.ID,
		nodeproto.CleanupCheck{Paths: []nodeproto.WorktreePath{tree}, OpenRuns: openRuns})
	require.NoError(t, err)
	return approved, protected
}

func readsAs(st githost.RequestState) ReadPullRequest {
	return func(context.Context, FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 7}, st, nil
	}
}

// Scenario: issue #1472, section 1 (design test 3), on the control plane. An open Run's worktree whose Task
// succeeded is kept while its pull request is not known, then while it is open; once it merged, the node is told
// to remove it at the merged head, and the worktree is no longer protected in that answer. A node that does not
// apply the rule is never told. A follow-up on the Task keeps it again: its new Dispatch has not settled, and once
// it settles its pull request is not known.
func TestAnOpenRunsWorktreeGoesOnlyAfterItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	w, task, tree := openRunTree(t)
	ctx := t.Context()
	const head = "b5abccde5aee0123456789abcdef0123456789ab"

	approved, protected := checkOpenRuns(t, w, tree, false)
	assert.Empty(t, approved, "a node without the open-Run rule is told nothing of open Runs")
	assert.Contains(t, protected, tree.Path)

	approved, _ = checkOpenRuns(t, w, tree, true)
	assert.Equal(t, []nodeproto.CleanupWorktree{{WorktreePath: tree, Keep: nodeproto.KeepUnknown}}, approved,
		"no pull request found yet")

	require.NoError(t, w.s.FollowPullRequests(ctx, readsAs(githost.RequestState{Status: githost.RequestOpen,
		Head: head}), true))
	approved, _ = checkOpenRuns(t, w, tree, true)
	assert.Equal(t, []nodeproto.CleanupWorktree{{WorktreePath: tree, Keep: nodeproto.KeepUnmerged}}, approved)

	require.NoError(t, w.s.FollowPullRequests(ctx, readsAs(githost.RequestState{Status: githost.RequestMerged,
		Head: head}), true))
	approved, protected = checkOpenRuns(t, w, tree, true)
	require.Len(t, approved, 1)
	assert.Equal(t, head, approved[0].MergedHead)
	assert.True(t, approved[0].HasRepo)
	assert.NotEmpty(t, approved[0].Accepted)
	assert.Empty(t, approved[0].Keep)
	assert.NotContains(t, protected, tree.Path, "the answer that lets it go does not protect it")

	approved, protected = checkOpenRuns(t, w, tree, false)
	assert.Empty(t, approved)
	assert.Contains(t, protected, tree.Path)

	_, err := w.s.FollowUpTask(ctx, task.ID, AddressOwner, "add the tests")
	require.NoError(t, err)
	next := w.schedule()
	require.Len(t, next.Created, 1)
	call := w.accept(w.dispatchOf(next.Created[0]))
	approved, _ = checkOpenRuns(t, w, tree, true)
	assert.Equal(t, []nodeproto.CleanupWorktree{{WorktreePath: tree, Keep: nodeproto.KeepInUse}}, approved)

	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:124", "session"))
	require.NoError(t, w.finish(call, success("tests added")))
	approved, _ = checkOpenRuns(t, w, tree, true)
	assert.Equal(t, []nodeproto.CleanupWorktree{{WorktreePath: tree, Keep: nodeproto.KeepUnknown}}, approved,
		"the merge was of the earlier Dispatch's head")
}

// Scenario: issue #1472, section 1. A pull request closed without a merge keeps the worktree (unmerged); one that
// merged at a head that is not a full commit id keeps it too (unknown).
func TestAnOpenRunsWorktreeStaysForAClosedOrUnclearPullRequest(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name string
		st   githost.RequestState
		want string
	}{
		{"closed without a merge", githost.RequestState{Status: githost.RequestClosed,
			Head: "b5abccde5aee0123456789abcdef0123456789ab"}, nodeproto.KeepUnmerged},
		{"merged at a short head", githost.RequestState{Status: githost.RequestMerged, Head: "b5abccde"},
			nodeproto.KeepUnknown},
		{"merged without a head", githost.RequestState{Status: githost.RequestMerged}, nodeproto.KeepUnknown},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			w, _, tree := openRunTree(t)
			require.NoError(t, w.s.FollowPullRequests(t.Context(), readsAs(scenario.st), true))

			approved, protected := checkOpenRuns(t, w, tree, true)

			assert.Equal(t, []nodeproto.CleanupWorktree{{WorktreePath: tree, Keep: scenario.want}}, approved)
			assert.Contains(t, protected, tree.Path)
		})
	}
}
