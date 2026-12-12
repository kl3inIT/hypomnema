//go:build !linux

package tempns

import "context"

// Probe says the isolation is off: bubblewrap is Linux's. A worker on
// macOS isolates temp through TMPDIR only (its Dispatch's directory) and /tmp
// stays shared, as Codex and Claude Code do there (issue #2667).
func Probe(context.Context, string) Isolation {
	return Isolation{Reason: "bubblewrap runs on Linux only; workers use their own directory through TMPDIR and /tmp is shared"}
}
