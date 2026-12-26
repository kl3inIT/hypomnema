package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// reminderItem reads as a P1 finding with a place: only where it stands says that it is none.
const reminderItem = "- P1 `internal/foo.go:12`: evidence missing: phone screenshot."

// Scenario (issue #2976): whatever shape the reviewer gives the reminder, no reader of the summary takes it for a
// finding, and what the review says outside it still counts.
func TestAnEvidenceReminderIsNeverAFinding(t *testing.T) {
	t.Parallel()

	const (
		head   = "Verdict: correct\nHead: " + firstHead + "\nEvidence: test-verified\n\n"
		defect = "- P2 `internal/bar.go:7`: slow on big files."
	)

	for name, c := range map[string]struct {
		summary string
		// found is whether the defect is in the summary, outside the section.
		found bool
	}{
		"last, after findings":              {head + "## Findings\n\n" + defect + "\n\n## Evidence reminder\n\n" + reminderItem, true},
		"no findings heading":               {head + "## Evidence reminder\n\n" + reminderItem, false},
		"no findings heading, a list":       {head + defect + "\n\n## Evidence reminder\n\n" + reminderItem, true},
		"a bold heading":                    {head + "**Findings**\n\n" + defect + "\n\n**Evidence reminder**\n\n" + reminderItem, true},
		"a field":                           {head + "Findings: none\n\nEvidence reminder:\n" + reminderItem, false},
		"a field with its text":             {head + "Evidence reminder: P1 `internal/foo.go:12` evidence missing: phone screenshot.", false},
		"under the findings":                {head + "## Findings\n\n" + defect + "\n\n### Evidence reminder\n\n" + reminderItem, true},
		"a lower heading in it":             {head + "## Evidence reminder\n\n### Screenshots\n\n" + reminderItem, false},
		"a bold line in it":                 {head + "## Evidence reminder\n\n**Screenshots**\n\n" + reminderItem, false},
		"a comment in its code":             {head + "## Evidence reminder\n\n```sh\n# run it\n```\n\n" + reminderItem, false},
		"a findings heading after it":       {head + "## Evidence reminder\n\n" + reminderItem + "\n\n## Findings\n\n" + defect, true},
		"a lower findings heading":          {head + "## Evidence reminder\n\n" + reminderItem + "\n\n### Findings\n\n" + defect, true},
		"a findings field after it":         {head + "## Evidence reminder\n\n" + reminderItem + "\n\nFindings:\n" + defect, true},
		"bold findings after it":            {head + "## Evidence reminder\n\n" + reminderItem + "\n\n**Follow-ups**\n" + defect, true},
		"another heading after it":          {head + "## Evidence reminder\n\n" + reminderItem + "\n\n## Notes\n\n" + defect, true},
		"a bold reminder ends at bold":      {head + "**Evidence reminder**\n\n" + reminderItem + "\n\n**Follow-ups**\n\n" + defect, true},
		"a bold reminder ends at a heading": {head + "**Evidence reminder**\n\n" + reminderItem + "\n\n### Findings\n\n" + defect, true},
		"a field reminder ends at a field":  {head + "Evidence reminder:\n" + reminderItem + "\n\nFindings: " + defect[2:], true},
		"Windows line ends":                 {strings.ReplaceAll(head+"## Evidence reminder\n\n"+reminderItem, "\n", "\r\n"), false},
		"a heading that says more":          {head + "## Evidence reminder (does not block)\n\n" + reminderItem, false},
		"a bold findings field after":       {head + "## Evidence reminder\n\n" + reminderItem + "\n\n**Findings:** " + defect[2:], true},
		"two of them":                       {head + "## Evidence reminder\n\n" + reminderItem + "\n\n## Evidence reminder\n\n" + reminderItem, false},
		"in a fence that never closes":      {head + "```\nout\n\n## Evidence reminder\n\n" + reminderItem, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rest, reminder := splitReminder(c.summary)
			assert.Contains(t, reminder, "phone screenshot")
			assert.NotContains(t, rest, "phone screenshot")
			assert.NotContains(t, strings.ToLower(rest), "evidence reminder")
			assert.Equal(t, reminder, EvidenceReminder(c.summary))

			var places []string
			for _, f := range reviewFindings(c.summary) {
				places = append(places, f.Path)
			}

			assert.NotContains(t, unplacedFindings(c.summary), "phone screenshot")
			assert.NotContains(t, firstFinding(c.summary), "phone screenshot")
			assert.NotContains(t, reviewReason(c.summary), "reminder")
			assert.False(t, fixRoundExpectedBodyUpdate(false, "", c.summary),
				"the reminder alone does not make a fix round owe a body update")

			if c.found {
				assert.Equal(t, []string{"internal/bar.go"}, places)
			} else {
				assert.Empty(t, places)
			}
		})
	}
}

// Scenario (issue #2976): a status that stands in the reminder settles no earlier finding, one after it does.
func TestAnEvidenceReminderSettlesNoEarlierFinding(t *testing.T) {
	t.Parallel()

	open := map[string]*trackedFinding{"0123abcd": {}, "4567abcd": {}}
	got := findingStatuses("## Evidence reminder\n\n- `0123abcd`: withdrawn: a reminder now\n\n"+
		"### Earlier findings\n\n- `4567abcd`: withdrawn: a reminder now", open)

	require.Len(t, got, 1)
	assert.Equal(t, "4567abcd", got[0].id)
}

// Scenario (issue #2976): a summary with no reminder, or one that says there is none, is read as it always was.
func TestASummaryWithoutAnEvidenceReminderIsUnchanged(t *testing.T) {
	t.Parallel()

	for _, summary := range []string{
		"", fixFinding, "Verdict: correct\r\n\r\n## Findings\r\n\r\nNone.\r\n",
		"## Findings\n\n- P2 `a.go:1`: the evidence reminder is not cut.\n- Evidence reminder: a list item here\n",
		"## Execution\n\n```\n## Evidence reminder\n```\n\n## Findings\n\n- P1 `a.go:1`: wrong.",
	} {
		rest, reminder := splitReminder(summary)
		assert.Equal(t, summary, rest)
		assert.Empty(t, reminder)
	}

	for _, none := range []string{"", "None.", "- Nothing missing", "N/A"} {
		assert.Empty(t, EvidenceReminder("Verdict: correct\n\n## Evidence reminder\n\n"+none), none)
	}

	assert.NotEmpty(t, EvidenceReminder("## Evidence reminder\n\nNothing shows the phone layout."))
}

// Scenario (issue #2976): a GitLab merge request shows the reminder in the review's note, apart from the findings: no
// open finding, no thread, nothing in the ledger. Without one the note is what it was.
func TestAGitLabNoteShowsTheEvidenceReminder(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	w.reviewMR("one", "correct", statusHead, "## Findings\n\nNone.\n\n## Evidence reminder\n\n"+reminderItem+
		"\n- Ask @kim, <b>now</b>.")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, 1)
	assert.Equal(t, strings.TrimSpace(`<!-- hypomnema-review -->
**Automated review** of `+"`"+short(statusHead)+"`"+`

No serious problems found.

**Evidence missing from the description (a reminder, not a problem in the code)**

`+reminderItem+`
- Ask @`+zeroWidthSpace+`kim, &lt;b>now&lt;/b>.

---

This note is written automatically and updated after each new review.`), g.notes[0].Body)
	assert.Empty(t, w.findingIDs())
}

const correctWithReminder = "Verdict: correct\nHead: " + firstHead + "\nEvidence: test-verified\n\n## Findings\n\n" +
	"None.\n\n## Evidence reminder\n\n" + reminderItem

// Scenario (issue #2976): a correct review with a reminder. The author reads it in the message or Task it gets anyway:
// the auto-merge follow-up, the Task that fixes a red head, and, with auto-merge on, the follow-up about a red check
// or a conflict. A review without one leaves each of them as it is, byte for byte.
func TestTheAuthorsNextStepCarriesTheEvidenceReminder(t *testing.T) {
	t.Parallel()

	red := func(autoMerge bool) githost.RequestState {
		st := green(firstHead, "")
		st.AutoMerge, st.Failed = autoMerge, []string{"Required"}

		return st
	}
	conflict := green(firstHead, "")
	conflict.AutoMerge, conflict.Conflict = true, true

	followUp := func(w *reviewWorld, author Task) string {
		sent := w.followUps(author.ID)
		require.Len(t, sent, 1)

		return sent[0].Note
	}
	fixTask := func(w *reviewWorld, author Task) string {
		tasks := w.continuations(author.ID)
		require.Len(t, tasks, 1)

		return tasks[0].Spec
	}

	for name, c := range map[string]struct {
		pr   githost.RequestState
		read func(w *reviewWorld, author Task) string
	}{
		"auto-merge off, green":   {green(firstHead, ""), followUp},
		"auto-merge off, red":     {red(false), fixTask},
		"auto-merge on, red":      {red(true), followUp},
		"auto-merge on, conflict": {conflict, followUp},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			said := map[bool]string{}

			for _, with := range []bool{true, false} {
				summary := correctWithReminder
				if !with {
					summary, _, _ = strings.Cut(summary, "\n\n## Evidence reminder")
				}

				w := newReviewWorld(t)
				author := w.author("narrow", "Fix it.")
				w.verdict(firstHead, summary)
				w.advance(time.Second)
				w.pr = c.pr
				w.follow()

				said[with] = c.read(w, author)
			}

			const section = "\n\n## Evidence reminder\n\nThe review found this missing from the pull request's " +
				"Verification section. It blocks nothing: add to the body with `publish_pr_body` what you have or can " +
				"run now, say there what you cannot get or attach, such as a picture, and go on with the step above. " +
				"It holds neither auto-merge nor `finish`. Never push a commit for it: a new head needs a new review." +
				"\n\n" + reminderItem

			assert.NotContains(t, said[false], "reminder")
			require.Contains(t, said[true], section)
			assert.Equal(t, said[false], strings.Replace(said[true], section, "", 1))
		})
	}
}

// Scenario (issue #2976): a review of an older head left a reminder, and the author's newer head has no verdict: its
// message does not carry what the older review said.
func TestAnotherHeadsEvidenceReminderIsNotCarried(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	w.verdict(firstHead, correctWithReminder)
	w.pr = green(secondHead, "")
	w.pr.AutoMerge, w.pr.Failed = true, []string{"Required"}
	w.follow()

	sent := w.followUps(author.ID)
	require.Len(t, sent, 1)
	assert.NotContains(t, sent[0].Note, "reminder")
}

// Scenario (issue #2976): the reviewer put a real defect under the reminder by mistake. The verdict holds: the fix
// round still gets the whole review, and the status on GitHub names the review instead of the reminder.
func TestADefectUnderTheEvidenceReminderStillGetsItsFixRound(t *testing.T) {
	t.Parallel()

	const misplaced = "Verdict: incorrect\nHead: " + firstHead + "\n\n## Evidence reminder\n\n" +
		"- P1 `internal/push/retry.go:42`: the retry doubles the request."

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	review := w.verdict(firstHead, misplaced)
	w.pr = green(firstHead, "")
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1)
	assert.Contains(t, fixes[0].Spec, "## Findings (review Task "+review.ID+")\n\n"+misplaced)
	assert.Empty(t, w.followUps(author.ID), "no auto-merge is asked for")

	row, err := w.s.read().GetTask(t.Context(), review.ID)
	require.NoError(t, err)

	state, description := reviewStatusOf(githost.GitHub, "incorrect", row)
	assert.Equal(t, githost.StatusFailure, state)
	assert.Equal(t, "incorrect: see review Task "+review.ID, description)
}

// Scenario (issue #2976, PR #3002 review): an incorrect review also listed a reminder, and auto-merge is on with a red
// check. The follow-up about the check carries the reminder and says that the verdict holds; the fix round still gets
// the whole review once the author's answer leaves the head as it was.
func TestAnIncorrectReviewsEvidenceReminderGoesWithTheRedFollowUp(t *testing.T) {
	t.Parallel()

	const section = "\n\n## Evidence reminder\n\nThe review of this head is `incorrect`, and nothing here changes that: " +
		"what it found wrong still blocks. "

	said := map[bool]string{}

	for _, with := range []bool{true, false} {
		w := newReviewWorld(t)
		author := w.author("narrow", "Fix it.")
		summary := fixFinding
		if with {
			summary += "\n\n## Evidence reminder\n\n" + reminderItem
		}

		w.verdict(firstHead, summary)
		w.pr = green(firstHead, "")
		w.pr.AutoMerge, w.pr.Failed = true, []string{"Required"}
		w.follow()

		sent := w.followUps(author.ID)
		require.Len(t, sent, 1)
		said[with] = sent[0].Note
		assert.Empty(t, w.continuations(author.ID), "the red check comes first")

		next, err := w.create(author.ID, DispatchSpec{Continue: true})
		require.NoError(t, err)
		require.NoError(t, w.finish(w.begin(next.ID), withPR(success("The check was broken on main."), startedPR)))
		w.pr.Failed = nil
		w.advance(time.Minute)
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		assert.Contains(t, fixes[0].Spec, summary)
	}

	assert.NotContains(t, said[false], "reminder")
	require.Contains(t, said[true], section)
	assert.Contains(t, said[true], reminderItem)

	rest, _, _ := strings.Cut(said[true], "\n\n## Evidence reminder")
	assert.Equal(t, said[false], rest)
}

// Scenario (issue #2976, PR #3002 review): a follow-up on the review Task ends without a verdict before the note is
// posted. The note still shows the reminder of the review it is about.
func TestAGitLabNoteKeepsTheReminderOfItsReview(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	review := w.reviewMR("one", "correct", statusHead, "## Evidence reminder\n\n"+reminderItem)

	w.advance(time.Second)
	_, err := w.s.FollowUpTask(t.Context(), review.ID, AddressCoordinator, "Which widths did you look at?")
	require.NoError(t, err)

	next, err := w.create(review.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	require.NoError(t, w.finish(w.begin(next.ID), success("At 390 and 1280 pixels.")))
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, 1)
	assert.Contains(t, g.notes[0].Body, reminderItem)
}
