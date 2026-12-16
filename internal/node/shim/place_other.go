//go:build !linux

package shim

import (
	"io"
	"os/exec"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
)

// placeWorker does nothing off Linux, where no worker runs in a scope and the daemon never sets limits.
func placeWorker(*exec.Cmd, *memlimit.Limits, string, io.Writer) func() { return func() {} }
