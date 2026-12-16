//go:build linux

package memlimit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// probeTimeout bounds each command of the probe; the node probes once, at its start, often while it is busy.
const probeTimeout = 10 * time.Second

// cgroupRoot is where cgroup v2 is mounted.
const cgroupRoot = "/sys/fs/cgroup"

// Probe finds whether the node can run its workers in WorkerSlice under a memory ceiling: systemd-run and systemctl
// are on PATH, cgroup v2 is mounted, the user's systemd manager has the memory controller (its
// user@<uid>.service/cgroup.controllers, which systemd fills from its Delegate=), and a scope can be started in the
// slice, with OOMPolicy=continue where the manager takes it. It then splits a delegated scope as a shim would
// (probeSplit), and the workers' scopes are split only when that worked (Limit.Split).
func Probe(ctx context.Context) Limit {
	return probe(ctx, cgroupRoot, os.Getuid(), runCommand, probeSplit)
}

func probe(ctx context.Context, root string, uid int,
	run func(ctx context.Context, argv ...string) ([]byte, error), split func(ctx context.Context, l Limit) error,
) Limit {
	systemdRun, err := exec.LookPath("systemd-run")
	if err != nil {
		return Limit{Reason: "systemd-run is not on PATH: the machine has no systemd"}
	}

	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return Limit{Reason: "systemctl is not on PATH: the machine has no systemd"}
	}

	busctl, err := exec.LookPath("busctl")
	if err != nil {
		return Limit{Reason: "busctl is not on PATH: a worker an earlier node started could not be moved into the slice"}
	}

	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		return Limit{Reason: "cgroup v2 is not mounted at " + root}
	}

	id := strconv.Itoa(uid)
	manager := filepath.Join(root, "user.slice", "user-"+id+".slice", "user@"+id+".service")

	raw, err := os.ReadFile(filepath.Join(manager, "cgroup.controllers")) //nolint:gosec // the kernel's file
	if err != nil {
		return Limit{Reason: "no systemd user manager runs for this user (user@" + id + ".service)"}
	}

	if !strings.Contains(" "+strings.TrimSpace(string(raw))+" ", " memory ") {
		return Limit{Reason: "the systemd user manager does not delegate the memory controller (user@" + id +
			".service has: " + strings.TrimSpace(string(raw)) + ")"}
	}

	l := Limit{SystemdRun: systemdRun, Systemctl: systemctl, Busctl: busctl, OOMPolicy: true,
		Slice: filepath.Join(manager, SlicePath(nodeproto.WorkerSlice))}

	// A scope that runs true proves the whole way: the user bus, the slice and the policy.
	scope := func(l Limit) error {
		argv := append(l.Scope("probe-"+strconv.FormatInt(time.Now().UnixNano(), 36), Limits{}), "true")

		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()

		out, err := run(ctx, argv...)
		if err != nil {
			line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
			if line == "" {
				line = err.Error()
			}

			return errors.New(line)
		}

		return nil
	}

	err = scope(l)
	if err != nil {
		// systemd before 253 takes no OOMPolicy= for a scope; it leaves the scope running after a kill in it anyway.
		l.OOMPolicy = false
		if again := scope(l); again != nil {
			return Limit{Reason: fmt.Sprintf("no scope could be started in %s: %v", nodeproto.WorkerSlice, err)}
		}
	}

	// A scope that cannot be split runs its shim and worker flat, as before: podman does not fail a container for
	// ending up in another cgroup (libpod/conmon_cgroup_linux.go:95-98 at 2d3f9b3943f8).
	delegated := Limit{SystemdRun: l.SystemdRun, OOMPolicy: l.OOMPolicy, Slice: l.Slice, Split: true}
	if err := split(ctx, delegated); err != nil {
		l.SplitReason = "a worker's scope could not be split: " + err.Error()

		return l
	}

	l.Split = true

	return l
}

// probeSplit starts a delegated scope whose process waits, splits it from outside with Split, with a pids limit, and
// kills it: the whole way a shim takes, but that the shim moves itself.
func probeSplit(ctx context.Context, l Limit) error {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	id := "probe-split-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	argv := append(l.Scope(id, Limits{}), sleep, "60")

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // systemd's own tool, found on PATH
	cmd.WaitDelay = time.Second

	if err := cmd.Start(); err != nil {
		return err
	}

	dir := ""

	defer func() {
		if dir != "" {
			_ = KillScope(dir)
		}

		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	// systemd-run moves itself into the scope, then executes sleep under the same pid.
	for dir == "" {
		if got, err := cgroupOf(cmd.Process.Pid); err == nil && OwnScope(got, id) {
			dir = got

			break
		}

		if err := pause(ctx); err != nil {
			return fmt.Errorf("the probe's process was not moved into its scope: %w", err)
		}
	}

	return Split(dir, cmd.Process.Pid, Limits{Pids: 64})
}

// cgroupOf is the cgroup directory of a process, under the cgroup v2 mount.
func cgroupOf(pid int) (string, error) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", err
	}

	path, err := unifiedPath(raw)
	if err != nil {
		return "", err
	}

	return filepath.Join(cgroupRoot, path), nil
}

// ScopeOf is the cgroup directory of a worker's scope in WorkerSlice, from its shim's pid, for its memory.events
// (ScopeOOMKills): the shim's cgroup, or the scope above it when the shim split its scope (ScopeAbove); an error for a
// shim that is not in a worker's scope of the slice.
func ScopeOf(pid int) (string, error) {
	dir, err := cgroupOf(pid)
	if err != nil {
		return "", err
	}

	scope := ScopeAbove(dir)
	if scope == "" {
		return "", fmt.Errorf("the shim %d is not in %s but in %s", pid, nodeproto.WorkerSlice, dir)
	}

	return scope, nil
}

// ScopeOOMKills is the oom_kill count of a scope's cgroup directory.
func ScopeOOMKills(dir string) (int64, error) {
	events, err := os.ReadFile(filepath.Join(dir, "memory.events")) //nolint:gosec // the kernel's file
	if err != nil {
		return 0, err
	}

	return OOMKills(events)
}

// ScopePidsHits is how many forks a scope's cgroup refused at its pids limit, from its pids.events, or its
// WorkerCgroup's when that says more. Before Linux 6.12 the kernel counts a refused fork only in the cgroup of the
// process that forked, not in its parents (kernel/cgroup/pids.c, pids_can_fork; 6.12 made pids.events hierarchical
// and added pids.events.local), so a split scope's own count misses its worker's hits there.
func ScopePidsHits(dir string) (int64, error) {
	events, err := os.ReadFile(filepath.Join(dir, "pids.events")) //nolint:gosec // the kernel's file
	if err != nil {
		return 0, err
	}

	hits, err := PidsHits(events)
	if err != nil {
		return 0, err
	}

	//nolint:gosec // the kernel's file
	if events, err := os.ReadFile(filepath.Join(dir, WorkerCgroup, "pids.events")); err == nil {
		if worker, err := PidsHits(events); err == nil && worker > hits {
			hits = worker
		}
	}

	return hits, nil
}

// OwnOOMKills is the oom_kill count of the calling process's worker scope (ownCounted), from its memory.events,
// which counts its descendants' kills too (Documentation/admin-guide/cgroup-v2.rst, "memory.events").
func OwnOOMKills() (int64, error) {
	dir, err := ownCounted()
	if err != nil {
		return 0, err
	}

	return ScopeOOMKills(dir)
}

// OwnPidsHits is how many forks the calling process's worker scope (ownCounted) refused at its pids limit
// (ScopePidsHits).
func OwnPidsHits() (int64, error) {
	dir, err := ownCounted()
	if err != nil {
		return 0, err
	}

	return ScopePidsHits(dir)
}

// ownCounted is the cgroup whose counts are the calling shim's worker's: its scope, even once the shim moved itself
// into the scope's SupervisorCgroup (ScopeAbove); else the cgroup it is in.
func ownCounted() (string, error) {
	dir, err := OwnCgroup()
	if err != nil {
		return "", err
	}

	if scope := ScopeAbove(dir); scope != "" {
		return scope, nil
	}

	return dir, nil
}

// OwnResources is what the calling process's worker scope (ownCounted) uses (ScopeResources), or nil when its cgroup
// cannot be found.
func OwnResources() *nodeproto.Resources {
	dir, err := ownCounted()
	if err != nil {
		return nil
	}

	return ScopeResources(dir)
}

// TrackOwnResources starts tracking the working-set memory peak of the calling process's worker scope (ownCounted)
// over a worker's run (issue #2287), or returns nil when its cgroup cannot be found.
func TrackOwnResources() *ResourceTracker {
	dir, err := ownCounted()
	if err != nil {
		return nil
	}

	return StartResourceTracker(dir, DefaultSampleInterval)
}

// unifiedPath is the cgroup v2 path in a /proc/<pid>/cgroup, the line "0::<path>".
func unifiedPath(raw []byte) (string, error) {
	for line := range bytes.Lines(raw) {
		if path, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("0::")); ok {
			return filepath.Clean("/" + string(path)), nil
		}
	}

	return "", errors.New("the process is in no cgroup v2")
}

// OwnCgroup is the cgroup directory of the calling process, from /proc/self/cgroup: a shim records it when it is its
// Dispatch's own scope (OwnScope), so a stop can later prove the scope empty.
func OwnCgroup() (string, error) {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}

	path, err := unifiedPath(raw)
	if err != nil {
		return "", err
	}

	return filepath.Join(cgroupRoot, path), nil
}

// ScopeDir is the cgroup directory of the Dispatch's scope, found by its unit's name in the user's systemd manager, as
// t3code's AgentScope.kill finds the scope it kills (apps/server/src/process/agentScope.ts:371-428 at 4374266d290a:
// `systemctl --user show <unit> --property=ActiveState,ControlGroup`, and only an active one). It is the scope only
// when it is the Dispatch's own in WorkerSlice (OwnScope).
func (l Limit) ScopeDir(ctx context.Context, dispatchID string) (string, error) {
	if !l.On() {
		return "", errors.New("the workers' memory is not limited")
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	unit := ScopeName(dispatchID)

	out, err := runCommand(ctx, l.Systemctl, "--user", "show", unit, "--property=ActiveState,ControlGroup")
	if err != nil {
		return "", fmt.Errorf("reading %s: %w: %s", unit, err, strings.TrimSpace(string(out)))
	}

	values := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[key] = value
		}
	}

	if state := values["ActiveState"]; state != "active" {
		return "", fmt.Errorf("%s is %q, not active", unit, state)
	}

	dir := filepath.Join(cgroupRoot, filepath.Clean("/"+values["ControlGroup"]))
	if values["ControlGroup"] == "" || !OwnScope(dir, dispatchID) {
		return "", fmt.Errorf("%s is in %q, not in its scope of %s", unit, values["ControlGroup"], nodeproto.WorkerSlice)
	}

	return dir, nil
}

// KillScope kills every process of a scope's cgroup and its descendants at once, with the kernel's cgroup.kill
// (Linux 5.14 and later; Documentation/admin-guide/cgroup-v2.rst), as t3code's AgentScope.kill and Nomad's process
// wrangler at a task's stop do (client/lib/proclib/wrangler.go:67-86 at e69216abad09). Only a Dispatch's own scope is
// killed: the caller checks it with OwnScope.
func KillScope(dir string) error {
	return os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0o600)
}
