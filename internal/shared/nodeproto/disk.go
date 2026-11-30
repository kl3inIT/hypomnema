package nodeproto

type DiskSpace struct {
	FreeBytes  *int64 `json:"free_bytes,omitempty"`
	FloorBytes int64  `json:"floor_bytes"`
	TrimBytes  int64  `json:"trim_bytes"`
	SampleAt   int64  `json:"sample_at,omitempty"`
	// Blocked says the node trimmed every cache it manages and the volume is still below its floor (issue #1017):
	// what the control plane tells the owner of. Set in a heartbeat only.
	Blocked bool `json:"blocked,omitempty"`
}

func (d DiskSpace) AllowsWork() bool {
	return d.FreeBytes != nil && *d.FreeBytes >= d.FloorBytes
}

func (d DiskSpace) Valid() bool {
	return d.FloorBytes > 0 && d.TrimBytes >= d.FloorBytes && (d.FreeBytes == nil || *d.FreeBytes >= 0)
}

const CleanupBatchSize = 32

type WorktreePath struct {
	RunID  string `json:"run_id"`
	TaskID string `json:"task_id"`
	Path   string `json:"path"`
}

type CleanupCheck struct {
	ID    string         `json:"id"`
	Paths []WorktreePath `json:"paths"`
	// OpenRuns says the node removes an open Run's worktree only by the rule of issue #1472, section 1: at the
	// merged head the answer gives, and while it holds no ignored file but node_modules folders. Without it the
	// control plane lets no open Run's worktree go, so a node that predates the rule never removes one.
	OpenRuns bool `json:"open_runs,omitempty"`
}

// The reasons the control plane keeps an open Run's worktree (issue #1472, section 1), as the node's record says
// them.
const (
	// KeepInUse: a Dispatch of the worktree has not settled.
	KeepInUse = "in-use"
	// KeepUnmerged: its Task's pull request is open, or was closed without a merge.
	KeepUnmerged = "unmerged"
	// KeepUnknown: whether its pull request merged, or at which head, is not known.
	KeepUnknown = "unknown"
)

type CleanupWorktree struct {
	WorktreePath
	HasRepo    bool     `json:"has_repo"`
	Dispatches []string `json:"dispatches"`
	Accepted   []string `json:"accepted,omitempty"`
	// MergedHead is set for an open Run's worktree only: the commit its Task's pull request merged at. The node
	// removes the worktree only when its HEAD is that commit.
	MergedHead string `json:"merged_head,omitempty"`
	// Keep says why an open Run's worktree stays (KeepInUse, KeepUnmerged, KeepUnknown); Accepted is then empty.
	Keep string `json:"keep,omitempty"`
}

// ValidCommit says whether s is a full commit id in lower case: SHA-1 or SHA-256.
func ValidCommit(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

type CleanupAck struct {
	ID        string            `json:"id"`
	Worktrees []CleanupWorktree `json:"worktrees"`
	Protected *[]string         `json:"protected,omitempty"`
	Split     bool              `json:"split,omitempty"`
}
