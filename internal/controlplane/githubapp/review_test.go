package githubapp_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenario (issue #1801): a broad Task's pull request is followed, a review comes before its merge. GitHub tells the
// App that a workflow run on it completed while its required check still runs: no reviewer Task. Once the check
// passed, the next delivery reads it green and the control plane creates the reviewer Task of that head itself,
// without the coordinator; the same news sent again creates no second one.
func TestAWorkflowRunThatEndsGreenStartsTheReviewOnce(t *testing.T) {
	t.Parallel()

	const head = "bb0eaebac2b5be9cd87746dc05be515f99e96335"

	w := newMainApp(t)
	_, run, author := w.succeededTask(1801)
	w.gh.Push(head)
	w.gh.ReviewStatus("PENDING")

	reviews := func() []string {
		tasks, err := w.svc.ListTasks(t.Context(), run)
		require.NoError(t, err)

		var specs []string

		for _, task := range tasks {
			if task.Profile == "reviewer" {
				specs = append(specs, task.Spec)
			}
		}

		return specs
	}

	require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", "run-1",
		githubapptest.WorkflowRunCompleted(1801, "success")))
	assert.Empty(t, reviews(), "its required check still runs")

	w.gh.Conclude("SUCCESS")

	for i := range 2 {
		require.Equal(t, http.StatusAccepted, w.deliver("workflow_run", fmt.Sprintf("run-%d", i+2),
			githubapptest.WorkflowRunCompleted(1801, "success")))
	}

	specs := reviews()
	require.Len(t, specs, 1, "one reviewer Task for the head")
	assert.True(t, strings.HasPrefix(specs[0],
		"Review pull request: https://github.com/kl3inIT/hypomnema/pull/1801\nHead: "+head+"\n"), specs[0])
	assert.Contains(t, specs[0], "## The spec the change was made from (Task "+author+")\n\nfix the bug")
}

// The signed delivery arrives before the follower has found a PR, and may come from the same App
// account for both a worker and an owner's session. Its assigned branch establishes worker ownership; a branch no
// worker made waits pending too, for a review of its own (issue #2262), never success "no review needed".
func TestGitHubPullRequestDeliveryQueuesTheStatusForItsHead(t *testing.T) {
	t.Parallel()

	const (
		workerHead = "bb0eaebac2b5be9cd87746dc05be515f99e96335"
		ownerHead  = "c0ffee00c2b5be9cd87746dc05be515f99e96335"
		ownerNext  = "d45b955b0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	)

	w := newMainApp(t)
	w.withReviewer()
	_, _, author := w.succeededTask(1801)
	workerBranch := "hyp/" + author
	heads := map[int]githost.RequestState{}
	posted := map[int]orchestration.ReviewStatus{}
	host := orchestration.ReviewStatusHost{
		Read: func(_ context.Context, _ githost.Kind, r githost.Request) (githost.RequestState, error) {
			return heads[r.Number], nil
		},
		Post: func(_ context.Context, status orchestration.ReviewStatus) error {
			posted[status.Request.Number] = status

			return nil
		},
	}

	for _, event := range []struct {
		action, branch, head string
		number               int
		worker               bool
	}{
		{"opened", workerBranch, workerHead, 1801, true},
		{"opened", "docs/update-readme", ownerHead, 1802, false},
		{"synchronize", "docs/update-readme", ownerNext, 1802, false},
	} {
		body := fmt.Sprintf(`{"action":%q,"installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},
			"pull_request":{"number":%d,"state":"open","head":{"sha":%q,"ref":%q,
			"repo":{"full_name":"kl3inIT/hypomnema"}},"base":{"ref":"main"}}}`,
			event.action, event.number, event.head, event.branch)
		w.gh.Push(event.head)
		heads[event.number] = githost.RequestState{Status: githost.RequestOpen, Branch: event.branch, Head: event.head}
		require.Equal(t, http.StatusAccepted, w.deliver("pull_request", event.head, []byte(body)))
		require.NoError(t, w.svc.PostReviewStatuses(t.Context(), host))
		status := posted[event.number]
		assert.Equal(t, event.head, status.Head)
		assert.Equal(t, githost.StatusPending, status.State)
		assert.Equal(t, "waiting for review", status.Description)

		if event.worker {
			assert.Equal(t, author, status.TaskID)

			continue
		}

		review, err := w.svc.GetTask(t.Context(), status.TaskID)
		require.NoError(t, err)
		assert.Equal(t, "reviewer", review.Profile)
	}
}

// Scenario (issue #2830 Part A): opening or pushing to a draft pull request starts no cross-vendor review and queues
// no pending review status; marking it ready (ready_for_review) starts the review gate and, when green, the review.
func TestGitHubDraftPullRequestStartsNoReviewUntilReady(t *testing.T) {
	t.Parallel()

	const (
		workerHead = "bb0eaebac2b5be9cd87746dc05be515f99e96335"
		ownerHead  = "c0ffee00c2b5be9cd87746dc05be515f99e96335"
		ownerNext  = "d45b955b0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	)

	w := newMainApp(t)
	w.withReviewer()
	_, run, author := w.succeededTask(1801)
	workerBranch := "hyp/" + author
	heads := map[int]githost.RequestState{}
	posted := map[int]orchestration.ReviewStatus{}
	host := orchestration.ReviewStatusHost{
		Read: func(_ context.Context, _ githost.Kind, r githost.Request) (githost.RequestState, error) {
			return heads[r.Number], nil
		},
		Post: func(_ context.Context, status orchestration.ReviewStatus) error {
			posted[status.Request.Number] = status

			return nil
		},
	}

	deliver := func(delivery, action, branch, head string, number int, draft bool) {
		body := fmt.Sprintf(`{"action":%q,"installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},
			"pull_request":{"number":%d,"state":"open","draft":%t,"head":{"sha":%q,"ref":%q,
			"repo":{"full_name":"kl3inIT/hypomnema"}},"base":{"ref":"main"}}}`,
			action, number, draft, head, branch)
		if action != "ready_for_review" {
			w.gh.Push(head)
		}
		w.gh.SetDraft(draft)
		heads[number] = githost.RequestState{
			Status: githost.RequestOpen, Draft: draft, Branch: branch, Head: head,
		}
		require.Equal(t, http.StatusAccepted, w.deliver("pull_request", delivery, []byte(body)))
	}

	// Opening and pushing to drafts must neither queue review status nor start outside reviews.
	deliver("draft-open-worker", "opened", workerBranch, workerHead, 1801, true)
	deliver("draft-open-owner", "opened", "feat/draft", ownerHead, 1802, true)
	deliver("draft-push-owner", "synchronize", "feat/draft", ownerNext, 1802, true)
	require.NoError(t, w.svc.PostReviewStatuses(t.Context(), host))
	assert.Empty(t, posted, "draft pull requests queue no review status")

	tasks, err := w.svc.ListTasks(t.Context(), run)
	require.NoError(t, err)
	for _, task := range tasks {
		assert.NotEqual(t, "reviewer", task.Profile, "no reviewer Task for a draft worker PR")
	}

	// Marking the outside PR ready starts its review and queues its pending status.
	deliver("ready-owner", "ready_for_review", "feat/draft", ownerNext, 1802, false)
	require.NoError(t, w.svc.PostReviewStatuses(t.Context(), host))
	status, ok := posted[1802]
	require.True(t, ok, "ready_for_review queues the outside PR's review status")
	assert.Equal(t, ownerNext, status.Head)
	assert.Equal(t, githost.StatusPending, status.State)
	review, err := w.svc.GetTask(t.Context(), status.TaskID)
	require.NoError(t, err)
	assert.Equal(t, "reviewer", review.Profile)

	// Marking the worker PR ready queues its pending status and starts review when its checks are green.
	w.gh.Conclude("SUCCESS")
	deliver("ready-worker", "ready_for_review", workerBranch, workerHead, 1801, false)
	require.NoError(t, w.svc.PostReviewStatuses(t.Context(), host))
	wStatus, ok := posted[1801]
	require.True(t, ok, "ready_for_review queues the worker PR's review status")
	assert.Equal(t, workerHead, wStatus.Head)
	assert.Equal(t, githost.StatusPending, wStatus.State)
	assert.Equal(t, author, wStatus.TaskID)

	tasks, err = w.svc.ListTasks(t.Context(), run)
	require.NoError(t, err)
	reviewerCount := 0
	for _, task := range tasks {
		if task.Profile == "reviewer" {
			reviewerCount++
		}
	}
	assert.Equal(t, 1, reviewerCount, "ready_for_review on a green worker PR starts its review")
}
