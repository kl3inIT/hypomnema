//go:build unix

package worktree

import "os"

// syncDir fsyncs dir so a renamed snapshot patch outlives a crash (issue #2709).
func syncDir(dir string) error {
	handle, err := os.Open(dir) //nolint:gosec // the node's own snapshot directory
	if err != nil {
		return err
	}

	err = handle.Sync()
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}

	return err
}
