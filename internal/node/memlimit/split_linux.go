//go:build linux

package memlimit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// Split splits the worker's scope dir in two cgroups, as systemd's docs/CGROUP_DELEGATION.md (at 22853e3a:358-371)
// tells a delegated unit's executor to and podman's --cgroups=split does: it moves the process pid, the shim, into
// SupervisorCgroup, turns the memory and pids controllers on for both, and writes limits on WorkerCgroup, where the
// worker is started next. The shim moves first, as cgroup v2 refuses controllers for the children of a cgroup that
// holds a process (the no-processes-in-inner-nodes rule, :46-53 there). A limit of 0 is left as the kernel has it.
// The scope must be delegated (Delegate=), or systemd may reset its cgroup.subtree_control
// (systemd.resource-control(5), Delegate=).
func Split(dir string, pid int, limits Limits) error {
	supervisor, worker := filepath.Join(dir, SupervisorCgroup), filepath.Join(dir, WorkerCgroup)
	for _, sub := range []string{supervisor, worker} {
		if err := os.Mkdir(sub, 0o755); err != nil && !errors.Is(err, os.ErrExist) { //nolint:gosec // a cgroup
			return fmt.Errorf("making %s: %w", sub, err)
		}
	}

	writes := []struct{ file, value string }{
		{filepath.Join(supervisor, "cgroup.procs"), strconv.Itoa(pid)},
		{filepath.Join(dir, "cgroup.subtree_control"), "+memory +pids"},
	}
	if limits.Memory > 0 {
		writes = append(writes, struct{ file, value string }{
			filepath.Join(worker, "memory.max"), strconv.FormatInt(limits.Memory, 10),
		})
	}

	if limits.Pids > 0 {
		writes = append(writes, struct{ file, value string }{
			filepath.Join(worker, "pids.max"), strconv.FormatInt(limits.Pids, 10),
		})
	}

	for _, w := range writes {
		if err := os.WriteFile(w.file, []byte(w.value), 0o600); err != nil {
			return fmt.Errorf("writing %s to %s: %w", w.value, w.file, err)
		}
	}

	return nil
}

// SplitOwn splits the calling shim's scope, the Dispatch dispatchID's own in WorkerSlice, with Split, and returns its
// WorkerCgroup opened for a start straight into it (clone3's CLONE_INTO_CGROUP, Linux 5.7 and later, as
// syscall.SysProcAttr's UseCgroupFD asks), for the caller to close.
func SplitOwn(dispatchID string, limits Limits) (int, error) {
	dir, err := OwnCgroup()
	if err != nil {
		return -1, err
	}

	if !OwnScope(dir, dispatchID) {
		return -1, fmt.Errorf("the shim is in %s, not in its Dispatch's own scope of the workers' slice", dir)
	}

	if err := Split(dir, os.Getpid(), limits); err != nil {
		return -1, err
	}

	fd, err := unix.Open(filepath.Join(dir, WorkerCgroup), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("opening %s: %w", WorkerCgroup, err)
	}

	return fd, nil
}
