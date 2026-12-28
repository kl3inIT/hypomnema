package orchestration

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

const reviewPR = "https://github.com/owner/repo/pull/840"
const reviewSpec = "Review pull request: " + reviewPR + "\n\nReview the change."

func TestReviewWithNoWorkLeftWakesItsCoordinatorOnce(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		verdict, mergeable, state, checks string
	}{
		{"incorrect", "MERGEABLE", "BLOCKED", "FAILING"},
		{"correct", "CONFLICTING", "DIRTY", "PASSING"},
	} {
		t.Run(scenario.verdict, func(t *testing.T) {
			t.Parallel()

			world := newWorld(t)
			ctx := t.Context()
			chat, err := world.s.CreateChat(ctx, "", "Review a PR")
			require.NoError(t, err)
			world.run, err = world.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
			require.NoError(t, err)
			review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewPR + "\n\nReview the change."})[0]
			finishReview(world, review.ID, "**Verdict:** `"+scenario.verdict+"`\nMergeable: "+scenario.mergeable+
				"\nMerge state: "+scenario.state+"\nChecks: "+scenario.checks+"\nFindings: test regression", nil)

			run, err := world.s.GetRun(ctx, world.run.ID)
			require.NoError(t, err)
			require.NotNil(t, run.ReviewStall)
			assert.Equal(t, &ReviewStall{
				TaskID: review.ID, PullRequest: "https://github.com/owner/repo/pull/840", Verdict: scenario.verdict,
				Mergeable: scenario.mergeable, MergeState: scenario.state, Checks: scenario.checks,
			}, run.ReviewStall)

			added, err := world.s.WakeChats(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, added)
			added, err = world.s.WakeChats(ctx)
			require.NoError(t, err)
			assert.Zero(t, added)
			wakes, err := world.s.Undelivered(ctx, chat.ID)
			require.NoError(t, err)
			require.Len(t, wakes, 1)
			assert.Contains(t, wakes[0].Text, scenario.verdict+" on https://github.com/owner/repo/pull/840")
			assert.Contains(t, wakes[0].Text, "mergeable: "+scenario.mergeable+", merge state: "+scenario.state+
				", required checks: "+scenario.checks)

			fix := world.tasks(NewTask{Ref: "fix", Spec: "Fix the PR"})[0]
			run, err = world.s.GetRun(ctx, world.run.ID)
			require.NoError(t, err)
			assert.Nil(t, run.ReviewStall, "adding a Task clears the stall")
			world.succeed(fix.ID, "Updated the PR")
			run, err = world.s.GetRun(ctx, world.run.ID)
			require.NoError(t, err)
			assert.Nil(t, run.ReviewStall, "a historical stall does not reappear")
		})
	}
}

func TestReviewLimitReportsToTheOwnerInbox(t *testing.T) {
	t.Parallel()

	for _, resolution := range []string{"new work", "merge webhook", "merge poll", "finished", "handed to Bot"} {
		t.Run(resolution, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ctx := t.Context()
			chat, err := w.s.CreateChat(ctx, "", "Review a PR")
			require.NoError(t, err)
			w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review a PR", CreatedBy: "pi", ChatID: chat.ID})
			require.NoError(t, err)

			blockers := "- [P1] Retry drops the original row.\n- [P0] Cancel clears **all** pending work."
			if resolution == "merge poll" {
				blockers += "\n" + strings.Repeat("Affected records include this row.\n", 600)
			}
			headOf := func(round int) string { return fmt.Sprintf("%08x%032x", round, round) }
			review := func(t *testing.T, round int, spec, head string) {
				t.Helper()
				task := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: spec})[0]
				finishReview(w, task.ID, "Verdict: incorrect\nHead: "+head+"\n\nFindings:\n"+blockers,
					[]Evidence{{Kind: "pull_request", Ref: reviewPR}})
				run, err := w.s.GetRun(t.Context(), w.run.ID)
				require.NoError(t, err)
				require.NotNil(t, run.ReviewStall)
				assert.Equal(t, round >= 3, run.ReviewStall.WaitingForOwner)
				assert.Equal(t, reviewPR, run.ReviewStall.PullRequest)
				assert.Equal(t, "UNKNOWN", run.ReviewStall.Checks)
				assert.Equal(t, RunOpen, run.Status)
			}

			for index, spec := range []string{
				"Earlier PR: https://github.com/owner/repo/pull/827\n\nReview the PR " + reviewPR,
				reviewSpec, reviewSpec,
			} {
				review(t, index+1, spec, headOf(index+1))
				if index < 2 {
					page, err := w.s.Inbox().List(ctx, inboxstore.Filter{WithClosed: true}, "", 10)
					require.NoError(t, err)
					assert.Empty(t, page.Items)
				}
			}

			report := func(round int) inboxstore.Todo {
				page, err := w.s.Inbox().List(ctx, inboxstore.Filter{NeedsYou: true}, "", 10)
				require.NoError(t, err)
				require.Len(t, page.Items, 1)
				item := page.Items[0]
				assert.Equal(t, inboxstore.Open, item.State)
				assert.Equal(t, inboxstore.Me, item.Assignee.Kind)
				assert.True(t, item.ReplyToCoordinator)
				assert.Equal(t, inboxstore.FromChat, item.Source.Kind)
				assert.Equal(t, chat.ID, item.Source.ID)
				for _, text := range []string{reviewPR, headOf(round), "Verdict: incorrect", blockers, chat.ID,
					"recommendation follows", "one more round", "merge as is and open an issue for the rest", "stop"} {
					assert.Contains(t, item.Notes, text)
				}

				return item
			}

			item := report(3)
			if resolution == "merge poll" {
				detail, err := w.s.Inbox().Get(ctx, item.ID)
				require.NoError(t, err)
				assert.Contains(t, detail.Notes, blockers)
				require.Len(t, detail.Events, 1, "the long review belongs in the body, without a synthetic comment")
			}
			_, err = w.s.WakeChats(ctx)
			require.NoError(t, err)
			_, err = w.s.WakeChats(ctx)
			require.NoError(t, err)
			assert.Equal(t, item.ID, report(3).ID)
			if resolution == "new work" {
				assert.NotContains(t, item.Notes, "Fix the remaining blockers in one more round before merging.")
				wakes, err := w.s.Undelivered(ctx, chat.ID)
				require.NoError(t, err)
				require.NotEmpty(t, wakes)
				assert.Contains(t, wakes[len(wakes)-1].Text, item.ID)
				assert.Contains(t, wakes[len(wakes)-1].Text, "inbox_comment")

				coordinator := inboxstore.Actor{Kind: inboxstore.Bot, ID: chat.Bot}
				const recommendation = "Recommendation: Stop. The retry change is superseded."
				unrelated, err := w.s.CreateChat(ctx, chat.Bot, "Unrelated")
				require.NoError(t, err)
				_, err = w.s.Inbox().CommentWith(ctx, coordinator, item.ID, recommendation,
					inboxstore.Attached{From: unrelated.ID})
				require.ErrorIs(t, err, ErrForbidden)

				_, err = w.s.Inbox().CommentWith(ctx, coordinator, item.ID, recommendation,
					inboxstore.Attached{From: chat.ID})
				require.NoError(t, err)

				const reply = "one more round, focused on retry"
				commented, err := w.s.Inbox().CommentWith(ctx, inboxstore.Actor{Kind: inboxstore.Owner},
					item.ID, reply, inboxstore.Attached{})
				require.NoError(t, err)
				require.Len(t, commented.Events, 3)
				assert.Equal(t, coordinator, commented.Events[1].Actor)
				assert.JSONEq(t, `{"text":"`+recommendation+`"}`, string(commented.Events[1].After))
				wakes, err = w.s.Undelivered(ctx, chat.ID)
				require.NoError(t, err)
				assert.Len(t, wakes, 4, "only the owner's reply adds a wake")
				assert.Contains(t, wakes[len(wakes)-1].Text, reply)
			}
			all, err := w.s.Inbox().List(ctx, inboxstore.Filter{WithClosed: true}, "", 10)
			require.NoError(t, err)
			require.Len(t, all.Items, 1)

			questions, err := w.s.ListQuestions(ctx, QuestionFilter{})
			require.NoError(t, err)
			assert.Empty(t, questions)

			request := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "owner/repo"}, Number: 840}
			switch resolution {
			case "new work":
				fix := w.tasks(NewTask{Ref: "fix", Spec: "Fix the blockers"})[0]
				w.succeed(fix.ID, "Updated the PR")
			case "merge webhook":
				_, err = w.s.SettleClosedPullRequest(ctx, request, githost.RequestState{Status: githost.RequestMerged})
				require.NoError(t, err)
			case "merge poll":
				require.NoError(t, w.s.FollowPullRequests(ctx, func(_ context.Context, f FollowedRequest) (
					githost.Request, githost.RequestState, error,
				) {
					require.NotNil(t, f.Hint)
					assert.Equal(t, request, *f.Hint)
					return request, githost.RequestState{Status: githost.RequestMerged}, nil
				}, true))
			case "finished":
				require.NoError(t, w.s.FinishRun(ctx, w.run.ID))
			case "handed to Bot":
				_, err := w.s.Inbox().HandWith(ctx, inboxstore.Change{
					Actor: inboxstore.Actor{Kind: inboxstore.Owner}, ID: item.ID, Revision: item.Revision,
				}, chat.Bot, inboxstore.HandInput{Prompt: "Track this separately"})
				require.NoError(t, err)
				require.NoError(t, w.s.FinishRun(ctx, w.run.ID))
			}

			closed, err := w.s.Inbox().Get(ctx, item.ID)
			require.NoError(t, err)
			if resolution == "handed to Bot" {
				assert.Equal(t, inboxstore.Open, closed.State)
				assert.Equal(t, inboxstore.Assignee{Kind: inboxstore.ABot, Name: chat.Bot}, closed.Assignee)
				assert.False(t, closed.ReplyToCoordinator)
				return
			}
			assert.True(t, inboxstore.Closed(closed.State))
			assert.False(t, closed.ReplyToCoordinator)

			if resolution == "new work" {
				review(t, 3, reviewSpec, headOf(3)[:8])
				all, err := w.s.Inbox().List(ctx, inboxstore.Filter{WithClosed: true}, "", 10)
				require.NoError(t, err)
				require.Len(t, all.Items, 1, "another report of the same commit does not create a second item")
				assert.True(t, inboxstore.Closed(all.Items[0].State))

				review(t, 4, reviewSpec, headOf(4))
				assert.NotEqual(t, item.ID, report(4).ID)
				for range 2 {
					review(t, 5, reviewSpec, "")
				}
				history, err := w.s.Inbox().List(ctx, inboxstore.Filter{WithClosed: true}, "", 10)
				require.NoError(t, err)
				assert.Len(t, history.Items, 4, "each headless stall gets its own report")
				require.NoError(t, w.s.FinishRun(ctx, w.run.ID))
			}
			if resolution == "new work" || resolution == "finished" {
				run, err := w.s.GetRun(ctx, w.run.ID)
				require.NoError(t, err)
				assert.Nil(t, run.ReviewStall)
			}
		})
	}
}

func TestReviewDoesNotStallRunWithQueuedWork(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	review := world.tasks(
		NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec},
		NewTask{Ref: "next", Spec: "Next step", DependsOn: []string{"review"}},
	)[0]
	finishReview(world, review.ID, "Verdict: incorrect", nil)
	run, err := world.s.GetRun(t.Context(), world.run.ID)
	require.NoError(t, err)
	assert.Nil(t, run.ReviewStall)
}

func TestReviewStallOnRegisteredGitLabHost(t *testing.T) {
	t.Parallel()

	const pr = "https://gitlab.company.example/team/app/-/merge_requests/25"
	world := newWorld(t)
	ctx := t.Context()
	_, err := world.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)
	chat, err := world.s.CreateChat(ctx, "", "Review a GitLab MR")
	require.NoError(t, err)
	world.run, err = world.s.CreateRun(ctx, NewRun{Objective: "Review a GitLab MR", CreatedBy: "pi", ChatID: chat.ID,
		Repo: "https://gitlab.company.example/team/app"})
	require.NoError(t, err)
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: "Review the merge request (" + pr + ")."})[0]
	finishReview(world, review.ID, "Verdict: correct\nMerge state: DIRTY\nMergeable: CONFLICTING\nChecks: PASSING", nil)

	run, err := world.s.GetRun(ctx, world.run.ID)
	require.NoError(t, err)
	require.NotNil(t, run.ReviewStall)
	assert.Equal(t, "CONFLICTING", run.ReviewStall.Mergeable)
	assert.Equal(t, pr, run.ReviewStall.PullRequest)
	_, err = world.s.WakeChats(ctx)
	require.NoError(t, err)
	wakes, err := world.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, wakes, 1)
	assert.Contains(t, wakes[0].Text, "correct on "+pr)
	assert.Contains(t, wakes[0].Text, "mergeable: CONFLICTING")
}

// A review's verdict is recorded on the pull request its Task was given, whatever its result names (issue #2932).
// The head stays the result's. A spec without a `Review pull request:` line gives the one specReviewTarget reads in it;
// naming several without saying which, or none, it gives none.
func TestAReviewIsRecordedOnThePullRequestItWasGiven(t *testing.T) {
	t.Parallel()

	const (
		github      = "https://github.com/owner/repo/pull/827"
		otherGitHub = "https://github.com/owner/repo/pull/840"
		gitlab      = "https://gitlab.company.example/team/app/-/merge_requests/25"
		otherGitLab = "https://gitlab.company.example/team/app/-/merge_requests/26"
		head        = "0123456789abcdef0123456789abcdef01234567"
	)

	for _, host := range []struct{ name, given, other string }{
		{"github", github, otherGitHub},
		{"gitlab", gitlab, otherGitLab},
	} {
		for _, c := range []struct {
			name, spec, result, want string
			evidence                 []Evidence
		}{
			{
				name: "stated line over a stated line in the result", spec: "Review pull request: " + host.given,
				result: "Review pull request: " + host.other, want: host.given,
			},
			{
				name: "stated line over a URL in the result", spec: "Review pull request: " + host.given,
				result: "It repeats " + host.other + ".", want: host.given,
			},
			{
				name: "stated line over evidence", spec: "Review pull request: " + host.given,
				evidence: []Evidence{{Kind: "pull_request", Ref: host.other}}, want: host.given,
			},
			{
				name: "hand-written spec with one URL", spec: "Look at " + host.given + " for races.",
				result:   "Reviewed pull request " + host.other,
				evidence: []Evidence{{Kind: "pull_request", Ref: host.other}}, want: host.given,
			},
			{
				name: "hand-written spec with several URLs", spec: "Compare " + host.given + " with " + host.other,
				result:   "Reviewed pull request " + host.other,
				evidence: []Evidence{{Kind: "pull_request", Ref: host.given}},
			},
			{
				name: "hand-written spec with no URL", spec: "Review the design.",
				result:   "Reviewed pull request " + host.other,
				evidence: []Evidence{{Kind: "pull_request", Ref: host.other}},
			},
		} {
			t.Run(host.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()

				world := newWorld(t)
				_, err := world.s.AddGitHost(t.Context(), "gitlab.company.example", githost.GitLab)
				require.NoError(t, err)
				review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: c.spec})[0]
				finishReview(world, review.ID, "Verdict: incorrect\nHead: "+head+"\n"+c.result, c.evidence)

				for _, pr := range []string{host.given, host.other} {
					verdicts, err := world.s.read().ListReviewVerdicts(t.Context(), pr)
					require.NoError(t, err)

					if pr != c.want {
						assert.Empty(t, verdicts, "recorded on %s", pr)
						continue
					}

					require.Len(t, verdicts, 1, "not recorded on %s", pr)
					assert.Equal(t, head, verdicts[0].HeadSha)
				}

				run, err := world.s.GetRun(t.Context(), world.run.ID)
				require.NoError(t, err)

				if c.want == "" {
					assert.Nil(t, run.ReviewStall)
					return
				}

				require.NotNil(t, run.ReviewStall)
				assert.Equal(t, c.want, run.ReviewStall.PullRequest)
			})
		}
	}
}

func TestAnImplementersResultRecordsNoReview(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	task := world.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: reviewSpec})[0]
	finishReview(world, task.ID, "Verdict: incorrect", []Evidence{{Kind: "pull_request", Ref: reviewPR}})
	run, err := world.s.GetRun(t.Context(), world.run.ID)
	require.NoError(t, err)
	assert.Nil(t, run.ReviewStall)
}

func TestReviewSpecSelectsStatedTargetInsteadOfFirstURL(t *testing.T) {
	t.Parallel()

	const background = "Background: https://github.com/owner/repo/pull/827\n"
	assert.Equal(t, reviewPR, specReviewTarget(background+"Review the PR "+reviewPR, githost.KnownKind))
	assert.Equal(t, reviewPR, specReviewTarget(reviewSpec+"\n"+background, githost.KnownKind))
	assert.Equal(t, reviewPR, specReviewTarget("Review PR "+reviewPR+"; not "+reviewPR+"1", githost.KnownKind))
	assert.Empty(t, specReviewTarget(background+"Other background: "+reviewPR, githost.KnownKind))
}

func finishReview(world *world, taskID, summary string, evidence []Evidence) {
	world.t.Helper()
	_, call := world.start(taskID)
	outcome := success(summary)
	outcome.Result.Evidence = evidence
	require.NoError(world.t, world.finish(call, outcome))
}

func TestReviewOfAHeadWithAVerdictIsRefusedInAnyRun(t *testing.T) {
	t.Parallel()

	// PR #874 got correct and then incorrect on commit 0c6ca51b from two Runs (2026-11-19, issue #953).
	const head = "0c6ca51b4e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b"
	world := newWorld(t)
	ctx := t.Context()
	first := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec})[0]
	finishReview(world, first.ID, "Verdict: `correct`, merge it\nHead: `0c6ca51b`\nEvidence: test-verified", nil)

	other, err := world.s.CreateRun(ctx, NewRun{Objective: "Review it again", CreatedBy: "pi"})
	require.NoError(t, err)
	_, err = world.s.CreateTasks(ctx, other.ID, []NewTask{{Ref: "again", Profile: "reviewer",
		Spec: "Review pull request: " + reviewPR + "\nHead: " + head + "\n\nReview the change."}})
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "already has the verdict correct from Task "+first.ID)

	_, err = world.s.CreateTasks(ctx, other.ID, []NewTask{{Ref: "work", Profile: "implementer",
		Spec: reviewSpec + "\nHead: " + head}})
	assert.NoError(t, err, "only a review is refused")
}

// Scenario (issue #1280, review round 1 of PR #1418): a review found only that the pull request's Verification
// lacked evidence, and the author fixed the body without a commit, so the head did not move. A new review Task of
// that head is refused; a follow-up on the same review Task is how the coordinator's guide gets the head reviewed
// again (references/review.md, step 6), and its new verdict replaces the old one at the same head.
func TestAFollowUpOnTheSameReviewTaskReplacesItsVerdictAtTheSameHead(t *testing.T) {
	t.Parallel()

	const spec = reviewSpec + "\nHead: 0c6ca51b"
	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: spec})[0]
	finishReview(world, review.ID, "Verdict: incorrect\nHead: 0c6ca51b\n[P1] evidence missing: the test's output", nil)

	_, err := world.s.CreateTasks(ctx, world.run.ID, []NewTask{{Ref: "again", Profile: "reviewer", Spec: spec}})
	require.ErrorIs(t, err, ErrConflict, "a new review of an unchanged head is refused")

	_, err = world.s.FollowUpTask(ctx, review.ID, AddressCoordinator, "The Verification section now has the output.")
	require.NoError(t, err)
	next, err := world.create(review.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	acc, err := world.s.AcceptDispatch(ctx, world.call(next, 0))
	require.NoError(t, err)
	call := world.call(next, acc.Epoch)
	require.NoError(t, world.s.ReportStarted(ctx, call, "pid:43@2", "sess_1"))
	require.NoError(t, world.finish(call, success("Verdict: correct\nHead: 0c6ca51b\nEvidence: test-verified")))

	var verdicts string
	require.NoError(t, world.db.QueryRowContext(ctx, `SELECT group_concat(task_id || ' ' || verdict, ', ')
		FROM review_verdicts WHERE head_sha = ?`, "0c6ca51b").Scan(&verdicts))
	assert.Equal(t, review.ID+" correct", verdicts, "the follow-up's verdict replaces the first")
}

// Scenario (review round 1 of PR #2507, P1 1): a review of head 0c6ca51b found a doubled retry and missing evidence,
// each given an id its line comment carries. The author fixed the Verification section without a commit, and the
// review Task was sent a follow-up to review the same head again. The follow-up gives the reviewer the open findings
// with their ids; its new verdict says the evidence one is fixed and the retry still open. The retry keeps the id
// its thread carries, so a later round's "fixed" finds that thread and no other.
func TestAFollowUpReviewOfTheSameHeadKeepsTheIdsOfItsFindings(t *testing.T) {
	t.Parallel()

	const spec = reviewSpec + "\nHead: 0c6ca51b"
	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: spec})[0]
	finishReview(world, review.ID, "Verdict: incorrect\nHead: 0c6ca51b\n\n## Findings\n"+
		"- [P1] `internal/x/retry.go:42` the retry doubles the request.\n"+
		"- [P1] `docs/ci.md:3` evidence missing: the test's output.\n", nil)

	first, err := reviewLedger(ctx, world.s.read(), reviewPR, review.ID)
	require.NoError(t, err)
	require.Len(t, first.findings, 2)
	retry, evidence := first.findings[0].ID, first.findings[1].ID

	_, err = world.s.FollowUpTask(ctx, review.ID, AddressCoordinator, "The Verification section now has the output.")
	require.NoError(t, err)
	notes, err := world.s.ListFollowUps(ctx, review.ID)
	require.NoError(t, err)
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0].Note, "## Open findings", "the reviewer of the same head gets the open findings")
	assert.Contains(t, notes[0].Note, "`"+retry+"`")

	next, err := world.create(review.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	acc, err := world.s.AcceptDispatch(ctx, world.call(next, 0))
	require.NoError(t, err)
	call := world.call(next, acc.Epoch)
	require.NoError(t, world.s.ReportStarted(ctx, call, "pid:43@2", "sess_1"))
	require.NoError(t, world.finish(call, success("Verdict: incorrect\nHead: 0c6ca51b\n\n## Earlier findings\n"+
		"- `"+evidence+"`: fixed 0c6ca51b\n- `"+retry+"`: open\n\n## Findings\n"+
		"- [P2] `internal/x/log.go:7` the log line repeats.\n")))

	l, err := reviewLedger(ctx, world.s.read(), reviewPR, review.ID)
	require.NoError(t, err)

	var open []string
	for _, f := range l.open() {
		open = append(open, f.ID+" "+f.Path)
	}

	require.Len(t, open, 2)
	assert.Equal(t, retry+" internal/x/retry.go", open[0], "the retry keeps the id its thread carries")
	assert.NotContains(t, []string{retry, evidence}, l.open()[1].ID, "a new finding gets an id of its own")
	assert.Equal(t, "internal/x/log.go", l.open()[1].Path)
}

// Scenario (review round 1 of PR #2507, P1 2): after a review with a finding, the coordinator creates the next
// review Task by hand, as when the owner allows one more round. Its spec lists the open finding with its id, as the
// automatic round's does.
func TestAReviewCreatedByHandIsGivenTheOpenFindings(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	first := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: 0c6ca51b"})[0]
	finishReview(world, first.ID, "Verdict: incorrect\nHead: 0c6ca51b\n\n## Findings\n"+
		"- [P1] `internal/x/retry.go:42` the retry doubles the request.\n", nil)

	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec + "\nHead: d45b955b"})[0]
	assert.Regexp(t, "## Open findings\n(?s:.*)\n- `[0-9a-f]{8}` P1 `internal/x/retry.go:42`, found at `0c6ca51b`: "+
		"\\[P1\\] `internal/x/retry.go:42` the retry doubles the request.\n", later.Spec)
}

func TestBlockedReviewOfAHeadMayRunAgain(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	blocked := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: 0c6ca51b"})[0]
	finishReview(world, blocked.ID, "Verdict: blocked\nHead: 0c6ca51b\nThe test database would not start.", nil)
	unread := world.tasks(NewTask{Ref: "again", Profile: "reviewer", Spec: reviewSpec + "\nHead: 0c6ca51b"})[0]
	finishReview(world, unread.ID, "Verdict: incorrect\nThe change loses data.", nil)

	again := world.tasks(NewTask{Ref: "third", Profile: "reviewer", Spec: reviewSpec + "\nHead: 0c6ca51b"})[0]
	assert.Equal(t, reviewSpec+"\nHead: 0c6ca51b", again.Spec,
		"a blocked verdict, or one without its head, is not a verdict on that head")
}

func TestLaterReviewIsGivenTheReviewedHead(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	first := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: 0c6ca51b"})[0]
	finishReview(world, first.ID, "Verdict: incorrect\nHead: 0c6ca51b\nFindings: [P1] the change loses data", nil)

	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec + "\nHead: d45b955b"})[0]
	assert.Contains(t, later.Spec, "Task "+first.ID+" gave the verdict incorrect at head 0c6ca51b.")
	assert.Contains(t, later.Spec, "`git diff 0c6ca51b..<head>`")
}
