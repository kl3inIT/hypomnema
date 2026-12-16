package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The scenarios of issue #2370: an author Task succeeded with auto-merge off (a review comes first), and its pull
// request then conflicts or fails a required check. No review starts on a red head and no verdict comes, so the
// control plane itself makes one Task continuing the author's per head, and wakes the coordinator to know it
// (PRs #2352, #2281 and #2340 sat 9 to 12 hours).

// red is the pull request open at head with its required check Required failed.
func red(head string) githost.RequestState {
	st := green(head, "")
	st.Failed, st.Failing = []string{"Required"}, []string{"Required"}

	return st
}

// drainWakes marks what the coordinator was woken about so far as read.
func (w *reviewWorld) drainWakes() {
	w.t.Helper()

	_, err := w.s.WakeChats(w.t.Context())
	require.NoError(w.t, err)
	require.NoError(w.t, w.s.MarkDelivered(w.t.Context(), w.chat, 1<<40))
}

func TestARedPullRequestWithoutAutoMergeGetsOneTaskContinuingItsAuthor(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		pr   func(head string) githost.RequestState
		says []string
	}{
		"conflicting": {
			pr: func(head string) githost.RequestState {
				st := green(head, "")
				st.Conflict = true

				return st
			},
			says: []string{"conflicts with its base at " + firstHead[:12],
				"Merge the base into your branch, resolve the conflict keeping the intent of both sides"},
		},
		"a required check failed": {
			pr: red,
			says: []string{"The required checks of pull request " + startedPR + " failed at " + firstHead[:12] +
				": Required.", "Fix a failure your diff causes; a failure outside your diff gets one rerun and an issue"},
		},
		"a required check canceled": {
			pr: func(head string) githost.RequestState {
				st := red(head)
				st.Canceled = []string{"Changes"}

				return st
			},
			says: []string{"failed at " + firstHead[:12] + ": Required.", "were canceled: Changes.",
				"Rerun them once", "If one is canceled or fails again, it counts as failed",
				"Fix a failure your diff causes; a failure outside your diff gets one rerun and an issue"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			author := w.author("narrow", "Fix the duplicate retry; preserve the response shape.")
			w.drainWakes()

			w.pr = c.pr(firstHead)
			w.follow()

			fixes := w.continuations(author.ID)
			require.Len(t, fixes, 1, "one Task continuing the author")
			fix := fixes[0]
			assert.Equal(t, "implementer", fix.Profile)
			assert.Equal(t, "narrow", fix.Kind)
			assert.Equal(t, TaskReady, fix.Status)
			assert.Contains(t, fix.Spec, "Pull request: "+startedPR+"\nHead: "+firstHead)

			for _, s := range c.says {
				assert.Contains(t, fix.Spec, s)
			}

			assert.Contains(t, fix.Spec, "do not turn on auto-merge", "auto-merge stays off before review")
			assert.Contains(t, fix.Spec, "Fix the duplicate retry; preserve the response shape.",
				"the spec the change was made from")
			assert.Empty(t, w.followUps(author.ID))
			assert.Equal(t, TaskSucceeded, w.task(author.ID).Status)
			assert.Empty(t, w.reviews(), "a red head gets no review")

			wakes := undeliveredWakes(t, w.world, w.chat)
			require.Len(t, wakes, 1, "the coordinator is woken")
			assert.Contains(t, wakes[0], startedPR)
			assert.Contains(t, wakes[0], "created Task "+fix.ID+", continuing task "+author.ID)
			assert.Contains(t, wakes[0], "Keep the Run open")

			// One step per head: a second read, a restart, or the Task canceled by the owner makes none again.
			w.follow()
			w.followWith(w.restarted())
			require.NoError(t, w.s.CancelTask(t.Context(), fix.ID, AddressOwner))
			w.follow()
			assert.Len(t, w.continuations(author.ID), 1, "one step per head")

			// A new push is a new head, which gets its own step.
			w.advance(time.Minute)
			w.pr = c.pr(secondHead)
			w.follow()
			assert.Len(t, w.continuations(author.ID), 2, "a new head gets its step")
		})
	}
}

// Scenario (issue #2370): while another Task pushes to the branch, a merged or closed pull request, a draft, or one
// with auto-merge on (the settling follow-up's, issue #1053) gets no Task continuing the author.
func TestARedPullRequestGetsNoContinuationWhenItIsNotTheStepsToTake(t *testing.T) {
	t.Parallel()

	for name, pr := range map[string]func() githost.RequestState{
		"merged": func() githost.RequestState {
			st := red(firstHead)
			st.Status, st.Conflict = githost.RequestMerged, true

			return st
		},
		"closed": func() githost.RequestState {
			st := red(firstHead)
			st.Status, st.Conflict = githost.RequestClosed, true

			return st
		},
		"draft": func() githost.RequestState {
			st := red(firstHead)
			st.Draft = true

			return st
		},
		"auto-merge on": func() githost.RequestState {
			st := red(firstHead)
			st.AutoMerge = true

			return st
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			author := w.author("narrow", "Fix it.")
			w.pr = pr()
			w.follow()
			assert.Empty(t, w.continuations(author.ID))
		})
	}

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	w.tasks(NewTask{Ref: "more", Profile: "implementer", Kind: "narrow", Continues: author.ID, Spec: "Add a test."})
	w.pr = red(firstHead)
	w.follow()
	assert.Len(t, w.continuations(author.ID), 1, "only the coordinator's, which pushes to the branch")
}

// Scenario (issue #2370, #871): three review rounds ended incorrect, and a later head conflicts. The control plane
// makes no Task: the owner decides. The coordinator is woken once for that head.
func TestARedPullRequestAtTheReviewRoundLimitGetsNoTask(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")

	for _, head := range []string{firstHead, secondHead, thirdHead} {
		w.advance(time.Minute)
		w.verdict(head, "Verdict: incorrect\nHead: "+head+"\n[P1] the retry doubles.")
	}

	w.drainWakes()

	w.pr = red(fourthHead)
	w.pr.Conflict = true
	w.follow()
	w.follow()
	assert.Empty(t, w.continuations(author.ID), "no Task at the limit")

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "review round limit")
	assert.Contains(t, wakes[0], fourthHead[:12])
}

// Scenario (issue #2370): an incorrect verdict of the head read is the fix round's (issue #2091), which also merges the
// base: a conflicting head gets that one Task only.
func TestAnIncorrectVerdictOfARedHeadGetsTheFixRoundOnly(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	w.verdict(firstHead, fixFinding)
	w.pr = red(firstHead)
	w.pr.Conflict = true
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	assert.Contains(t, fixes[0].Spec, "Fix the findings of review Task")
}

// Scenario (issue #2370; #2278 case 4): the pull request comes from a contributor's fork. The Task continuing the
// author starts from and pushes to the fork's head branch, as the fix round does (issues #2371, #2391).
func TestARedForkPullRequestGetsATaskOnTheForksBranch(t *testing.T) {
	t.Parallel()

	const (
		forkRepo   = "nhuxuanviet/hypomnema"
		forkBranch = "hyp/tsk_5h23ktr6lla2kb5zpommc4o6iy"
	)

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Update the fork's pull request.")

	w.pr = red(firstHead)
	w.pr.Branch, w.pr.HeadRepo = forkBranch, forkRepo
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	assert.Equal(t, forkBranch, fixes[0].StartFrom)
	assert.Equal(t, forkBranch, fixes[0].PushBranch)
	assert.Equal(t, forkRepo, fixes[0].PushRepo)
}
