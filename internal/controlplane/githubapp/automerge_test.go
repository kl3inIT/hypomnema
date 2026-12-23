package githubapp_test

import (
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

// The App's account, by which GitHub says who changed auto-merge.
const appBot = githubapptest.Slug + "[bot]"

// mergeWorld is a pull request no worker made, number 1810 on a branch of kl3inIT/hypomnema, whose repository is
// registered with the auto-merge switch as on says (issue #2510), and whose main requires a check.
type mergeWorld struct {
	*mainWorld
	h      *reviewHost
	number int
}

func newMergeWorld(t *testing.T, on bool) *mergeWorld {
	t.Helper()

	w := newMainApp(t)
	w.withReviewer()
	w.gh.RequireChecks("Required")

	_, err := w.svc.AddRepo(t.Context(), "hypomnema", "kl3inIT/hypomnema", "main", "", "", "", nil, new(on), nil)
	require.NoError(t, err)

	return &mergeWorld{mainWorld: w, h: &reviewHost{heads: map[int]githost.RequestState{}, gh: w.gh}, number: 1810}
}

// push makes head the pull request's, delivered with action, and posts the statuses queued: the new head's pending,
// with its reviewer Task.
func (m *mergeWorld) push(action, head string) orchestration.ReviewStatus {
	m.t.Helper()

	m.gh.Push(head)
	m.h.heads[m.number] = githost.RequestState{
		Status: githost.RequestOpen, Branch: "docs/faster", Head: head, Base: "main",
	}
	m.openPullRequest(action, m.number, "docs/faster", head, "kl3inIT/hypomnema")
	require.NoError(m.t, m.svc.PostReviewStatuses(m.t.Context(), m.h.host(m.app)))

	pending := m.h.last(m.t)
	require.Equal(m.t, githost.StatusPending, pending.State)
	require.Equal(m.t, head, pending.Head)

	return pending
}

// review finishes the reviewer Task of pending with verdict and posts its status.
func (m *mergeWorld) review(pending orchestration.ReviewStatus, verdict string) orchestration.ReviewStatus {
	m.t.Helper()

	m.finishReview(pending.TaskID, "Verdict: "+verdict+"\nHead: "+pending.Head+"\nEvidence: test-verified\n\n"+
		"Findings: none")
	require.NoError(m.t, m.svc.PostReviewStatuses(m.t.Context(), m.h.host(m.app)))

	return m.h.last(m.t)
}

// summary is the App's one summary comment on the pull request.
func (m *mergeWorld) summary() string {
	m.t.Helper()

	comments := m.appComments(m.number)
	require.Len(m.t, comments, 1)

	return comments[0].Body
}

// Scenario (issue #2510, rows 1 to 4): the owner's repository has the switch off, so a pull request no worker made and
// reviewed correct gets its success and nothing else. Once the owner turns it on, the next correct review of the pull
// request's head turns GitHub's auto-merge on for that head, with the App's token, before its status passes it, and
// says so in the summary; GitHub merges it once its required checks pass. A push turns it off before its new head is
// reviewed, and an incorrect review leaves it off. The review's Run waits for the pull request and is told when it
// merges.
func TestAnOutsidePullRequestReviewedCorrectIsAutoMergedWhenItsRepositorySaysSo(t *testing.T) {
	t.Parallel()

	m := newMergeWorld(t, false)

	passed := m.review(m.push("opened", outsideHead), "correct")
	require.Equal(t, githost.StatusSuccess, passed.State)
	assert.Empty(t, m.gh.AutoMerges(), "the switch is off: nothing is asked of GitHub's auto-merge")
	assert.NotContains(t, m.summary(), "Auto-merge")

	_, err := m.svc.AddRepo(t.Context(), "hypomnema", "kl3inIT/hypomnema", "main", "", "", "", nil, new(true), nil)
	require.NoError(t, err)

	pending := m.push("synchronize", outsideNext)
	assert.Empty(t, m.gh.AutoMerges(), "auto-merge was off: nothing to turn off")

	passed = m.review(pending, "correct")
	require.Equal(t, githost.StatusSuccess, passed.State)
	assert.Equal(t, []string{"enable " + outsideNext + " MERGE " + appBot}, m.gh.AutoMerges(),
		"on for the reviewed head, by the App, with a merge commit")
	assert.Equal(t, outsideNext, m.h.armed[len(m.h.armed)-1], "on before the status that passes the head")
	assert.Contains(t, m.summary(), "**Hypomnema review** of `"+outsideNext[:12]+"`: **correct**\n\n"+
		"Auto-merge on at `"+outsideNext+"`: the host merges it once its required checks pass.")

	require.NoError(t, m.svc.PostReviewStatuses(t.Context(), m.h.host(m.app)))
	assert.Len(t, m.gh.AutoMerges(), 1, "turned on once")

	// A push: auto-merge goes off until the new head is reviewed correct, and an incorrect review keeps it off.
	third := strings.Repeat("c", 40)
	pending = m.push("synchronize", third)
	assert.Equal(t, "disable "+appBot, m.gh.AutoMerges()[1])
	assert.Empty(t, m.gh.AutoMerge())

	failed := m.review(pending, "incorrect")
	require.Equal(t, githost.StatusFailure, failed.State)
	assert.Len(t, m.gh.AutoMerges(), 2, "an incorrect head gets no auto-merge")
	assert.NotContains(t, m.summary(), "Auto-merge")

	fourth := strings.Repeat("d", 40)
	review := m.push("synchronize", fourth)
	passed = m.review(review, "correct")
	require.Equal(t, githost.StatusSuccess, passed.State)
	assert.Equal(t, "enable "+fourth+" MERGE "+appBot, m.gh.AutoMerges()[2])

	task, err := m.svc.GetTask(t.Context(), review.TaskID)
	require.NoError(t, err)
	assert.Empty(t, pullRequestStates(t, m.svc, task.RunID))

	require.Equal(t, http.StatusAccepted, m.deliver("pull_request", "merged-1810", []byte(fmt.Sprintf(
		`{"action":"closed","installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},
		"pull_request":{"number":%d,"state":"closed","merged":true,"merge_commit_sha":%q,
		"head":{"sha":%q,"ref":"docs/faster"},"base":{"ref":"main"}}}`, m.number, laterSHA, fourth))))
	assert.Equal(t, []string{"merged"}, pullRequestStates(t, m.svc, task.RunID), "the Run is told it merged")
}

// Scenario (issue #2510, row 3): the switch is on and the review is correct, but auto-merge is not turned on for a
// draft, nor where main requires no check, nor where the repository does not allow auto-merge; the summary says why,
// and the status still passes the head.
func TestAutoMergeIsNotTurnedOnWithoutRequiredChecksOrForADraft(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		set    func(*mergeWorld)
		reason string
	}{
		{"draft", func(m *mergeWorld) { m.gh.SetDraft(true) }, "Auto-merge was not turned on: the pull request is a draft."},
		{"no required check", func(m *mergeWorld) { m.gh.RequireChecks() },
			"Auto-merge was not turned on: no required check on main."},
		{"auto-merge not allowed", func(m *mergeWorld) { m.gh.DisallowAutoMerge() },
			"Auto-merge was not turned on: auto-merge is off in the repository's settings."},
		{"GitHub refuses", func(m *mergeWorld) { m.gh.RefuseAutoMerge("Pull request is in clean status") },
			"Auto-merge was not turned on: GitHub refused it: Pull request is in clean status."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newMergeWorld(t, true)
			tc.set(m)

			pending := m.push("opened", outsideHead)
			st := m.h.heads[m.number]
			st.Draft = m.gh.Draft()
			m.h.heads[m.number] = st

			passed := m.review(pending, "correct")
			require.Equal(t, githost.StatusSuccess, passed.State)
			assert.Empty(t, m.gh.AutoMerge(), "auto-merge stays off")
			assert.Empty(t, m.gh.AutoMerges())
			assert.Contains(t, m.summary(), tc.reason)
		})
	}
}
