package worker

import (
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
)

// StartedAt is a new worktree the node started from the head of the Task's branch on the host (issue #2955), and the
// local commits it kept beside it; or, with Existing, one already on the node, which lacks Lacking commits of the host's
// branch.
type StartedAt struct {
	Commit   string       `json:"commit"`
	Kept     []KeptCommit `json:"kept,omitempty"`
	Existing bool         `json:"existing,omitempty"`
	Lacking  int          `json:"lacking,omitempty"`
}

// KeptCommit is a kept head and how many of its commits the worktree lacks.
type KeptCommit struct {
	Commit  string `json:"commit"`
	Commits int    `json:"commits"`
}

// worktreeStart is the start as the node hands it to its prompt.
func (a StartedAt) worktreeStart() worktree.Start {
	branch := worktree.Branch(texts.TaskID)
	if a.Existing {
		return worktree.Start{
			Existing: true, Commit: a.Commit, Push: branch, Host: &worktree.HostState{OnHost: true, Lacking: a.Lacking},
		}
	}

	s := worktree.Start{Commit: a.Commit, Base: "main", Push: branch, OnHost: true, Branch: branch}
	for _, k := range a.Kept {
		s.Kept = append(s.Kept, worktree.Kept{
			Ref: worktree.TaskKeptPrefix(texts.TaskID) + k.Commit, Commit: k.Commit, Commits: k.Commits,
		})
	}

	return s
}
