package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// The values of NewTask.PRBase (issue #690): the pull request of a Task that starts from another branch targets
// that branch, stacked, or the Run's base.
const (
	PRBaseStartFrom = "start_from"
	PRBaseRunBase   = "run_base"
)

// taskBranches are the branches a Task works with, as stored: an empty one is the default (its own hyp/<id>, the
// Run's base, the Run's repository).
type taskBranches struct {
	continues, push, pushRepo, start, prBase string
}

// TaskPushBranch is the branch a Task's publish_branch pushes to: the branch it continues, else its own.
func TaskPushBranch(id, push string) string {
	if push != "" {
		return push
	}

	return "hyp/" + id
}

func pushBranchOf(t store.Task) string { return TaskPushBranch(t.ID, t.PushBranch.String) }

// resolveBranches checks a new Task's branches and turns them into what is stored (issue #690). A Task that
// continues another works on that Task's branch and pushes into it, so its pull request takes the commits, as
// Orca's PR worktree pushes to the PR's head (pr-start-point.ts:226-245) and t3code's sets its upstream to it
// (GitManager.ts:1013-1069). One that starts from a branch makes its worktree there and opens its pull request
// against it or the Run's base, as t3code's baseRef for stacked work (orchestrator-mcp-server.md:354-355).
func resolveBranches(ctx context.Context, q *store.Queries, run store.Run, nt NewTask) (taskBranches, error) {
	if nt.reviewBase != "" && nt.reviewBase != run.Base.String {
		if !ValidBranchName(nt.reviewBase) {
			return taskBranches{}, fmt.Errorf("%w: %q is not a branch name", ErrInvalid, nt.reviewBase)
		}

		return taskBranches{prBase: nt.reviewBase}, nil
	}

	// A review the coordinator makes of a stacked pull request names the pull request's target now as start_from: the
	// branch its author opened it against is gone once the parent merged and the host retargeted it (issue #2663).
	if nt.reviewBase == "" && nt.ReviewOf != "" && reviewerProfile(nt.Profile) && nt.StartFrom == "" {
		author, err := q.GetTask(ctx, nt.ReviewOf)
		if err != nil {
			return taskBranches{}, notFound(err, "task", nt.ReviewOf)
		}

		if base := author.PrBase.String; base != "" && base != run.Base.String {
			return taskBranches{}, fmt.Errorf("%w: review %q of task %s, whose pull request was opened against %s: "+
				"name the pull request's target branch now as start_from (gh pr view <url> --json baseRefName)",
				ErrInvalid, nt.Ref, author.ID, base)
		}
	}

	if nt.Continues == "" && nt.StartFrom == "" && nt.PRBase == "" {
		return taskBranches{}, nil
	}

	switch {
	case run.Repo.String == "":
		return taskBranches{}, fmt.Errorf("%w: task %q names a branch, but run %s has no repository",
			ErrInvalid, nt.Ref, run.ID)
	case nt.Continues != "" && (nt.StartFrom != "" || nt.PRBase != ""):
		return taskBranches{}, fmt.Errorf("%w: task %q continues a task: it takes neither start_from nor pr_base",
			ErrInvalid, nt.Ref)
	case nt.PRBase != "" && nt.StartFrom == "":
		return taskBranches{}, fmt.Errorf("%w: task %q names pr_base without start_from", ErrInvalid, nt.Ref)
	case nt.PRBase != "" && nt.PRBase != PRBaseStartFrom && nt.PRBase != PRBaseRunBase:
		return taskBranches{}, fmt.Errorf("%w: task %q: pr_base is %s or %s", ErrInvalid, nt.Ref,
			PRBaseStartFrom, PRBaseRunBase)
	case nt.Continues != "":
		return continuedBranches(ctx, q, run, nt)
	}

	start, err := startBranch(ctx, q, run, nt.StartFrom)
	if err != nil {
		return taskBranches{}, err
	}

	if start == run.Base.String {
		return taskBranches{}, nil
	}

	b := taskBranches{start: start}
	if nt.PRBase != PRBaseRunBase {
		b.prBase = start
	}

	return b, nil
}

// continuedBranches are the branches of a Task that continues nt.Continues: it starts from and pushes to that Task's
// branch (or the pull request's real head branch and fork repository when a fix round supplies them, issue #2278),
// and a pull request it has to open targets what the earlier Task's targeted.
func continuedBranches(ctx context.Context, q *store.Queries, run store.Run, nt NewTask) (taskBranches, error) {
	earlier, earlierRun, err := repoTask(ctx, q, run, nt.Continues)
	if err != nil {
		return taskBranches{}, err
	}

	push := pushBranchOf(earlier)
	if nt.pushBranch != "" {
		if !ValidBranchName(nt.pushBranch) {
			return taskBranches{}, fmt.Errorf("%w: %q is not a branch name", ErrInvalid, nt.pushBranch)
		}

		push = nt.pushBranch
	}

	pushRepo := earlier.PushRepo.String
	if nt.pushRepo != "" {
		pushRepo = nt.pushRepo
	}

	if strings.EqualFold(pushRepo, run.Repo.String) {
		pushRepo = ""
	}

	if err := branchFree(ctx, q, run.RepoHost.String, or(pushRepo, run.Repo.String), push, ""); err != nil {
		return taskBranches{}, err
	}

	b := taskBranches{continues: earlier.ID, push: push, pushRepo: pushRepo, start: push}
	if base := or(earlier.PrBase.String, earlierRun.Base.String); base != run.Base.String {
		b.prBase = base
	}

	return b, nil
}

// startBranch checks the branch a Task starts from. A Task's branch hyp/<id> is the branch that Task pushes to, so
// starting from a Task that continues another starts from the branch they share.
func startBranch(ctx context.Context, q *store.Queries, run store.Run, name string) (string, error) {
	if !ValidBranchName(name) {
		return "", fmt.Errorf("%w: %q is not a branch name", ErrInvalid, name)
	}

	id, ok := strings.CutPrefix(name, "hyp/")
	if !ok {
		return name, nil
	}

	parent, _, err := repoTask(ctx, q, run, id)
	if err != nil {
		return "", err
	}

	return pushBranchOf(parent), nil
}

// repoTask is the Task id, of any Run of run's repository: a Task of a finished Run still has its branch.
func repoTask(ctx context.Context, q *store.Queries, run store.Run, id string) (store.Task, store.Run, error) {
	t, err := q.GetTask(ctx, id)
	if err != nil {
		return store.Task{}, store.Run{}, notFound(err, "task", id)
	}

	r, err := q.GetRun(ctx, t.RunID)
	if err != nil {
		return store.Task{}, store.Run{}, notFound(err, "run", t.RunID)
	}

	if r.RepoHost.String != run.RepoHost.String || !strings.EqualFold(r.Repo.String, run.Repo.String) {
		return store.Task{}, store.Run{}, fmt.Errorf("%w: task %s works on %s/%s, not on run %s's repository %s/%s",
			ErrConflict, id, r.RepoHost.String, r.Repo.String, run.ID, run.RepoHost.String, run.Repo.String)
	}

	return t, r, nil
}

// branchFree fails when an unfinished Task other than except pushes to branch on (host, repo): two workers pushing to
// one branch would race, as t3code refuses a second worktree on an existing branch (ThreadLaunchService.ts:443-448).
// The node's push is never forced, so a push on a branch that moved is refused anyway.
func branchFree(ctx context.Context, q *store.Queries, host, repo, branch, except string) error {
	other, err := q.UnfinishedTaskPushingTo(ctx, store.UnfinishedTaskPushingToParams{
		Except: except, RepoHost: host, Repo: repo, Branch: branch,
	})

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("reading the tasks that push to %s: %w", branch, err)
	default:
		return fmt.Errorf("%w: task %s, which is not finished, already pushes to %s", ErrConflict, other, branch)
	}
}

// ValidBranchName reports whether name is a branch name git takes (git check-ref-format --branch), and one that
// cannot be read as an option.
func ValidBranchName(name string) bool {
	if name == "" || len(name) > 255 || name == "@" || name == "HEAD" || strings.HasPrefix(name, "-") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") ||
		strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, " ~^:?*[\\") {
		return false
	}

	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return false
		}
	}

	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}

	return true
}
