package githubapp_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// findingID is the id the hidden marker of a finding's line comment carries (issue #2503, row 2).
var findingID = regexp.MustCompile(`<!-- hypomnema-finding ([0-9a-f]+) -->`)

// idOf is the finding id of the line comment at path among comments.
func idOf(t *testing.T, comments []githubapptest.LineComment, path string) string {
	t.Helper()

	for _, c := range comments {
		if c.Path == path {
			m := findingID.FindStringSubmatch(c.Body)
			require.NotNil(t, m, "the line comment at %s carries its finding's id: %s", path, c.Body)

			return m[1]
		}
	}

	require.Failf(t, "no line comment", "at %s in %v", path, comments)

	return ""
}

// threadAt is the review thread whose first comment carries id.
func threadAt(t *testing.T, threads []githubapptest.Thread, id string) githubapptest.Thread {
	t.Helper()

	for _, th := range threads {
		if strings.Contains(th.Comments[0].Body, "<!-- hypomnema-finding "+id+" -->") {
			return th
		}
	}

	require.Failf(t, "no thread", "for finding %s", id)

	return githubapptest.Thread{}
}

// reviewRound pushes head on pull request number, runs its review to summary and posts it; it gives the reviewer
// Task's spec.
func (w *mainWorld) reviewRound(h *reviewHost, number int, action, head, summary string) string {
	w.t.Helper()

	w.gh.Push(head)
	h.heads[number] = githost.RequestState{Status: githost.RequestOpen, Branch: "docs/faster", Head: head}
	w.openPullRequest(action, number, "docs/faster", head, "kl3inIT/hypomnema")
	require.NoError(w.t, w.svc.PostReviewStatuses(w.t.Context(), h.host(w.app)))

	pending := h.last(w.t)
	require.Equal(w.t, head, pending.Head)
	require.NotEmpty(w.t, pending.TaskID)

	review, err := w.svc.GetTask(w.t.Context(), pending.TaskID)
	require.NoError(w.t, err)

	w.finishReview(review.ID, summary)
	require.NoError(w.t, w.svc.PostReviewStatuses(w.t.Context(), h.host(w.app)))

	return review.Spec
}

// Scenario (issue #2503, rows 1-3): a first review posts a P1, a P2 and a P3 as line comments, each carrying its
// finding's id: row 5, a P3 in the summary only, was dropped, as the replay of #2492 showed it lost the P3's text once
// the summary was edited. The second round's reviewer gets the open findings with their ids,
// and says the P1 is fixed, the P2 still open and the P3 withdrawn, with one new finding. The P1's thread gets a reply
// "Fixed in" and is resolved; nothing new is posted for the P2; the new finding gets one new thread; the summary
// says what became of each.
func TestASecondReviewRoundRepliesToFixedFindingsAndPostsOnlyNewOnes(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	w.withReviewer()

	h := &reviewHost{heads: map[int]githost.RequestState{}}

	w.reviewRound(h, 1810, "opened", outsideHead, "Verdict: incorrect\nHead: "+outsideHead+
		"\nEvidence: test-verified\n\n## Findings\n"+
		"- P1 `internal/x/retry.go:42`: the retry never stops when the context ends.\n"+
		"- P2 `internal/x/log.go:7`: the log line repeats.\n"+
		"- P3 `internal/x/name.go:3`: the name could be shorter.\n")

	reviews := w.gh.Reviews()
	require.Len(t, reviews, 1)
	require.Len(t, reviews[0].Comments, 3, "a P3 gets its line comment too")
	retry, logLine := idOf(t, reviews[0].Comments, "internal/x/retry.go"), idOf(t, reviews[0].Comments,
		"internal/x/log.go")
	assert.NotEqual(t, retry, logLine)

	name := idOf(t, reviews[0].Comments, "internal/x/name.go")

	spec := w.reviewRound(h, 1810, "synchronize", outsideNext, "Verdict: incorrect\nHead: "+outsideNext+
		"\nEvidence: test-verified\n\n## Earlier findings\n"+
		"- `"+retry+"`: fixed "+outsideNext[:12]+"\n"+
		"- `"+logLine+"`: open\n"+
		"- `"+name+"`: withdrawn: the name matches the package's others.\n\n"+
		"## Findings\n- P1 `internal/x/cache.go:9`: the cache never expires.\n")

	for _, id := range []string{retry, logLine, name} {
		assert.Contains(t, spec, "`"+id+"`", "the second round's reviewer gets every open finding's id")
	}

	assert.Contains(t, spec, "`internal/x/retry.go:42`")

	reviews = w.gh.Reviews()
	require.Len(t, reviews, 2)
	require.Len(t, reviews[1].Comments, 1, "only the new finding gets a line comment")
	assert.Equal(t, "internal/x/cache.go", reviews[1].Comments[0].Path)
	assert.Contains(t, reviews[1].Comments[0].Body, "<!-- hypomnema-finding ")

	threads := w.gh.Threads(1810)
	require.Len(t, threads, 4)

	fixed := threadAt(t, threads, retry)
	assert.True(t, fixed.Resolved, "the fixed finding's thread is resolved")
	require.Len(t, fixed.Comments, 2, "with one reply")
	assert.Equal(t, "Bot", fixed.Comments[1].By.Type)
	assert.Contains(t, fixed.Comments[1].Body, "Fixed in `"+outsideNext[:12]+"`")

	withdrawn := threadAt(t, threads, name)
	assert.True(t, withdrawn.Resolved, "the withdrawn finding's thread is resolved")
	require.Len(t, withdrawn.Comments, 2, "with one reply")
	assert.Contains(t, withdrawn.Comments[1].Body, "the name matches the package's others.")

	open := threadAt(t, threads, logLine)
	assert.False(t, open.Resolved, "the open finding's thread stays open")
	assert.Len(t, open.Comments, 1, "and nothing is posted on it")

	summaries := w.appComments(1810)
	require.Len(t, summaries, 1, "the summary is edited in place")
	body := summaries[0].Body
	assert.Contains(t, body, "Fixed: `"+retry+"`")
	assert.Contains(t, body, "Withdrawn: `"+name+"`")
	assert.Contains(t, body, "Still open: `"+logLine+"`")
	assert.Contains(t, body, "New: `")
}

// Scenario (issue #2503, row 4): a person answers in the thread of a finding. The next round says it is fixed: the
// thread is left alone, neither replied to nor resolved, as it is no longer the App's alone.
func TestAThreadWithAPersonsReplyIsLeftAlone(t *testing.T) {
	t.Parallel()

	w := newMainApp(t)
	w.withReviewer()

	h := &reviewHost{heads: map[int]githost.RequestState{}}

	w.reviewRound(h, 1811, "opened", outsideHead, "Verdict: incorrect\nHead: "+outsideHead+
		"\nEvidence: test-verified\n\n## Findings\n- P1 `internal/x/retry.go:42`: the retry never stops.\n")

	reviews := w.gh.Reviews()
	require.Len(t, reviews, 1)
	id := idOf(t, reviews[0].Comments, "internal/x/retry.go")

	threads := w.gh.Threads(1811)
	require.Len(t, threads, 1)
	w.gh.Reply(githubapptest.Person{Login: "kl3inIT", ID: githubapptest.OwnerUserID}, threads[0].Comments[0].ID,
		"It stops: see the select on ctx.Done().")

	w.reviewRound(h, 1811, "synchronize", outsideNext, "Verdict: correct\nHead: "+outsideNext+
		"\nEvidence: test-verified\n\n## Earlier findings\n- `"+id+"`: fixed "+outsideNext+"\n\nFindings: none\n")

	thread := threadAt(t, w.gh.Threads(1811), id)
	assert.False(t, thread.Resolved, "a thread a person answered in is not resolved")
	assert.Len(t, thread.Comments, 2, "and the App does not reply in it")
}
