package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The scenarios of issue #2091: after a review the control plane sends the fix round of an incorrect verdict and the
// auto-merge follow-up of a correct green one, and it re-wakes the coordinator about a question left unanswered.

const fixFinding = "Verdict: incorrect\nHead: " + firstHead + "\n[P1] the retry still doubles the request."

// followWith runs the follower's minute pass of s over the pull request as it is now: w.follow for a Service made
// again on the same database, as after a restart.
func (w *reviewWorld) followWith(s *Service) {
	w.t.Helper()

	read := func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
		require.True(w.t, ok)
		r.Repo = f.Repo

		return r, w.pr, nil
	}
	require.NoError(w.t, s.FollowPullRequests(w.t.Context(), read, true))
}

// restarted is a new Service on the world's database and clock, as the control plane after a restart.
func (w *reviewWorld) restarted() *Service {
	n := 0

	return New(w.db, w.clock, func(prefix string) string {
		n++

		return fmt.Sprintf("%s_r%04d", prefix, n)
	})
}

// continuations are the Tasks of the Run that continue the Task id.
func (w *reviewWorld) continuations(id string) []Task {
	w.t.Helper()

	tasks, err := w.s.ListTasks(w.t.Context(), w.run.ID)
	require.NoError(w.t, err)

	var out []Task

	for _, t := range tasks {
		if t.Continues == id {
			out = append(out, t)
		}
	}

	return out
}

// verdict is a review of the pull request at head, as the coordinator creates one, ended with summary.
func (w *reviewWorld) verdict(head, summary string) Task {
	w.t.Helper()

	review := w.coordinatorReview(head)
	finishReview(w.world, review.ID, summary, nil)

	return review
}

func (w *reviewWorld) followUps(id string) []FollowUp {
	w.t.Helper()

	f, err := w.s.ListFollowUps(w.t.Context(), id)
	require.NoError(w.t, err)

	return f
}

// Scenario (issue #2091; MemoryOS #996 waited 101 h): a review finds the pull request incorrect. The next read of
// its head creates exactly one fix Task, continuing the author's, with the findings word for word, the head they are
// of and the standing rules, and wakes the coordinator to know it. A second read, a restart, or the fix Task canceled
// by the owner never makes another for that head; no auto-merge follow-up is sent.
func TestAnIncorrectVerdictGetsOneFixRoundContinuingTheAuthor(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix the duplicate retry; preserve the response shape.")
	review := w.verdict(firstHead, fixFinding)
	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))

	w.pr = green(firstHead, "")
	w.follow()

	fixes := w.continuations(author.ID)
	require.Len(t, fixes, 1, "one fix round")
	fix := fixes[0]
	assert.Equal(t, "implementer", fix.Profile)
	assert.Equal(t, "narrow", fix.Kind)
	assert.Equal(t, w.run.ID, fix.RunID)
	assert.Equal(t, TaskReady, fix.Status)
	assert.Contains(t, fix.Spec, "Pull request: "+startedPR+"\nHead: "+firstHead)
	assert.Contains(t, fix.Spec, "## Findings (review Task "+review.ID+")\n\n"+fixFinding)
	assert.Contains(t, fix.Spec, "Fix every P1 finding")
	assert.Contains(t, fix.Spec, "Of the P2 and P3 findings, fix those worth fixing in this same round")
	assert.Contains(t, fix.Spec, "why you left the others")
	assert.Contains(t, fix.Spec, "Do not merge")
	assert.Contains(t, fix.Spec, "Fix the duplicate retry; preserve the response shape.",
		"the spec the change was made from")
	assert.Empty(t, w.followUps(author.ID), "an incorrect verdict never asks for auto-merge")

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "created fix Task "+fix.ID)
	assert.Contains(t, wakes[0], "Nothing to do")

	w.follow()
	w.followWith(w.restarted())
	assert.Len(t, w.continuations(author.ID), 1, "a second read and a restart add none")

	require.NoError(t, w.s.CancelTask(t.Context(), fix.ID, AddressOwner))
	w.follow()
	w.followWith(w.restarted())
	assert.Len(t, w.continuations(author.ID), 1, "a canceled fix round is not made again for that head")
}

// Scenario (issue #2091, #871): three rounds ended incorrect. The owner's Inbox holds the review limit item, and the
// control plane creates no fix round: only the owner decides.
func TestAtTheReviewRoundLimitNoFixRoundIsCreated(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")

	for _, head := range []string{firstHead, secondHead, thirdHead} {
		w.advance(time.Minute)
		w.verdict(head, "Verdict: incorrect\nHead: "+head+"\n[P1] the retry doubles.")
	}

	w.pr = green(thirdHead, "")
	w.follow()
	assert.Empty(t, w.continuations(author.ID), "no fix round at the limit")

	items, err := w.s.read().OpenReviewStallTodosOfRun(t.Context(), w.run.ID)
	require.NoError(t, err)
	require.Len(t, items, 1, "the owner's review limit item only")
	assert.Equal(t, "Review limit reached: kl3inIT/hypomnema#1760", items[0].Title)
	assert.Equal(t, "date", items[0].DueKind)
	assert.Equal(t, w.clock.Now().UTC().Format(time.DateOnly), items[0].DueDate.String)
	assert.Equal(t, "UTC", items[0].DueZone.String)
}

// Scenario (issue #2091): the coordinator sent the fix round itself before the control plane read the head. A Task of
// the Run already works on the pull request, so the control plane adds none.
func TestAFixRoundTheCoordinatorStartedIsNotDuplicated(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	w.verdict(firstHead, fixFinding)
	w.tasks(NewTask{Ref: "fix", Profile: "implementer", Kind: "narrow", Continues: author.ID, Spec: fixFinding})

	w.pr = green(firstHead, "")
	w.follow()
	assert.Len(t, w.continuations(author.ID), 1, "only the coordinator's")

	w2 := newReviewWorld(t)
	author2 := w2.author("narrow", "Fix it.")
	w2.verdict(firstHead, fixFinding)
	_, err := w2.s.FollowUpTask(t.Context(), author2.ID, AddressCoordinator, fixFinding)
	require.NoError(t, err)

	w2.pr = green(firstHead, "")
	w2.follow()
	assert.Empty(t, w2.continuations(author2.ID), "the author already works on it")
}

// Scenario (issue #2091; hypomnema #2006 sat 12 h after a correct verdict): a correct verdict at a green head
// without auto-merge sends the author one follow-up to turn auto-merge on, and wakes the coordinator to know it. A
// head with a red or pending check, or with auto-merge on, gets none, and a correct verdict never makes a fix round.
func TestACorrectGreenHeadWithoutAutoMergeGetsOneFollowUp(t *testing.T) {
	t.Parallel()

	correct := "Verdict: correct\nHead: " + firstHead + "\nEvidence: test-verified"

	for name, pr := range map[string]func() githost.RequestState{
		"red": func() githost.RequestState {
			st := green(firstHead, "")
			st.Failing = []string{"Required"}

			return st
		},
		"pending": func() githost.RequestState {
			st := green(firstHead, "")
			st.Pending = []string{"Required"}

			return st
		},
		"auto-merge on": func() githost.RequestState {
			st := green(firstHead, "")
			st.AutoMerge = true

			return st
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			author := w.author("narrow", "Fix it.")
			w.verdict(firstHead, correct)
			w.pr = pr()
			w.follow()
			assert.Empty(t, w.followUps(author.ID))
			assert.Equal(t, TaskSucceeded, w.task(author.ID).Status)
		})
	}

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	review := w.verdict(firstHead, correct)
	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))

	w.pr = green(firstHead, "")
	w.follow()

	sent := w.followUps(author.ID)
	require.Len(t, sent, 1, "one follow-up")
	assert.Contains(t, sent[0].Note, "Review Task "+review.ID+" found your pull request "+startedPR+" correct at head "+
		firstHead[:12])
	assert.Contains(t, sent[0].Note, "turn on auto-merge")
	assert.Equal(t, TaskReady, w.task(author.ID).Status)
	assert.Empty(t, w.continuations(author.ID), "a correct verdict never makes a fix round")

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0], "sent its worker follow-up "+sent[0].ID)

	// The author ends its follow-up without turning auto-merge on: the head keeps its one follow-up, after a restart
	// too.
	_, c := w.start(author.ID)
	require.NoError(t, w.finish(c, withPR(success("The repository lacks a required check."), startedPR)))
	w.follow()
	w.followWith(w.restarted())
	assert.Len(t, w.followUps(author.ID), 1, "one follow-up per head")
}

// coordinatorGate stops the author's worker at a Gate to the coordinator, and returns the question.
func (w *reviewWorld) coordinatorGate() string {
	w.t.Helper()

	task := w.tasks(NewTask{Ref: "ask", Profile: "implementer", Kind: "narrow", Spec: "Pick the library."})[0]
	_, c := w.start(task.ID)
	gate := libraryChoice(AddressCoordinator)
	require.NoError(w.t, w.finish(c, Outcome{Gate: &gate, Result: Result{Summary: "Two libraries fit."}}))

	open, err := w.s.ListQuestions(w.t.Context(), QuestionFilter{TaskID: task.ID})
	require.NoError(w.t, err)
	require.Len(w.t, open, 1)

	return open[0].ID
}

func (w *reviewWorld) reap(s *Service) {
	w.t.Helper()

	_, err := s.Reap(w.t.Context())
	require.NoError(w.t, err)
}

// Scenario (issue #2091; 7 of 154 questions waited over an hour): a question to the coordinator left unanswered for
// an hour wakes the coordinator once more; an hour after that it is forwarded to the owner, whose Inbox then holds
// it. Each happens once, a restart included; an answered question gets neither.
func TestAnUnansweredQuestionWakesTheCoordinatorOnceThenGoesToTheOwner(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	id := w.coordinatorGate()
	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))

	before, err := w.s.InboxNeedsYou(t.Context())
	require.NoError(t, err)

	w.advance(time.Hour - time.Second)
	w.reap(w.s)
	assert.Empty(t, undeliveredWakes(t, w.world, w.chat), "not an hour yet")

	w.advance(time.Second)
	w.reap(w.s)
	w.reap(w.restarted())
	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1, "one re-wake")
	assert.Contains(t, wakes[0], "question "+id)
	assert.Contains(t, wakes[0], "an hour")
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))
	assert.Equal(t, AddressCoordinator, w.question(id).AddressedTo)

	w.advance(time.Hour - time.Second)
	w.reap(w.s)
	assert.Equal(t, AddressCoordinator, w.question(id).AddressedTo, "not the second hour yet")

	w.advance(time.Second)
	w.reap(w.s)
	w.reap(w.restarted())
	assert.Equal(t, AddressOwner, w.question(id).AddressedTo, "forwarded to the owner")
	assert.Equal(t, QuestionOpen, w.question(id).Status)

	after, err := w.s.InboxNeedsYou(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before+1, after, "one item in the owner's Inbox")
	assert.Empty(t, undeliveredWakes(t, w.world, w.chat), "no further re-wake")

	answered := newReviewWorld(t)
	q := answered.coordinatorGate()
	answered.advance(30 * time.Minute)
	_, err = answered.s.AnswerQuestion(t.Context(), q, AddressCoordinator, Answer{Option: choice(0)})
	require.NoError(t, err)
	_, err = answered.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, answered.s.MarkDelivered(t.Context(), answered.chat, 1<<40))

	answered.advance(3 * time.Hour)
	answered.reap(answered.s)
	answered.advance(3 * time.Hour)
	answered.reap(answered.s)
	assert.Empty(t, undeliveredWakes(t, answered.world, answered.chat), "an answered question wakes nobody")
	assert.Equal(t, AddressCoordinator, answered.question(q).AddressedTo)
}

// Scenario (review round 1 of PR #2098, P1 1): the author's spec forbids auto-merge. Its correct green head still
// gets the follow-up, but the follow-up asks for auto-merge only if the spec permits it, as the review reference's
// step 5 does, and tells a worker whose spec says not to turn it on to leave it off: never "turn it on now".
func TestTheAutoMergeFollowUpKeepsTheSpecsCondition(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.\n\nDo not merge, and do not turn on auto-merge.")
	w.verdict(firstHead, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified")
	w.pr = green(firstHead, "")
	w.follow()

	sent := w.followUps(author.ID)
	require.Len(t, sent, 1)
	assert.Contains(t, sent[0].Note, "if your spec permits it")
	assert.Contains(t, sent[0].Note, "says not to turn on auto-merge")
	assert.NotContains(t, sent[0].Note, "turn on auto-merge now")
}

// Scenario (review round 1 of PR #2098, P1 2): head A was found incorrect, the author pushed head B, and B's review
// found it correct; then A's review, sent a follow-up to review A again (the review reference's step 6), ended
// later. The newest verdict of the pull request is A's, but B is the head read: B's correct verdict still gets its
// one auto-merge follow-up, after a restart too.
func TestALateReviewOfAnOlderHeadKeepsTheCurrentHeadsStep(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	older := w.verdict(firstHead, fixFinding)

	w.advance(time.Minute)
	w.verdict(secondHead, "Verdict: correct\nHead: "+secondHead+"\nEvidence: test-verified")

	w.advance(time.Minute)
	_, err := w.s.FollowUpTask(t.Context(), older.ID, AddressCoordinator, "The author answered; review it again.")
	require.NoError(t, err)
	finishReview(w.world, older.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified", nil)

	w.pr = green(secondHead, "")
	w.followWith(w.restarted())
	w.follow()
	assert.Len(t, w.followUps(author.ID), 1, "the head read keeps its own verdict's step")
}

// fakeGitHubPR answers GitHub GraphQL pull request reads and empty branch-PR lookups for a single pull request,
// including cross-repository (contributor fork) pull requests (issue #2278, case 4).
type fakeGitHubPR struct {
	head     string
	branch   string
	headRepo string
}

func (g *fakeGitHubPR) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		// Branch lookup: GET /repos/:owner/:repo/pulls?head=...&state=open -> none on the Task's own branch.
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader("[]")),
		}, nil
	}

	pr := map[string]any{
		"state":       "OPEN",
		"mergeable":   "MERGEABLE",
		"headRefOid":  g.head,
		"headRefName": g.branch,
		"baseRefName": "main",
		"commits": map[string]any{
			"nodes": []map[string]any{{
				"commit": map[string]any{
					"statusCheckRollup": map[string]any{
						"contexts": map[string]any{
							"nodes": []map[string]any{{
								"__typename":  "CheckRun",
								"name":        "Required",
								"status":      "COMPLETED",
								"conclusion":  "SUCCESS",
								"completedAt": t0.UTC().Format(time.RFC3339),
								"isRequired":  true,
							}},
						},
					},
				},
			}},
		},
	}
	if g.headRepo != "" {
		pr["headRepository"] = map[string]any{"nameWithOwner": g.headRepo}
	}

	body, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": pr,
			},
		},
	})
	if err != nil {
		return nil, err
	}

	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(string(body))),
	}, nil
}

// Scenario (issue #2278, case 4; PR #2251): an author Task without continues pushes to another branch — either a
// worker-named branch of the Run's repository or a contributor fork's branch — and its followed pull request gets an
// incorrect verdict below the limit. The automatic fix round must start on and push back to the pull request's real
// head branch (in the fork's repository when it is a fork), never on hyp/<author>. A normal author whose pull request
// head is its own branch keeps today's behavior.
func TestFixRoundStartsOnRealPullRequestHeadBranch(t *testing.T) {
	t.Parallel()

	t.Run("same-repo worker-named branch", func(t *testing.T) {
		t.Parallel()

		const workerBranch = "docs/bi-design"

		w := newGitLabWorld(t)
		mr := mrURL(cdpRepo, 43)
		w.host.set(cdpRepo, 43, fakeMR{branch: workerBranch, head: firstHead, state: "opened", pipeline: "success"})

		author := w.tasks(NewTask{Ref: "bi", Profile: "implementer", Kind: "narrow", Spec: "Write the BI design."})[0]
		_, c := w.start(author.ID)
		require.NoError(t, w.finish(c, withPR(success("Opened MR !43 on docs/bi-design."), mr)))

		review := w.tasks(NewTask{
			Ref: "review", Profile: "reviewer", Kind: "narrow",
			Spec: "Review pull request: " + mr + "\nHead: " + firstHead,
		})[0]
		finishReview(w.world, review.ID, fixFinding, nil)

		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		fix := fixes[0]
		assert.Equal(t, workerBranch, fix.StartFrom, "fix round starts on the MR's real source branch")
		assert.Equal(t, workerBranch, fix.PushBranch, "fix round pushes back to the MR's real source branch")
		assert.Empty(t, fix.PushRepo, "same-repo MR keeps the Run's repository")
		assert.NotEqual(t, TaskPushBranch(author.ID, ""), fix.StartFrom)
		assert.NotEqual(t, TaskPushBranch(author.ID, ""), fix.PushBranch)

		// While the fix round is unfinished, another read of the author's MR sees it pushing to workerBranch and
		// starts neither another fix round nor a review on a newer head.
		w.host.set(cdpRepo, 43, fakeMR{branch: workerBranch, head: secondHead, state: "opened", pipeline: "success"})
		w.follow()
		assert.Len(t, w.continuations(author.ID), 1, "no duplicate fix round while the fix Task is open")
		assert.Equal(t, 0, w.reviewsOf(mr, secondHead), "author's read yields while the fix Task pushes to workerBranch")
	})

	t.Run("contributor fork branch", func(t *testing.T) {
		t.Parallel()

		const (
			forkRepo   = "nhuxuanviet/hypomnema"
			forkBranch = "hyp/tsk_5h23ktr6lla2kb5zpommc4o6iy"
			forkPR     = "https://github.com/kl3inIT/hypomnema/pull/2251"
		)

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)
		gh := &fakeGitHubPR{head: firstHead, branch: forkBranch, headRepo: forkRepo}
		client := &http.Client{Transport: gh}
		followGH := func() {
			read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
				return githost.FindRequest(ctx, client, f.Kind, f.Repo, f.Branch, f.Hint, "gh-token")
			}
			require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))
		}

		author := w.tasks(NewTask{Ref: "fork-fix", Profile: "implementer", Kind: "narrow", Spec: "Update fork PR #2251."})[0]
		_, c := w.start(author.ID)
		require.NoError(t, w.finish(c, withPR(success("Pushed to contributor fork PR #2251."), forkPR)))

		review := w.tasks(NewTask{
			Ref: "review", Profile: "reviewer", Kind: "narrow",
			Spec: "Review pull request: " + forkPR + "\nHead: " + firstHead,
		})[0]
		finishReview(w.world, review.ID, fixFinding, nil)

		followGH()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		fix := fixes[0]
		assert.Equal(t, forkBranch, fix.StartFrom, "fix round starts on the fork PR's real head branch")
		assert.Equal(t, forkBranch, fix.PushBranch, "fix round pushes back to the fork PR's real head branch")
		assert.Equal(t, forkRepo, fix.PushRepo, "fix round targets the fork repository")
		assert.NotEqual(t, TaskPushBranch(author.ID, ""), fix.StartFrom)
		assert.NotEqual(t, TaskPushBranch(author.ID, ""), fix.PushBranch)

		offer := w.offerOfTask(fix.ID)
		assert.Equal(t, "kl3inIT/hypomnema", offer.Repo)
		assert.Equal(t, forkRepo, offer.PushRepo, "offer carries the fork repository to the node")
		assert.Equal(t, forkBranch, offer.StartFrom)
		assert.Equal(t, forkBranch, offer.PushBranch)

		// The fix round starts; a read of author's PR begins before fix pushes secondHead to forkBranch and is
		// then canceled. Because the push on forkBranch happened after f.readAt, pushedSinceRead treats the read as
		// stale and starts no review of the stale head.
		fc := w.accept(Dispatch{ID: offer.DispatchID, NodeID: w.node.ID})
		require.NoError(t, w.s.ReportStarted(t.Context(), w.again(fc), "pid:42@1", "sess_fork"))
		pushed := false
		staleRead := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
			r, st, err := githost.FindRequest(ctx, client, f.Kind, f.Repo, f.Branch, f.Hint, "gh-token")
			if !pushed {
				pushed = true
				w.advance(time.Minute)
				pushCall := fc
				pushCall.RequestID = "req_push_fork_branch"
				require.NoError(t, w.s.RecordPublishedHead(ctx, pushCall, PublishedHead{Branch: forkBranch, SHA: secondHead}))
				require.NoError(t, w.s.CancelTask(ctx, fix.ID, AddressOwner))
			}
			st.Head = thirdHead

			return r, st, err
		}
		require.NoError(t, w.s.FollowPullRequests(t.Context(), staleRead, true))
		assert.Len(t, w.reviews(), 1, "a stale read of author after a push to forkBranch starts no review")
	})

	t.Run("normal author on its own branch", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("narrow", "Fix the retry.")
		ownBranch := TaskPushBranch(author.ID, "")
		w.verdict(firstHead, fixFinding)

		w.pr = green(firstHead, "")
		w.pr.Branch = ownBranch
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "one fix round")
		assert.Equal(t, ownBranch, fixes[0].StartFrom)
		assert.Equal(t, ownBranch, fixes[0].PushBranch)
		assert.Empty(t, fixes[0].PushRepo)
	})

	t.Run("same branch name on another repo does not block or mark stale", func(t *testing.T) {
		t.Parallel()

		const sharedBranch = "fix/shared-branch"

		w := newReviewWorld(t)
		w.branchHello(w.node.ID, true)

		// Author in the main repo (kl3inIT/hypomnema) opened a PR from sharedBranch.
		author := w.author("narrow", "Fix in main repo.")
		w.verdict(firstHead, fixFinding)

		// Another open Run on a different repository has an active Task pushing to the exact same branch name.
		otherRun, err := w.s.CreateRun(t.Context(), NewRun{
			Objective: "Work in other repo", CreatedBy: "owner", Repo: "other/repo", Base: "main",
		})
		require.NoError(t, err)
		otherTasks, err := w.s.CreateTasks(t.Context(), otherRun.ID, []NewTask{
			{Ref: "other", Profile: "implementer", Kind: "narrow", Spec: "Work in other repo."},
		})
		require.NoError(t, err)
		_, err = w.db.ExecContext(t.Context(), `UPDATE tasks SET push_branch = ? WHERE id = ?`,
			sharedBranch, otherTasks[0].ID)
		require.NoError(t, err)

		// The other repo's Task is actively running and even pushes to sharedBranch after author's read begins.
		_, otherCall := w.start(otherTasks[0].ID)

		w.pr = green(firstHead, "")
		w.pr.Branch = sharedBranch
		w.pr.HeadRepo = "kl3inIT/hypomnema"

		readAndPushOther := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
			w.advance(time.Minute)
			pushCall := otherCall
			pushCall.RequestID = "req_push_other_repo"
			require.NoError(t, w.s.RecordPublishedHead(ctx, pushCall, PublishedHead{Branch: sharedBranch, SHA: secondHead}))

			return *f.Hint, w.pr, nil
		}
		require.NoError(t, w.s.FollowPullRequests(t.Context(), readAndPushOther, true))

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1, "active task and push on another repo with the same branch name must not block fix round")
		assert.Equal(t, sharedBranch, fixes[0].PushBranch)
	})
}
