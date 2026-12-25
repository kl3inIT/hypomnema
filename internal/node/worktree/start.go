package worktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// KeptRefPrefix is the hidden Git ref namespace for the head of a local Task branch a new worktree did not start
// from: refs/hypomnema/kept/<task>/<sha> (issue #2955).
const KeptRefPrefix = "refs/hypomnema/kept/"

// TaskKeptPrefix returns the hidden ref prefix for every kept head of taskID.
func TaskKeptPrefix(taskID string) string { return KeptRefPrefix + taskID + "/" }

// untoldRef marks a worktree made with kept heads that no worker has been told of yet: a launch may fail between the
// two, and then the refs and HEAD look as after a worker that chose not to merge them (issue #2971). Git keeps a
// refs/worktree/ ref per worktree and removes it with the worktree.
const untoldRef = "refs/worktree/hypomnema/untold"

// Start is where the worktree of a Task that writes is: where a new one started, or that it was already there.
type Start struct {
	// Existing says the worktree was already there; it was left as it is.
	Existing bool
	// Commit is the worktree's HEAD; empty for an existing one whose HEAD could not be read.
	Commit string
	// Base is the start branch and Push the branch the Task pushes to; OnHost says the host has Push.
	Base, Push string
	OnHost     bool
	// Branch is the Task's local branch, and Kept its earlier heads, which the worker is still to be told of.
	Branch string
	Kept   []Kept
	// Host is what the host has that an existing worktree lacks; nil when the Dispatch goes on in its session.
	Host *HostState
}

// HostState is what the host has on the Task's push branch, next to an existing worktree.
type HostState struct {
	// Unread says the node could not tell; OnHost, that the host has the branch, with Lacking commits the worktree
	// does not have.
	Unread, OnHost bool
	Lacking        int
}

// Kept is a head the Task's local branch had in the node's mirror, with commits the worktree lacks.
type Kept struct {
	Ref, Commit string
	Commits     int
}

// String says it to the worker, as the rest of "a git worktree of R on branch B, ..."; empty for the zero Start.
func (s Start) String() string {
	var b strings.Builder

	switch {
	case s.Existing && s.Commit == "":
		b.WriteString("already here." + s.Host.sentences(s.Push))
	case s.Existing:
		b.WriteString("already here, now at commit " + s.Commit + "." + s.Host.sentences(s.Push))
	case s.Commit == "":
		return ""
	case s.OnHost:
		fmt.Fprintf(&b, "started from commit %s, then the head of `%s` on the host.", s.Commit, s.Push)
	case len(s.Kept) > 0:
		fmt.Fprintf(&b, "started from %s; the host has no `%s`.", s.Base, s.Push)
	default:
		fmt.Fprintf(&b, "started from %s.", s.Base)
	}

	for _, k := range s.Kept {
		commits, are, them := "commits", "They are", "them"
		if k.Commits == 1 {
			commits, are, them = "commit", "It is", "it"
		}
		fmt.Fprintf(&b, " This node's copy of the repository had a local `%s` at `%s`, with %d %s this worktree lacks, "+
			"copied from the host earlier or made on this node. %s kept at `%s`: read %s (`git log HEAD..%s`) and merge "+
			"only what the task still needs.", s.Branch, k.Commit, k.Commits, commits, are, k.Ref, them, k.Ref)
	}

	return b.String()
}

// sentences tell a new session what to check before it edits a worktree it did not make; empty for nil.
func (h *HostState) sentences(push string) string {
	if h == nil {
		return ""
	}

	text := " This directory may hold changes that are not committed: check `git status` before you edit, and discard " +
		"none you did not make."
	switch {
	case h.Unread:
		text += fmt.Sprintf(" The node could not read `%s` from the host, which may have commits this worktree lacks.", push)
	case !h.OnHost:
		text += fmt.Sprintf(" The host has no `%s`.", push)
	case h.Lacking > 0:
		commits, them := "commits", "them"
		if h.Lacking == 1 {
			commits, them = "commit", "it"
		}
		text += fmt.Sprintf(" `%s` on the host has %d %s this worktree lacks: merge %s with "+
			"`git fetch origin %s && git merge FETCH_HEAD`.", push, h.Lacking, commits, them, push)
	}

	return text
}

// EnsureWriter is Ensure for a Task that writes and pushes to push (issue #2955). A new worktree starts from the head
// of push on the host, or from base when the host has no such branch, never from a local branch left in the mirror:
// the push is never forced, so any other start ends in a merge. OpenHands (issue_resolver.py:649-656) and Gitpod
// (git.go:263) set the local branch to the host's too. The local branch's own commits are kept under a ref first. An
// existing worktree is not moved, and CompareWithHost says what it lacks.
func (m Maker) EnsureWriter(ctx context.Context, src Source, base, push, taskID, path string) (Start, error) {
	if push == "" {
		return Start{}, fmt.Errorf("the Task %s has no branch to push to", taskID)
	}

	return m.ensure(ctx, src, base, push, taskID, path)
}

// CompareWithHost adds to start, an existing worktree's, what the host has on push that the worktree lacks, for a
// Dispatch that starts a new session there (issue #2955). It runs the fetch a new worktree gets, under the same mirror
// lock and limits, and changes nothing in the worktree, which may hold the only copy of unpushed and uncommitted work. A
// host it cannot read is told to the worker, and fails no launch.
func (m Maker) CompareWithHost(ctx context.Context, src Source, push, path string, start Start) (Start, error) {
	start.Push = push

	host, err := m.hostState(ctx, src, push, path, start.Commit)
	if ctx.Err() != nil {
		return Start{}, ctx.Err()
	}
	if err != nil {
		host = HostState{Unread: true}
		if m.Logger != nil {
			m.Logger.WarnContext(ctx, "could not compare an existing worktree with its host",
				slog.String("event", "node.worktree_compare_failed"), slog.String("worktree", path),
				slog.String("error", err.Error()))
		}
	}
	start.Host = &host

	return start, nil
}

func (m Maker) hostState(ctx context.Context, src Source, push, path, head string) (HostState, error) {
	if head == "" {
		return HostState{}, errors.New("the worktree's HEAD could not be read")
	}

	mirror := m.mirrorPath(src.Repo)
	lock, err := m.lockMirror(ctx, mirror)
	if err != nil {
		return HostState{}, err
	}
	defer func() { _ = lock.Close() }()

	git := m.git(lock)
	if err := m.updateMirror(ctx, git, src, mirror); err != nil {
		return HostState{}, err
	}
	// The mirror's fetch prunes, so a branch the host no longer has is gone here too.
	onHost, err := git.resolve(ctx, mirror, "refs/remotes/origin/"+push)
	if err != nil || onHost == "" {
		return HostState{}, err
	}
	lacking, err := git.commitsLacking(ctx, path, head, onHost)

	return HostState{OnHost: true, Lacking: lacking}, err
}

// existingStart describes a worktree that is already there. One whose HEAD or kept heads cannot be read still
// launches.
func (m Maker) existingStart(ctx context.Context, taskID, path string) Start {
	git := m.git(nil)
	start := Start{Existing: true, Branch: Branch(taskID)}

	head, err := git.resolve(ctx, path, "HEAD")
	if err != nil || head == "" {
		return start
	}
	start.Commit = head

	untold, err := git.resolve(ctx, path, untoldRef)
	if err == nil && untold != "" {
		start.Kept, err = git.keptHeads(ctx, path, taskID, head)
	}
	if err != nil && m.Logger != nil {
		m.Logger.WarnContext(ctx, "could not read the kept commits of an existing worktree",
			slog.String("event", "node.worktree_kept_unread"), slog.String("worktree", path),
			slog.String("error", err.Error()))
	}

	return start
}

// KeptTold records that a worker of the worktree at path was given the sentences on its kept heads.
func (m Maker) KeptTold(ctx context.Context, path string) error {
	return m.git(nil).run(ctx, path, nil, "update-ref", "-d", untoldRef)
}

func addFromHost(ctx context.Context, git mirrorGit, mirror, base, push, taskID, path string) (Start, error) {
	start := Start{Base: base, Push: push, Branch: Branch(taskID)}

	var err error
	if start.Commit, err = git.resolve(ctx, mirror, "refs/remotes/origin/"+push); err != nil {
		return Start{}, err
	}
	start.OnHost = start.Commit != ""
	if !start.OnHost {
		if start.Commit, err = git.resolve(ctx, mirror, "refs/remotes/origin/"+base); err != nil {
			return Start{}, err
		}
	}
	if start.Commit == "" {
		return Start{}, errNoBranch(base)
	}

	if err := keepLocal(ctx, git, mirror, taskID, start.Commit); err != nil {
		return Start{}, err
	}
	// Read back from the refs, so that a start made again after an interruption still names what the first one kept.
	if start.Kept, err = git.keptHeads(ctx, mirror, taskID, start.Commit); err != nil {
		return Start{}, err
	}

	err = git.run(ctx, mirror, nil, "worktree", "add", "--no-track", "-B", start.Branch, path, start.Commit)
	if err == nil && len(start.Kept) > 0 {
		err = git.run(ctx, path, nil, "update-ref", untoldRef, start.Commit)
	}

	return start, err
}

func errNoBranch(name string) error {
	return fmt.Errorf("the branch %s does not exist on the repository's host", name)
}

// keepLocal gives the Task's local branch a ref of its own when it has commits start lacks.
func keepLocal(ctx context.Context, git mirrorGit, mirror, taskID, start string) error {
	local, err := git.resolve(ctx, mirror, "refs/heads/"+Branch(taskID))
	if err != nil || local == "" {
		return err
	}
	lacking, err := git.commitsLacking(ctx, mirror, start, local)
	if err != nil || lacking == 0 {
		return err
	}

	return git.run(ctx, mirror, nil, "update-ref", TaskKeptPrefix(taskID)+local, local)
}

// keptHeads lists the Task's kept heads that have commits start lacks.
func (git mirrorGit) keptHeads(ctx context.Context, mirror, taskID, start string) ([]Kept, error) {
	out, err := git.read(ctx, mirror, "for-each-ref", "--format=%(refname) %(objectname)", TaskKeptPrefix(taskID))
	if err != nil {
		return nil, fmt.Errorf("listing kept refs for %s: %w", taskID, err)
	}

	var kept []Kept
	for line := range strings.Lines(string(out)) {
		ref, sha, _ := strings.Cut(strings.TrimSpace(line), " ")
		lacking, err := git.commitsLacking(ctx, mirror, start, sha)
		if err != nil {
			return nil, err
		}
		if lacking > 0 {
			kept = append(kept, Kept{Ref: ref, Commit: sha, Commits: lacking})
		}
	}

	return kept, nil
}

// commitsLacking counts the commits of head that start lacks.
func (git mirrorGit) commitsLacking(ctx context.Context, dir, start, head string) (int, error) {
	out, err := git.read(ctx, dir, "rev-list", "--count", start+".."+head)
	if err != nil {
		return 0, fmt.Errorf("counting the commits of %s that %s lacks: %w", head, start, err)
	}

	return strconv.Atoi(strings.TrimSpace(string(out)))
}
