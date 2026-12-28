package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The control plane takes the step after a review by itself (issue #2091). The coordinator used to send the fix
// round of an incorrect verdict and ask the author to turn auto-merge on after a correct one, and both waited for it
// for hours (MemoryOS #996, 101 h; hypomnema #2006, 12 h). As oh-my-opencode repeats a review round after any
// rejection, run by the system (docs/guide/agent-model-matching.md:124, docs/guide/overview.md:87), and Claude Code's
// /steward carries a pull request through CI, conflicts and review comments until it merges, the follower's minute
// pass (pullrequests.go) does it now, on what it read of the pull request (owner rule 2026-12-03: a step the
// coordinator missed twice moves into the control plane, on events, as #1801-#1803 did):
//
//   - the step follows the newest verdict, not blocked, of the head read; a later verdict of an older head (a
//     review run again, step 6) does not hide it, and a later push has its own review (reviewstart.go);
//   - incorrect, below the review round limit: a Task continuing the author's (`continues`: its branch and pull
//     request, with its profile, kind, runtime, model and effort), whose spec is the verdict's findings word for word,
//     the head they are of and the standing rules. At the limit nothing is made: the owner's Inbox item (#871) stands;
//   - correct, the head green as the review start judges it (reviewDue), auto-merge off, no conflict, not a draft:
//     a follow-up to the author's Task asking it to turn auto-merge on, as the review reference's step 5 asked the
//     coordinator to. A conflict or a red check after that is the armed auto-merge follow-ups' (pullrequests.go);
//   - no verdict of the head, or a correct one, the pull request open with auto-merge off, not a draft, conflicting
//     or with a required check failed (issue #2370): settling leaves it to a review, which never starts on such a
//     head, so nothing moved (PRs #2352, #2281, #2340 sat 9-12 h). A Task continuing the author's, as for an
//     incorrect verdict, whose spec says what settling's follow-up says and that a canceled check is run again once
//     before it counts as failed. A Task, not a follow-up, so it starts on the pull request's real head branch and
//     fork (fixRoundTask, issue #2278) and is not refused when the author's conversation is closed. At the review
//     round limit no Task is made, and the coordinator is told that the owner decides.
//
//   - incorrect, and the fix-round Task of that head succeeded with the head unchanged (only the pull request's
//     description or Verification changed; issue #2804): a new review Task of that head is refused (a head gets one
//     verdict), so the review Task gets one follow-up, as the review reference's step 6 has the coordinator send it,
//     saying the head is unchanged and giving the author's answer. It counts as a review round (completedReviewRounds)
//     and is not made at the limit;
//   - the author's Task ended failed or canceled (issue #2804; read by settleEndedTaskPullRequests): it is never run
//     again for itself. After a correct verdict, a green head and auto-merge off the coordinator is told the pull
//     request is ready to merge (nothing in the Run's data says the author's spec wants auto-merge off, so it is told
//     for every ended author); a conflict or a failed required check gets a Task continuing the author, as above.
//     Without a correct verdict nothing is done.
//
// The coordinator is woken by an escalation of kind review_round, to know, not to act. Each step is taken once per
// head, kept in review_rounds, so a second read or a restart never repeats it, nor makes again a fix round the owner
// canceled. Nothing is done while the Run is not open, the author's Task has not ended, another Task of an open
// Run pushes to the branch (not ended, or succeeded after the author: its own read acts), or a review of the pull
// request has not ended; a pull request no Task of an open Run made is never followed. A read overtaken by a newer
// read or push of another head changes nothing (the stale read rule of reviewstart.go). Keeping the step per head is
// inference: a coordinator acting at the same time must not double it.

// The steps the control plane takes after a verdict (review_rounds.action).
const (
	reviewRoundFix       = "fix_round"
	reviewRoundAutoMerge = "auto_merge"
	// reviewRoundCIFix: a head with auto-merge off that conflicts or failed a required check, and no incorrect
	// verdict (issue #2370; see redWithoutAutoMerge).
	reviewRoundCIFix = "ci_fix"
	// reviewRoundRereview: the fix round of an incorrect verdict succeeded and the head is unchanged: its review is
	// run again on the same head (issue #2804).
	reviewRoundRereview = "rereview"
	// reviewRoundBodyUnchanged: the fix round of an incorrect verdict succeeded with no new commit and the pull
	// request body on GitHub is unchanged: send the fix worker back without re-reviewing or counting a round (#2833).
	reviewRoundBodyUnchanged = "body_unchanged"
	// reviewRoundReady: a correct verdict, a green head, auto-merge off, and the author's Task ended failed or
	// canceled: the coordinator is told the pull request is ready to merge (issue #2804).
	reviewRoundReady = "ready_to_merge"
)

// reviewRoundPlanned is the step to take after the verdict of a read head, or on a red head without one, if any.
type reviewRoundPlanned struct {
	action  string
	author  store.Task
	verdict *store.ReviewVerdict
	// fixTask is the fix-round Task a rereview follows.
	fixTask string
	// bodySHA and bodyUpdatedAt are the PR body hash and timestamp observed for reviewRoundBodyUnchanged.
	bodySHA       string
	bodyUpdatedAt string
	// held: a ci_fix at the review round limit, which makes no Task: the owner decides (issue #871).
	held bool
}

// takeReviewRound takes the step after the verdict of what was read of f's pull request, when one is due. It
// decides on what the store holds, then again in the transaction that writes it.
func (s *Service) takeReviewRound(ctx context.Context, f FollowedRequest, st githost.RequestState) error {
	head := strings.ToLower(st.Head)
	if f.URL == "" || st.Status != githost.RequestOpen || !fullSHA.MatchString(head) {
		return nil
	}

	plan, err := s.reviewRoundPlan(ctx, s.read(), f, head, st)
	if err != nil || plan.action == "" {
		return err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if plan, err = s.reviewRoundPlan(ctx, q, f, head, st); err != nil || plan.action == "" {
			return err
		}

		return s.applyReviewRound(ctx, q, now, f, head, st, plan)
	})
	if err != nil {
		return fmt.Errorf("acting on the review of %s at %s: %w", f.URL, short(head), err)
	}

	return nil
}

func (s *Service) reviewRoundPlan(ctx context.Context, q *store.Queries, f FollowedRequest, head string,
	st githost.RequestState,
) (reviewRoundPlanned, error) {
	var plan reviewRoundPlanned

	stillCurrent := stillFollowed
	if f.ended {
		stillCurrent = stillEndedAuthor
	}

	current, err := stillCurrent(ctx, q, f)
	if err != nil || !current {
		return plan, err
	}

	author, err := q.GetTask(ctx, f.TaskID)
	if err != nil {
		return plan, notFound(err, "task", f.TaskID)
	}

	if readOnlyProfile(author.Profile) {
		return plan, nil
	}

	if stale, err := staleRead(ctx, q, f, author, st.HeadRepo, st.Branch, head); err != nil || stale {
		return plan, err
	}

	verdicts, err := q.ListReviewVerdicts(ctx, f.URL)
	if err != nil {
		return plan, fmt.Errorf("reading the review verdicts of %s: %w", f.URL, err)
	}

	// The verdict of the head read: a later verdict of an older head, such as a review of it run again (the review
	// reference's step 6), does not take the step of this one away.
	last := verdictOfHead(verdicts, head)

	var action string

	switch {
	case f.ended:
		// An author Task that ended failed or canceled is never run again for itself; only the step after a correct
		// verdict is taken (issue #2804).
		switch {
		case last == nil || last.Verdict != "correct":
			return plan, nil
		case !st.AutoMerge && !st.Conflict && !st.Draft && reviewDue(st, s.clock.Now()) == reviewDueNow:
			action = reviewRoundReady
		case !st.Draft && (st.Conflict || len(st.Failed) > 0):
			// An ended author cannot receive settling's follow-up even when auto-merge is armed, so a conflict or
			// failed required check gets a ci_fix Task continuing it regardless of st.AutoMerge.
			action = reviewRoundCIFix
		default:
			return plan, nil
		}
	case last != nil && last.Verdict == "incorrect":
		action = reviewRoundFix

		// The fix round of this head succeeded without a push: its review is run again on the same head.
		fixTask, err := q.FixRoundTaskOf(ctx, store.FixRoundTaskOfParams{PullRequest: f.URL, Head: head})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return plan, fmt.Errorf("reading the fix round of %s at %s: %w", f.URL, short(head), err)
		}

		if fixTask != "" && fixTask == f.TaskID {
			rereviewed, err := q.ReviewRoundTaken(ctx, store.ReviewRoundTakenParams{
				PullRequest: f.URL, Head: head, Action: reviewRoundRereview,
			})
			if err != nil || rereviewed > 0 {
				return plan, err
			}

			bodySHA, bodyUpdatedAt, published, changed, err := fixRoundBodyChanged(
				ctx, q, fixTask, last.BodySha256.String, f, st,
			)
			if err != nil {
				return plan, err
			}

			if !changed {
				reviewTask, err := q.GetTask(ctx, last.TaskID)
				if err != nil {
					return plan, notFound(err, "task", last.TaskID)
				}

				// Only send back for unchanged body when a body update was expected or claimed; a fix round disputing
				// a finding still gets a same-head re-review (#2804, #2833).
				if !fixRoundExpectedBodyUpdate(published, author.Result.String, reviewTask.Result.String) {
					changed = true
				}
			}

			if changed {
				action, plan.fixTask = reviewRoundRereview, fixTask
			} else {
				sent, err := q.BodyUnchangedSentForDispatch(ctx, store.BodyUnchangedSentForDispatchParams{
					TaskID:     nullString(f.TaskID),
					DispatchID: nullString(f.DispatchID),
				})
				if err != nil || sent > 0 {
					return plan, err
				}

				sentForTask, err := q.BodyUnchangedSentForTask(ctx, nullString(f.TaskID))
				if err != nil || sentForTask >= 2 {
					return plan, err
				}

				action, plan.fixTask = reviewRoundBodyUnchanged, fixTask
				plan.bodySHA, plan.bodyUpdatedAt = bodySHA, bodyUpdatedAt
				plan.held = sentForTask == 1
			}
		}
	case last != nil && last.Verdict == "correct" && !st.AutoMerge && !st.Conflict && !st.Draft &&
		reviewDue(st, s.clock.Now()) == reviewDueNow:
		action = reviewRoundAutoMerge
	case redWithoutAutoMerge(st):
		action = reviewRoundCIFix
	default:
		return plan, nil
	}

	if action == reviewRoundReady {
		waiting, err := correctReviewStatusPending(ctx, q, f.URL, head)
		if err != nil || waiting {
			return reviewRoundPlanned{}, err
		}
	}

	if action != reviewRoundBodyUnchanged {
		taken, err := q.ReviewRoundTaken(ctx, store.ReviewRoundTakenParams{PullRequest: f.URL, Head: head, Action: action})
		if err != nil || taken > 0 {
			return plan, err
		}
	}

	if pushing, err := anotherTaskPushes(ctx, q, f, author, st.HeadRepo, st.Branch); err != nil || pushing {
		return plan, err
	}

	reviewers, err := q.ReviewerTasksOfOpenRuns(ctx)
	if err != nil {
		return plan, fmt.Errorf("reading the reviewer tasks of the open runs: %w", err)
	}

	if reviewOfRequestUnderway(ctx, q, f.URL, reviewers) {
		return plan, nil
	}

	plan = reviewRoundPlanned{
		action: action, author: author, verdict: last, fixTask: plan.fixTask,
		bodySHA: plan.bodySHA, bodyUpdatedAt: plan.bodyUpdatedAt, held: plan.held,
	}

	if action == reviewRoundFix || action == reviewRoundRereview || action == reviewRoundCIFix {
		held, err := reviewLimitReached(ctx, q, author.RunID, f.URL, verdicts, reviewers)
		if err != nil || (held && action != reviewRoundCIFix) {
			return reviewRoundPlanned{}, err
		}

		plan.held = held
	}

	return plan, nil
}

// correctReviewStatusPending reports whether a queued correct-verdict review status for (pr, head) has not finished
// posting yet (issue #2837). Until it has, ready_to_merge must not tell the coordinator to merge.
func correctReviewStatusPending(ctx context.Context, q *store.Queries, pr, head string) (bool, error) {
	row, err := q.ReviewStatusOfHead(ctx, store.ReviewStatusOfHeadParams{PullRequest: pr, HeadSha: head})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the review status of %s at %s: %w", pr, short(head), err)
	}

	return row.Reason == "correct" && !row.DoneAt.Valid, nil
}

// stillEndedAuthor reports whether f's Task, of an open Run, still ended failed or canceled, inside the transaction
// that acts on it. Its pull request was found by an earlier Dispatch than the one that failed, so no last-Dispatch
// check is made.
func stillEndedAuthor(ctx context.Context, q *store.Queries, f FollowedRequest) (bool, error) {
	task, err := q.GetTask(ctx, f.TaskID)
	if err != nil {
		return false, notFound(err, "task", f.TaskID)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return false, notFound(err, "run", task.RunID)
	}

	if RunStatus(run.Status) != RunOpen || (task.Status != string(TaskFailed) && task.Status != string(TaskCanceled)) {
		return false, nil
	}

	return true, nil
}

// redWithoutAutoMerge says whether st is an open pull request, not a draft, with auto-merge off that conflicts or
// failed a required check: settling leaves it to a review (pullrequests.go), which never starts on a red head
// (reviewDue), so its step is the control plane's (issue #2370).
func redWithoutAutoMerge(st githost.RequestState) bool {
	return st.Status == githost.RequestOpen && !st.AutoMerge && !st.Draft && (st.Conflict || len(st.Failed) > 0)
}

// verdictOfHead is the newest verdict of verdicts, newest first, that is not blocked and covers head, or nil.
func verdictOfHead(verdicts []store.ReviewVerdict, head string) *store.ReviewVerdict {
	for i := range verdicts {
		if verdicts[i].Verdict != "blocked" && sameCommit(verdicts[i].HeadSha, head) {
			return &verdicts[i]
		}
	}

	return nil
}

// staleRead says whether a newer read of the host, or a push a node reported after the read, saw another head of
// f's pull request: what was read is not its head then (reviewstart.go's rule).
func staleRead(ctx context.Context, q *store.Queries, f FollowedRequest, author store.Task,
	prRepo, prBranch, head string,
) (bool, error) {
	seen, err := q.ObservedHeadOfRequest(ctx, f.URL)

	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("reading the last head observed of %s: %w", f.URL, err)
	case !strings.EqualFold(seen.Head, head) && f.readAt < seen.ObservedAt:
		return true, nil
	}

	return pushedSinceRead(ctx, q, f, author, prRepo, prBranch, f.readAt, head)
}

// reviewOfRequestUnderway says whether a reviewer Task of an open Run reviews pr and has not ended, such as a review
// Task sent a follow-up to review the same head again (the review reference's step 6): its verdict is to come.
func reviewOfRequestUnderway(ctx context.Context, q *store.Queries, pr string, reviewers []store.Task) bool {
	kindOf := registeredKind(ctx, q)

	for _, t := range reviewers {
		if !TaskStatus(t.Status).terminal() && strings.EqualFold(specReviewTarget(t.Spec, kindOf), pr) {
			return true
		}
	}

	return false
}

// applyReviewRound records the step, takes it and wakes the coordinator with what was done. A fix round or a
// follow-up refused before any write is told to the coordinator, which then acts as the review reference says.
func (s *Service) applyReviewRound(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string,
	st githost.RequestState, plan reviewRoundPlanned,
) error {
	if plan.action != reviewRoundBodyUnchanged {
		if err := q.RecordReviewRound(ctx, store.RecordReviewRoundParams{
			PullRequest: f.URL, Head: head, Action: plan.action, TaskID: plan.author.ID, At: now,
		}); err != nil {
			return fmt.Errorf("recording the %s of %s at %s: %w", plan.action, f.URL, short(head), err)
		}
	}

	payload := map[string]any{
		"kind": string(EscalationReviewRound), "state": plan.action, "pull_request": f.URL, "head": head,
	}

	var review store.Task

	if plan.action == reviewRoundReady {
		payload["author_status"] = plan.author.Status
	}

	if plan.verdict != nil && plan.action != reviewRoundCIFix {
		var err error
		if review, err = q.GetTask(ctx, plan.verdict.TaskID); err != nil {
			return notFound(err, "task", plan.verdict.TaskID)
		}

		payload["review_task"] = review.ID
	}

	reminder, err := verdictReminder(ctx, q, plan.verdict)
	if err != nil {
		return err
	}

	var nt NewTask

	switch plan.action {
	case reviewRoundFix:
		nt = fixRoundTask(ctx, q, plan.author, review, f, head, st)
	case reviewRoundCIFix:
		payload["reason"] = redReason(head, st)
		if st.AutoMerge {
			payload["auto_merge"] = true
		}
		if plan.held {
			payload["held"] = true

			break
		}

		nt = ciFixTask(ctx, q, plan.author, f, head, st, reminder)
	}

	if nt.Spec != "" {
		ids, err := s.insertTasks(ctx, q, now, plan.author.RunID, []NewTask{nt})

		switch {
		case err == nil:
			payload["fix_task"] = ids[0]

			if plan.action == reviewRoundFix {
				if err := q.SetReviewRoundFixTask(ctx, store.SetReviewRoundFixTaskParams{
					PullRequest: f.URL, Head: head, FixTaskID: nullString(ids[0]),
				}); err != nil {
					return fmt.Errorf("recording the fix round Task of %s at %s: %w", f.URL, short(head), err)
				}
			}
		case errors.Is(err, ErrInvalid), errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
			// Refused before any write: the coordinator sends the findings itself.
			payload["refused"] = err.Error()
		default:
			return err
		}
	}

	switch plan.action {
	case reviewRoundBodyUnchanged:
		if plan.bodySHA != "" {
			payload["body_sha256"] = plan.bodySHA
		}
		if plan.bodyUpdatedAt != "" {
			payload["body_updated_at"] = plan.bodyUpdatedAt
		}

		if plan.held {
			payload["held"] = true

			item, err := s.reportReviewStall(ctx, q, now, review, ReviewStall{
				PullRequest: f.URL, Verdict: "incorrect", WaitingForOwner: true, TaskID: review.ID,
			}, bodyUnchangedStallReport(f, head, plan.author.ID, plan.bodySHA, plan.bodyUpdatedAt, review.Result.String))
			if err != nil {
				return err
			}
			if item != "" {
				payload["review_inbox_item"] = item
			}

			break
		}

		fid := s.newID("fup")
		note := bodyUnchangedNote(f, head, plan.bodySHA, plan.bodyUpdatedAt)

		switch err := s.followUpIn(ctx, q, now, plan.author.ID, AddressCoordinator, fid, note); {
		case err == nil:
			payload["follow_up"] = fid
		case errors.Is(err, ErrConflict):
			payload["follow_up_refused"] = err.Error()
		default:
			return err
		}
	case reviewRoundAutoMerge, reviewRoundRereview:
		fid := s.newID("fup")
		target, note := plan.author.ID, autoMergeNote(review.ID, f.URL, head)+reminder
		if plan.action == reviewRoundRereview {
			target, note = review.ID, rereviewNote(plan.author, f, head)
		}

		switch err := s.followUpIn(ctx, q, now, target, AddressCoordinator, fid, note); {
		case err == nil:
			payload["follow_up"] = fid
		case errors.Is(err, ErrConflict):
			// Refused (the worker's conversation closed): the coordinator decides. A refusal writes nothing.
			payload["follow_up_refused"] = err.Error()
		default:
			return err
		}
	}

	return emit(ctx, q, now, event{
		kind: EventEscalation, run: plan.author.RunID, task: plan.author.ID, dispatch: f.DispatchID, payload: payload,
	})
}

// originOf is the first Task of the chain author continues, whose spec the change was made from; author itself when
// it continues none, or when the Task it continues is no longer kept.
func originOf(ctx context.Context, q *store.Queries, author store.Task) store.Task {
	origin := author
	for seen := map[string]bool{origin.ID: true}; origin.Continues.Valid && !seen[origin.Continues.String]; {
		prev, err := q.GetTask(ctx, origin.Continues.String)
		if err != nil {
			break
		}

		seen[prev.ID], origin = true, prev
	}

	return origin
}

// fixRoundTask is the Task that fixes review's findings on author's pull request at head: it continues author, with
// its profile, kind and routing, as the review reference's step 6 has the coordinator create one when a follow-up is
// refused. When the pull request's real head branch or fork repository differs from author's own branch, it starts
// from and pushes back there (issue #2278, case 4).
func fixRoundTask(ctx context.Context, q *store.Queries, author, review store.Task, f FollowedRequest, head string,
	st githost.RequestState,
) NewTask {
	origin := originOf(ctx, q, author)

	var b strings.Builder

	fmt.Fprintf(&b, "Fix the findings of review Task %s on your pull request.\n\nPull request: %s\nHead: %s\n\n",
		review.ID, f.URL, head)
	fmt.Fprintf(&b, "The control plane started this fix round: review Task %s found the pull request incorrect at this "+
		"head. You continue Task %s's branch, so your commits go to that pull request.\n\n", review.ID, author.ID)
	b.WriteString("## Rules\n\n" +
		"- Fix every P1 finding.\n" +
		"- Of the P2 and P3 findings, fix those worth fixing in this same round, and say in your report, in one " +
		"line each, why you left the others.\n" +
		"- For a bug, commit a test that fails without the fix first, then the fix.\n" +
		"- If the pull request conflicts with its base, merge the base into the branch and resolve the conflict " +
		"keeping the intent of both sides.\n" +
		"- Regenerate generated files from their source; never edit them by hand.\n" +
		"- An `evidence missing` finding is fixed by running what is missing and putting what it showed into the pull " +
		"request's Verification section with `publish_pr_body`.\n" +
		"- Push to the same branch with `publish_branch`; do not open another pull request.\n" +
		"- Do not merge, and do not turn on auto-merge: the control plane starts the review of the new head once its " +
		"checks are green.\n\n")
	fmt.Fprintf(&b, "## Findings (review Task %s)\n\n%s\n", review.ID, strings.TrimSpace(review.Result.String))
	fmt.Fprintf(&b, "\n## The spec the change was made from (Task %s)\n\n%s\n", origin.ID, strings.TrimSpace(origin.Spec))

	return continuingTask("fix-round", author, f, st, b.String())
}

// continuingTask is a Task continuing author with spec, with its profile, kind and routing. When the pull request's
// real head branch or fork repository differs from author's own branch, it starts from and pushes back there (issue
// #2278, case 4).
func continuingTask(ref string, author store.Task, f FollowedRequest, st githost.RequestState, spec string) NewTask {
	pushBranch := strings.TrimSpace(st.Branch)
	if pushBranch != "" && !ValidBranchName(pushBranch) {
		pushBranch = ""
	}

	pushRepo := strings.TrimSpace(st.HeadRepo)
	if pushRepo == "" {
		pushRepo = f.Repo.Path
	}

	return NewTask{
		Ref: ref, Profile: author.Profile, Kind: author.Kind, Runtime: author.Runtime.String,
		Model: author.Model.String, Effort: author.Effort.String, Continues: author.ID, Spec: spec,
		pushBranch: pushBranch, pushRepo: pushRepo,
	}
}

// ciFixTask is the Task that makes author's pull request at head mergeable again: it conflicts or failed a required
// check with auto-merge off (issue #2370). Its spec says what settling's follow-up says (pullrequests.go), and that a
// canceled check is run again once before it counts as failed. reminder is what the head's correct review adds
// (reminderNote).
func ciFixTask(ctx context.Context, q *store.Queries, author store.Task, f FollowedRequest, head string,
	st githost.RequestState, reminder string,
) NewTask {
	origin := originOf(ctx, q, author)

	var b strings.Builder

	am := "with auto-merge off"
	if st.AutoMerge {
		am = "with auto-merge on"
	}

	fmt.Fprintf(&b, "Make your pull request mergeable again.\n\nPull request: %s\nHead: %s\n\n", f.URL, head)
	fmt.Fprintf(&b, "The control plane started this Task: the pull request %s, %s, after Task %s "+
		"finished. You continue Task %s's branch, so your commits go to that pull request.\n\n## What to fix\n\n",
		redReason(head, st), am, author.ID, author.ID)

	if st.Conflict {
		fmt.Fprintf(&b, "- It conflicts with its base at %s. %s\n", short(head), conflictFix)
	}

	if len(st.Failed) > 0 {
		fmt.Fprintf(&b, "- The required checks of pull request %s failed at %s: %s. %s\n", f.URL, short(head),
			strings.Join(st.Failed, ", "), failedFix)
	}

	if len(st.Canceled) > 0 {
		fmt.Fprintf(&b, "- These checks of its head were canceled: %s. Rerun them once (`gh run rerun <run-id> "+
			"--failed`; if that is refused, push an empty commit) and wait for their result. If one is canceled or "+
			"fails again, it counts as failed: fix it as above.\n", strings.Join(st.Canceled, ", "))
	}

	b.WriteString("\n## Rules\n\n" +
		"- Regenerate generated files from their source; never edit them by hand.\n" +
		"- Push to the same branch with `publish_branch`; do not open another pull request.\n" +
		"- Do not merge, and do not turn on auto-merge: the control plane starts the review of the new head once its " +
		"checks are green.")
	b.WriteString(reminder + "\n")
	fmt.Fprintf(&b, "\n## The spec the change was made from (Task %s)\n\n%s\n", origin.ID, strings.TrimSpace(origin.Spec))

	return continuingTask("ci-fix", author, f, st, b.String())
}

// redReason says why st at head is not mergeable, as settling's reasons say it.
func redReason(head string, st githost.RequestState) string {
	var why []string

	if st.Conflict {
		why = append(why, "conflicts with its base at "+short(head))
	}

	if len(st.Failed) > 0 {
		why = append(why, "failed required checks at "+short(head)+": "+strings.Join(st.Failed, ", "))
	}

	if len(st.Canceled) > 0 {
		why = append(why, "had checks canceled: "+strings.Join(st.Canceled, ", "))
	}

	return strings.Join(why, ", and ")
}

// bodyUnchangedNote is the follow-up sent back to a fix-round worker that pushed no commit and left the PR body
// unchanged on GitHub (issue #2833).
func bodyUnchangedNote(f FollowedRequest, head, sha, updatedAt string) string {
	detail := ""
	switch {
	case sha != "" && updatedAt != "":
		detail = fmt.Sprintf(" (sha256: %s, updated_at: %s)", sha, updatedAt)
	case sha != "":
		detail = fmt.Sprintf(" (sha256: %s)", sha)
	case updatedAt != "":
		detail = fmt.Sprintf(" (updated_at: %s)", updatedAt)
	}

	return fmt.Sprintf("No re-review was started for pull request %s at head %s: the body on GitHub is unchanged%s. "+
		"Update the pull request's body with `publish_pr_body` (not `gh pr edit`), verify it succeeds, and then call "+
		"`finish`.", f.URL, short(head), detail)
}

// bodyUnchangedStallReport formats the long report for the owner review-stall Inbox item when a fix-round Task leaves
// the PR body unchanged a second time (issue #2833).
func bodyUnchangedStallReport(f FollowedRequest, head, fixTaskID, sha, updatedAt, reviewResult string) string {
	detail := ""
	switch {
	case sha != "" && updatedAt != "":
		detail = fmt.Sprintf(" (sha256: %s, updated_at: %s)", sha, updatedAt)
	case sha != "":
		detail = fmt.Sprintf(" (sha256: %s)", sha)
	case updatedAt != "":
		detail = fmt.Sprintf(" (updated_at: %s)", updatedAt)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Fix-round Task %s for %s at head %s ended twice without changing the PR body on GitHub%s; "+
		"automatic send-back stopped and the pull request is held for the owner.", fixTaskID, f.URL, short(head), detail)

	if trimmed := strings.TrimSpace(reviewResult); trimmed != "" {
		b.WriteString("\n\n")
		b.WriteString(trimmed)
	}

	return b.String()
}

// A fix round's report claims a body update in words like "updated the Verification section" or by naming the tool.
var (
	bodyUpdateClaimRE = regexp.MustCompile(
		`(?i)\b(?:(publish_pr_body)|` +
			`(?:updated|edited|wrote|added|recorded|patched|put|refreshed)\b[^.\n]{0,80}?` +
			`\b(?:pr\s+body|pull\s+request(?:'s)?\s+body|body|description|verification)\b|` +
			`((?:pr\s+body|pull\s+request(?:'s)?\s+body|verification\s+section)\b[^.\n]{0,40}?` +
			`\b(?:updated|edited|patched|refreshed)\b))`,
	)
	clauseEndRE = regexp.MustCompile(`(?i)[\n,;:—–]|\s-\s|[.!?](?:\s|$)|\b(?:and|but|then|so|however)\b`)
	negationRE  = regexp.MustCompile(`(?i)\b(?:not|never|cannot|without|nor|instead\s+of|rather\s+than)\b|n['’]t\b`)
	// noRE denies the words after it up to noScopeEndRE: "nothing was added", but "no code changed after I updated".
	noRE         = regexp.MustCompile(`(?i)\b(?:no|nothing|none|neither)\s`)
	noScopeEndRE = regexp.MustCompile(`(?i)\)|\b(?:i|we|only|except|besides|other\s+than|after|before|since|because|` +
		`as|when|while|once)\b`)
	// affirmingNotRE is a "not" that denies nothing done: "not only updated", "did not fail".
	affirmingNotRE = regexp.MustCompile(`(?i)(?:\bnot|n['’]t|\bnever)\s+(?:only|just|fail(?:ed)?)\b`)
	// negatedToolRE follows the tool's name: "publish_pr_body was not called", but "publish_pr_body, not gh pr edit".
	negatedToolRE = regexp.MustCompile("(?i)^[`\"'*]*\\s*(?:(?:call|tool|update)\\s+)?(?:" +
		`(?:is|was|has|had|did|does|do|could|can|would|will|should)(?:\s+(?:not|never)|n['’]t)|cannot|can['’]t|won['’]t|never|` +
		`[^\w.\n]*not\s+(?:called|run|used|needed|required|necessary|made|invoked))\b`)
	// negatedVerbRE starts a claim that adds nothing: "added nothing to the PR body".
	negatedVerbRE = regexp.MustCompile(`(?i)^(?:\w+\s+nothing|` +
		`(?:updated|edited|wrote|added|patched|put|refreshed)\s+no)\s`)
	negatedNeedRE = regexp.MustCompile(`(?i)\bno\s+(?:need|longer)\b`)
	// negatedNounRE ends a claim's words at a noun it leaves out: "updated the test, not the description".
	negatedNounRE = regexp.MustCompile(`(?i)\bnot\s+(?:(?:in|on|to)\s+)?(?:(?:the|its)\s+)?` +
		`(?:(?:pr|pull\s+request(?:'s)?)\s+)?[\w']+$`)
)

// claimsBodyUpdate reports whether text says the pull request's body was updated, leaving out what it says was not
// done (issue #2848).
func claimsBodyUpdate(text string) bool {
	for from := 0; from < len(text); {
		m := bodyUpdateClaimRE.FindStringSubmatchIndex(text[from:])
		if m == nil {
			return false
		}

		start, end := from+m[0], from+m[1]
		claim, before := text[start:end], text[:start]

		if ends := clauseEndRE.FindAllStringIndex(before, -1); len(ends) > 0 {
			before = before[ends[len(ends)-1][1]:]
		}

		negated := negationRE.MatchString(affirmingNotRE.ReplaceAllString(before, "")) || deniedByNo(before)

		switch {
		case m[2] >= 0:
			negated = negated || negatedToolRE.MatchString(affirmingNotRE.ReplaceAllString(text[end:], ""))
		case m[4] >= 0:
			negated = negated || negationRE.MatchString(claim) || negatedNeedRE.MatchString(claim)
		default:
			negated = negated || negatedNounRE.MatchString(claim) || negatedVerbRE.MatchString(claim)
		}

		if !negated {
			return true
		}

		// Past the claim's first word only: a claim that holds follows a negated one within its reach.
		from = start + max(1, strings.IndexFunc(claim+" ", unicode.IsSpace))
	}

	return false
}

// deniedByNo reports whether a "no" or "nothing" in the words before a claim reaches it.
func deniedByNo(before string) bool {
	if ends := noScopeEndRE.FindAllStringIndex(before, -1); len(ends) > 0 {
		before = before[ends[len(ends)-1][1]:]
	}

	return noRE.MatchString(before)
}

// fixRoundExpectedBodyUpdate reports whether a no-commit fix round was expected or claimed to update the PR body
// (issue #2833): it published one with publish_pr_body, the review's findings, its reminder left out, include
// "evidence missing", or its finish summary claims it updated the PR body or Verification section.
func fixRoundExpectedBodyUpdate(published bool, finishText, reviewResult string) bool {
	if published {
		return true
	}

	if strings.Contains(strings.ToLower(WithoutEvidenceReminder(reviewResult)), "evidence missing") {
		return true
	}

	return claimsBodyUpdate(finishText)
}

// fixRoundBodyChanged compares the pull request's body now, the newer of the one fixTask published last with
// publish_pr_body and the one f's read of the host saw, against the reviewer's, reviewBodySHA (issues #2833, #2848).
// An empty hash on either side is unknown and allowed to re-review. published says whether the node verified an update
// of fixTask's; a call that failed is not one.
func fixRoundBodyChanged(ctx context.Context, q *store.Queries, fixTask, reviewBodySHA string, f FollowedRequest,
	st githost.RequestState,
) (sha, updatedAt string, published, changed bool, err error) {
	sha, updatedAt = st.BodySHA256, st.UpdatedAt

	row, err := q.LatestPublishedPRBodyOfTask(ctx, store.LatestPublishedPRBodyOfTaskParams{
		TaskID:      fixTask,
		PullRequest: f.URL,
	})
	switch {
	case err == nil:
		published = true

		var p publishedPRBodyPayload
		if uerr := json.Unmarshal([]byte(row.Payload), &p); uerr != nil {
			return "", "", true, false, fmt.Errorf("decoding published PR body of task %s: %w", fixTask, uerr)
		}

		if st.BodySHA256 == "" || publishedAfterRead(p.UpdatedAt, row.RecordedAt, st.UpdatedAt, f.readAt) {
			sha, updatedAt = p.SHA256, p.UpdatedAt
		}
	case !errors.Is(err, sql.ErrNoRows):
		return "", "", false, false, fmt.Errorf("reading published PR body of task %s: %w", fixTask, err)
	}

	changed = sha == "" || reviewBodySHA == "" || sha != reviewBodySHA

	return sha, updatedAt, published, changed, nil
}

// publishedAfterRead says whether a published body is newer than a read of the host: by the host's own times of the
// request's last update when they differ, else by when the control plane recorded the one and began the other.
func publishedAfterRead(publishedUpdate string, recordedAt int64, readUpdate string, readAt int64) bool {
	p, perr := time.Parse(time.RFC3339, publishedUpdate)
	r, rerr := time.Parse(time.RFC3339, readUpdate)

	if perr == nil && rerr == nil && !p.Equal(r) {
		return p.After(r)
	}

	return recordedAt > readAt
}

// rereviewNote is the follow-up that has the review Task review the same head again, as the review reference's step 6
// has the coordinator send it when the fix round pushed nothing, so its answer is in the pull request's
// description/Verification (issue #2804).
func rereviewNote(fix store.Task, f FollowedRequest, head string) string {
	viewCmd := fmt.Sprintf("gh pr view %s", f.URL)
	if f.Kind == githost.GitLab {
		if f.Request.Number > 0 && f.Request.Repo.Path != "" {
			viewCmd = fmt.Sprintf("glab mr view %d -R %s", f.Request.Number, f.Request.Repo.Path)
		} else {
			viewCmd = fmt.Sprintf("glab mr view %s", f.URL)
		}
	}

	return fmt.Sprintf("Review pull request %s again at the same head %s.\n\nThe head is unchanged: fix-round Task %s "+
		"pushed no commit. It answered your findings in the pull request's description/Verification section; read it as "+
		"it stands now (`%s`), and judge each finding against it and the diff at this head. You only "+
		"review: never push.\n\n## The author's answer (Task %s)\n\n%s\n", f.URL, head, fix.ID, viewCmd, fix.ID,
		strings.TrimSpace(fix.Result.String))
}

// autoMergeNote is the follow-up that asks the author to turn auto-merge on once its review passed, as the review
// reference's step 5 has the coordinator ask it: only "if the spec permits it" (review round 1 of PR #2098).
func autoMergeNote(reviewID, pr, head string) string {
	return fmt.Sprintf("Review passed. Review Task %s found your pull request %s correct at head %s, and its checks "+
		"are green. Turn on auto-merge, pinned to that head, as your merge steps say, only if your spec permits it: a "+
		"spec whose only bar was that a review comes before the merge permits it now. If your spec says not to turn on "+
		"auto-merge, that the owner merges, or to ask before merging, leave auto-merge off and call `finish` saying so. "+
		"Otherwise call `finish` saying \"auto-merge on at <sha>\", or what the repository lacks for it.",
		reviewID, pr, short(head))
}

// reviewRoundWakeText is what a review_round escalation tells the coordinator.
func reviewRoundWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	at := fmt.Sprintf("pull request %s at head %s", str("pull_request"), short(str("head")))

	if str("state") == reviewRoundCIFix {
		return ciFixWakeText(e, p)
	}

	switch str("state") {
	case reviewRoundBodyUnchanged:
		if held, _ := p["held"].(bool); held {
			return fmt.Sprintf("Fix round Task %s of %s left the body on GitHub unchanged again after a send-back; "+
				"no re-review was started and the pull request is held for the owner: hypomnema tasks show %s --json",
				e.TaskID.String, at, e.TaskID.String)
		}

		if refused := str("follow_up_refused"); refused != "" {
			return fmt.Sprintf("Fix round Task %s of %s pushed no commit and the body on GitHub is unchanged; "+
				"no re-review was started, and sending the worker back was refused (%s): hypomnema tasks show %s --json",
				e.TaskID.String, at, refused, e.TaskID.String)
		}

		return fmt.Sprintf("Fix round Task %s of %s pushed no commit and the body on GitHub is unchanged; "+
			"no re-review was started and the worker was sent back with follow-up %s: hypomnema tasks show %s --json",
			e.TaskID.String, at, str("follow_up"), e.TaskID.String)
	case reviewRoundRereview:
		if refused := str("follow_up_refused"); refused != "" {
			return fmt.Sprintf("Fix round Task %s of %s pushed no commit, and the follow-up asking review Task %s to "+
				"review the same head again was refused (%s). A new review of this head is refused too: tell the owner "+
				"in one line that its review cannot be run again and why, and leave the pull request open with "+
				"auto-merge off, as the review reference's step 6 says: hypomnema tasks show %s --json",
				e.TaskID.String, at, str("review_task"), refused, str("review_task"))
		}

		return fmt.Sprintf("Fix round Task %s of %s pushed no commit: the control plane sent follow-up %s to review "+
			"Task %s, asking it to review the same head again with the author's answer. Nothing to do: its new verdict "+
			"wakes you. Keep the Run open: hypomnema tasks show %s --json", e.TaskID.String, at, str("follow_up"),
			str("review_task"), str("review_task"))
	case reviewRoundReady:
		return fmt.Sprintf("Review Task %s found %s correct with its checks green, auto-merge is off, and its author "+
			"task %s ended %s. The control plane asked nothing of it: the pull request is ready to merge. Follow this "+
			"Run's spec: merge it yourself if the spec says the coordinator merges it, else create a Task with "+
			"\"continues\": %q to turn on auto-merge if the spec permits it, or report it for the owner to merge; "+
			"keep the Run open until it merges: hypomnema tasks show %s --json", str("review_task"), at,
			e.TaskID.String, str("author_status"), e.TaskID.String, e.TaskID.String)
	}

	if str("state") == reviewRoundFix {
		if refused := str("refused"); refused != "" {
			return fmt.Sprintf("Review Task %s found %s incorrect, and the control plane could not create its fix "+
				"round (%s). Send the findings as the review reference's step 6 says, and keep the Run open: "+
				"hypomnema tasks show %s --json", str("review_task"), at, refused, str("review_task"))
		}

		return fmt.Sprintf("Review Task %s found %s incorrect: the control plane created fix Task %s, continuing task "+
			"%s, with its findings. Nothing to do: its end and the review of its new head wake you. Keep the Run open: "+
			"hypomnema tasks show %s --json", str("review_task"), at, str("fix_task"), e.TaskID.String, str("fix_task"))
	}

	if refused := str("follow_up_refused"); refused != "" {
		return fmt.Sprintf("Review Task %s found %s correct with its checks green, and auto-merge is off. A follow-up "+
			"asking task %s to turn it on was refused (%s): create a Task with \"continues\": %q that turns auto-merge "+
			"on, as the review reference's step 5 says: hypomnema tasks show %s --json", str("review_task"), at,
			e.TaskID.String, refused, e.TaskID.String, e.TaskID.String)
	}

	return fmt.Sprintf("Review Task %s found %s correct with its checks green, and auto-merge is off: the control "+
		"plane sent its worker follow-up %s, asking task %s to turn auto-merge on. Nothing to do: its end wakes you. "+
		"Keep the Run open: hypomnema tasks show %s --json", str("review_task"), at, str("follow_up"), e.TaskID.String,
		e.TaskID.String)
}

// ciFixWakeText is what a ci_fix review_round escalation tells the coordinator.
func ciFixWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	am := "with auto-merge off"
	if armed, _ := p["auto_merge"].(bool); armed {
		am = "with auto-merge on"
	}

	at := fmt.Sprintf("Pull request %s at head %s %s, %s", str("pull_request"), short(str("head")),
		str("reason"), am)

	if held, _ := p["held"].(bool); held {
		return fmt.Sprintf("%s, and it reached the review round limit: the control plane made no Task. Keep the Run "+
			"open and wait for the owner's decision: hypomnema tasks show %s --json", at, e.TaskID.String)
	}

	if refused := str("refused"); refused != "" {
		return fmt.Sprintf("%s. The control plane could not create the Task continuing task %s (%s): create a Task "+
			"with \"continues\": %q that fixes it, and keep the Run open: hypomnema tasks show %s --json", at,
			e.TaskID.String, refused, e.TaskID.String, e.TaskID.String)
	}

	return fmt.Sprintf("%s: the control plane created Task %s, continuing task %s, to fix it. Nothing to do: its end "+
		"and the review of its new head wake you. Keep the Run open: hypomnema tasks show %s --json", at,
		str("fix_task"), e.TaskID.String, str("fix_task"))
}
