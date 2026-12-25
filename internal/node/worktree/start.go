package worktree

import "context"

// Start is where a writing Task's worktree starts.
type Start struct{}

func (s Start) String() string { return "" }

// EnsureWriter makes or reuses the worktree of a Task that pushes to push.
func (m Maker) EnsureWriter(ctx context.Context, src Source, base, _, taskID, path string) (Start, error) {
	return Start{}, m.Ensure(ctx, src, base, taskID, path)
}
