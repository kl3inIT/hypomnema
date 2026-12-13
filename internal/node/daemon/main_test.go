package daemon_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// TestMain runs the confinement helper that a Git worktree's removal starts as this binary (diskguard.ScopedCommand).
func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == diskguard.ScopedSubcommand {
		if err := diskguard.ScopedExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(tests.Run())
}
