//go:build unix

package shim

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// detach puts the shim in its own session, so it and its worker survive the
// daemon (Omnara runner_detach_unix.go; spike 1a: killing the daemon's group
// would kill the worker).
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// startDetached starts the command in a session of its own, out of the node's process group.
func startDetached(newCmd func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := newCmd()
	detach(cmd)

	return cmd, cmd.Start()
}

// Alive reports whether the process runs.
func Alive(pid int) bool {
	err := syscall.Kill(pid, 0)

	return err == nil || errors.Is(err, syscall.EPERM)
}

func killSignal() string { return syscall.SIGKILL.String() }

func GroupGone(pid int) bool {
	return pid > 1 && !Alive(pid) && errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
}

// Kill kills the shim's whole session group: the shim, the worker and what
// the worker started (durable-harness host.ts kills -pgid).
func Kill(pid int) error {
	if pid <= 1 {
		return errors.New("refusing to kill pid 0 or 1")
	}

	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}

	return nil
}

func signalOf(ps *os.ProcessState) string {
	ws, ok := ps.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return ""
	}

	return ws.Signal().String()
}

// codeSignal is the signal an exit code of 128+n stands for, as bubblewrap
// and bash report a child killed by signal n; empty for any other code.
func codeSignal(code int) string {
	const firstSignal, lastSignal = 1, 64 // SIGRTMAX on Linux
	if n := code - 128; n >= firstSignal && n <= lastSignal {
		return syscall.Signal(n).String()
	}

	return ""
}
