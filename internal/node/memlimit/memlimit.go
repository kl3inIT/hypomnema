// Package memlimit puts one memory ceiling over every worker of a node
// (issue #1313). On 2026-11-27 a node's workers filled all the memory of a
// machine without swap that also ran production services; the kernel kept
// reclaiming page cache, never killed anything, and the machine hung until a
// hard reboot.
//
// Every worker, its shim and everything it spawns, runs in a transient
// systemd user scope of its own, hypomnema-worker-<dispatch>.scope, inside
// one slice, nodeproto.WorkerSlice; the node daemon stays outside it, so a
// kill inside the slice never takes the daemon down. This is Buildkite's
// Elastic CI Stack, which runs its agent's jobs in buildkite-agent.slice
// with MemoryHigh, MemoryMax and MemorySwapMax
// (packer/linux/stack/conf/bin/bk-install-elastic-stack.sh:621-635 at 3780df0), with
// the slice's MemoryMax set to the node's allocatable memory, which the
// control plane computes (Kubernetes' allocatable, issue #731) and sends at
// hello and with each heartbeat's acknowledgement. MemoryHigh is the same
// value, as Buildkite's defaults give both the same (templates/aws-stack.yml:
// 477-494): a live check found that with MemoryHigh at 90% a worker growing
// past it stays throttled between the two for 15 minutes and more, never
// killed, while with both equal the kernel kills it within a second (the
// owner chose that, 2026-11-28). MemorySwapMax is 0. A worker's tree gets
// its profile's limits.memory and limits.pids as memory.max and pids.max, or
// defaults when the profile sets none (ScopeLimits, issue #2576), so one
// worker's fork storm cannot fill the slice the others share.
//
// The scope is delegated (Delegate=memory pids) and split in two cgroups
// (issue #2576 item 3): the shim moves itself into supervisor/ and starts
// its worker straight into worker/, which alone carries the limits, so a
// worker at its pids or memory limit does not take its shim with it, as
// Kubernetes keeps the kubelet apart from kubepods and containerd its shim
// apart from the container (Split). cgroup v2 lets no process stay in a
// cgroup whose controllers are enabled for its children, so the shim cannot
// stay in the scope's own cgroup (systemd docs/CGROUP_DELEGATION.md, the
// no-processes-in-inner-nodes rule). Where the probe could not split a
// scope, the shim shares one flat scope with its worker, which then carries
// the limits, as before.
//
// The shim reads its scope's memory.events when its worker exits: an
// oom_kill there is a process of this worker the kernel killed for memory,
// whichever limit it went over, and the Dispatch says oom_killed, as
// Kubernetes says OOMKilled (containerd internal/cri/server/events.go:194-236
// reads the container's memory.events oom_kill the same way). The scope
// keeps OOMPolicy=continue, so systemd does not stop the shim with the
// process the kernel killed, and the shim reads the count before its scope
// is collected (containerd's note 3 there: a scope's cgroup goes with its
// last process).
//
// A worker an earlier daemon started outside the slice is moved into its own
// scope there when the new daemon adopts it (Adopt), so no worker runs outside
// the ceiling after the node updates itself. A ceiling of 0 from the control
// plane never lifts the one applied.
//
// Without systemd, or where the user manager does not delegate the memory
// controller, the node runs its workers as before, says so once in its log
// and at each hello, and the Machines page shows "Memory not limited".
package memlimit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Limit is whether the node's workers run in WorkerSlice, and how.
type Limit struct {
	// SystemdRun starts a worker's scope and Systemctl sets the slice's properties; empty SystemdRun: off.
	SystemdRun string
	Systemctl  string
	// Busctl starts the scope of a worker an earlier daemon started (Adopt), with the processes it already has.
	Busctl string
	// OOMPolicy says the user manager takes OOMPolicy= for a scope (systemd 253 and later); an earlier one has
	// no OOM policy for scopes, and leaves a scope running after a kill in it anyway.
	OOMPolicy bool
	// Reason says why it is off.
	Reason string
	// Slice is WorkerSlice's cgroup directory, whose use the node reports with each heartbeat (issue #2287 part 5);
	// empty when it is off.
	Slice string
	// Split says a scope is delegated and its shim splits it into SupervisorCgroup and WorkerCgroup, the latter with
	// the limits (issue #2576 item 3); false: the shim and its worker share one flat scope with the limits.
	Split bool
	// SplitReason says why Split is false while the limit is on.
	SplitReason string
}

// On says the workers run in WorkerSlice.
func (l Limit) On() bool { return l.SystemdRun != "" }

// Hello is what the node says of it at its hello.
func (l Limit) Hello() *nodeproto.MemoryLimit {
	if l.On() {
		return &nodeproto.MemoryLimit{On: true}
	}

	return &nodeproto.MemoryLimit{Reason: l.Reason}
}

// ScopeName is the transient scope a Dispatch's worker runs in.
func ScopeName(dispatchID string) string { return "hypomnema-worker-" + dispatchID + ".scope" }

// SupervisorCgroup and WorkerCgroup are the two cgroups a split scope holds: the shim (and an adopted worker's holder)
// in the first, the worker and everything it spawns in the second, with the limits (systemd's docs/CGROUP_DELEGATION.md
// "supervisor/" beside each container's "payload-xyz/", at 22853e3a:369-371).
const (
	SupervisorCgroup = "supervisor"
	WorkerCgroup     = "worker"
)

// ScopeAbove is the worker's scope in WorkerSlice that holds the cgroup directory dir: dir itself, or the scope dir is
// under, as a split scope's SupervisorCgroup and WorkerCgroup are. Empty when dir is in no worker's scope.
func ScopeAbove(dir string) string {
	marker := "/" + nodeproto.WorkerSlice + "/"

	i := strings.Index(dir, marker)
	if i < 0 {
		return ""
	}

	slice := dir[:i+len(marker)]
	name, _, _ := strings.Cut(dir[len(slice):], "/")

	if !strings.HasPrefix(name, "hypomnema-worker-") || !strings.HasSuffix(name, ".scope") {
		return ""
	}

	return slice + name
}

// OwnScope reports whether dir is the Dispatch's own scope in WorkerSlice: the only cgroup a stop may kill or take
// as proof that a worker ended (the joint design for issues #1546 and #1548, N3 and N4).
func OwnScope(dir, dispatchID string) bool {
	return inSlice(dir) && filepath.Base(dir) == ScopeName(dispatchID)
}

// inSlice says a cgroup directory is a scope inside WorkerSlice.
func inSlice(dir string) bool {
	return strings.Contains(dir, "/"+nodeproto.WorkerSlice+"/")
}

// ScopeEmpty says no live process is left in a scope's cgroup and every cgroup under it, but holder, when more than
// 0: its cgroup.events reads "populated 0", which the kernel writes only when no live process is in the cgroup and its
// descendants (Documentation/admin-guide/cgroup-v2.rst, "populated"); or the scope is gone, as systemd removes a
// scope with its last process; or every cgroup.procs of the subtree lists only holder, the process that keeps an
// adopted worker's scope until the cleanup proves its stop (Holder). This is the one check of "only the holder is
// left, over the whole tree" that a stop's proof, the wait after a scope's kill and the cleanup's proof (D3 (b2) of
// issue #1705) all use. What cannot be read is not taken for empty.
func ScopeEmpty(dir string, holder int) (bool, error) {
	events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) //nolint:gosec // the kernel's file
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return true, nil
		}
	}

	if err != nil {
		return false, err
	}

	populated, err := eventCount(events, "populated")
	if err != nil {
		return false, err
	}

	if populated == 0 {
		return true, nil
	}

	if holder <= 0 {
		return false, nil
	}

	others := false
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}

		procs, err := os.ReadFile(filepath.Join(path, "cgroup.procs")) //nolint:gosec // the kernel's file
		if err != nil {
			return err
		}

		for _, field := range strings.Fields(string(procs)) {
			if field != strconv.Itoa(holder) {
				others = true

				return filepath.SkipAll
			}
		}

		return nil
	})

	return err == nil && !others, err
}

// ScopeProcs lists every process of a scope's cgroup and every cgroup under it, from each one's cgroup.procs, each
// pid once: what a kill of the scope (cgroup.kill) would kill (Documentation/admin-guide/cgroup-v2.rst, "cgroup.kill":
// the cgroup and all its descendants). A scope that is gone holds none; what cannot be read is an error.
func ScopeProcs(dir string) ([]int, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	seen := map[int]bool{}

	var pids []int
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}

		procs, err := os.ReadFile(filepath.Join(path, "cgroup.procs")) //nolint:gosec // the kernel's file
		if err != nil {
			return err
		}

		for _, field := range strings.Fields(string(procs)) {
			pid, err := strconv.Atoi(field)
			if err != nil || pid <= 0 {
				return fmt.Errorf("cgroup.procs lists %q", field)
			}

			if !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}

		return nil
	})
	if err != nil {
		// systemd removes a scope with its last process, which may be while it is read.
		if _, statErr := os.Lstat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}

	return pids, nil
}

// Limits are a worker's own limits, from its profile's limits.memory and limits.pids; 0 takes the default. They are its
// split scope's WorkerCgroup's memory.max and pids.max, or a flat scope's MemoryMax and TasksMax.
type Limits struct {
	// Memory is the limit in bytes.
	Memory int64 `json:"memory,omitempty"`
	// Pids is the processes and threads the cgroup may hold at once (pids.max counts tasks).
	Pids int64 `json:"pids,omitempty"`
}

// DefaultTasksMax is a worker scope's TasksMax when its profile sets no limits.pids (issue #2576). OpenHands gives
// each agent container --pids-limit 512 (openhands-agent-server/openhands/agent_server/config.py:467 and
// docker_runtime/registry.py:734-736 at ba2d18e), and Kubernetes lets the kubelet cap a pod with podPidsLimit
// (node_container_manager_linux.go:247-249). 512 would break a normal build here, as pids.current counts threads: on
// 2026-12-10 a 32 GB node's scope held 662 tasks for a gradle build; the scopes there peaked at 67, 306 and 385 (a Go
// test run) over 25 minutes of pids.current sampled every 2 s (Linux 5.15 has no pids.peak), and a 16 GB node's
// at 114 and 58 (pids.peak). 4096 is six times the highest, and still stops a fork storm long before the slice fills:
// the storm of 2026-12-10 made 9,324 processes of about 1.6 MB each, so 4096 of them is about 6.5 GB, under
// nodeproto.DefaultScopeMemory of a 15.6 GB slice, and the storm meets the pids wall, where forks fail with
// EAGAIN and nothing is killed, before the memory one. In a split scope the limit is on WorkerCgroup, so the shim
// does not count in it; in a flat one it does.
const DefaultTasksMax = 4096

// ScopeLimits are the limits a Dispatch's scope gets: the profile's own where it sets them, else the defaults, the
// memory one from the slice's memory.max as the kernel has it now. Every way a scope is made (Scope, Adopt) takes
// its limits here.
func (l Limit) ScopeLimits(own Limits) Limits {
	if own.Pids <= 0 {
		own.Pids = DefaultTasksMax
	}

	if own.Memory <= 0 {
		own.Memory = nodeproto.DefaultScopeMemory(cgroupValue(l.Slice, "memory.max"))
	}

	return own
}

// cgroupValue is a cgroup file of one number, such as memory.max or memory.current; 0 for "max", none, or no directory.
func cgroupValue(dir, file string) int64 {
	if dir == "" {
		return 0
	}

	raw, err := os.ReadFile(filepath.Join(dir, file)) //nolint:gosec // the kernel's file
	if err != nil {
		return 0
	}

	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || n < 0 {
		return 0
	}

	return n
}

// Scope is the command that runs the argv after it in the Dispatch's scope inside WorkerSlice: systemd-run moves
// itself into the new scope and then executes the argv, which keeps its pid. A split scope is delegated, with the
// memory and pids controllers, and gets no limit of its own: the shim writes ScopeLimits of own on WorkerCgroup
// (Split). A flat one gets ScopeLimits of own as MemoryMax and TasksMax. Nil when the limit is off.
func (l Limit) Scope(dispatchID string, own Limits) []string {
	if !l.On() {
		return nil
	}

	args := []string{
		l.SystemdRun, "--user", "--scope", "--quiet", "--collect",
		"--slice=" + nodeproto.WorkerSlice, "--unit=" + ScopeName(dispatchID),
	}
	if l.OOMPolicy {
		args = append(args, "--property=OOMPolicy=continue")
	}

	if l.Split {
		return append(args, "--property=Delegate="+delegated, "--")
	}

	limits := l.ScopeLimits(own)
	if limits.Memory > 0 {
		args = append(args, "--property=MemoryMax="+strconv.FormatInt(limits.Memory, 10))
	}

	args = append(args, "--property=TasksMax="+strconv.FormatInt(limits.Pids, 10))

	return append(args, "--")
}

// delegated are the controllers a split scope is delegated, the ones its WorkerCgroup's limits need; the user manager
// delegates these two (user@.service, Delegate=pids memory).
const delegated = "memory pids"

// SliceProperties are WorkerSlice's memory properties for a ceiling of memoryMax bytes: MemoryMax and MemoryHigh at
// it, so a worker over it is killed rather than throttled without end, and no swap. A ceiling of 0 or less has none:
// it is never applied, so it never lifts the ceiling the slice has (issue #1313, review round 1).
func SliceProperties(memoryMax int64) []string {
	if memoryMax <= 0 {
		return nil
	}

	ceiling := strconv.FormatInt(memoryMax, 10)

	return []string{"MemoryMax=" + ceiling, "MemoryHigh=" + ceiling, "MemorySwapMax=0"}
}

// OOMKills is the oom_kill count of a cgroup's memory.events: how many of its processes, and its descendants',
// any OOM killer killed (the kernel's Documentation/admin-guide/cgroup-v2.rst).
func OOMKills(events []byte) (int64, error) {
	n, err := eventCount(events, "oom_kill")
	if err != nil {
		return 0, fmt.Errorf("memory.events: %w", err)
	}

	return n, nil
}

// PidsHits is the max count of a cgroup's pids.events: how many forks it refused because it, or a cgroup under it,
// was at its pids.max (Documentation/admin-guide/cgroup-v2.rst, "pids.events"). The kernel kills nothing there: the
// fork fails with EAGAIN.
func PidsHits(events []byte) (int64, error) {
	n, err := eventCount(events, "max")
	if err != nil {
		return 0, fmt.Errorf("pids.events: %w", err)
	}

	return n, nil
}

// Pressure is what the workers' slice and a Dispatch's scope said of their memory at one moment, read to tell why a
// start failed (issue #2576): on 2026-12-10 a start in a slice another worker had filled ended with only "the shim
// did not open its input socket". What could not be read is zero, with its Read false.
type Pressure struct {
	SliceRead              bool
	SliceCurrent, SliceMax int64
	SliceAtMax, SliceOOM   int64
	ScopeRead              bool
	ScopeCurrent, ScopeMax int64
	ScopeOOMKill           int64
}

// Pressure reads the slice's memory.current, memory.max and memory.events.local, and the Dispatch's scope's
// memory.current, memory.max and memory.events. The slice's events are its local ones: its memory.events also counts
// every scope under it reaching its own memory.max, which does not make the slice full; its local max and oom count
// only its own limit (Documentation/admin-guide/cgroup-v2.rst, "memory.events.local", Linux 5.2 and later).
func (l Limit) Pressure(dispatchID string) Pressure {
	var p Pressure
	if l.Slice == "" {
		return p
	}

	events, err := os.ReadFile(filepath.Join(l.Slice, "memory.events.local"))
	if err == nil {
		p.SliceRead = true
		p.SliceAtMax, _ = eventCount(events, "max")
		p.SliceOOM, _ = eventCount(events, "oom")
		p.SliceCurrent = cgroupValue(l.Slice, "memory.current")
		p.SliceMax = cgroupValue(l.Slice, "memory.max")
	}

	scope := l.ScopePath(dispatchID)
	if events, err = os.ReadFile(filepath.Join(scope, "memory.events")); err == nil { //nolint:gosec // the kernel's
		p.ScopeRead = true
		p.ScopeOOMKill, _ = eventCount(events, "oom_kill")
		p.ScopeCurrent = cgroupValue(scope, "memory.current")
		p.ScopeMax = cgroupValue(scope, "memory.max")

		// A split scope's limit is its worker's cgroup's.
		if worker := filepath.Join(scope, WorkerCgroup); cgroupValue(worker, "memory.max") > 0 {
			p.ScopeCurrent = cgroupValue(worker, "memory.current")
			p.ScopeMax = cgroupValue(worker, "memory.max")
		}
	}

	return p
}

// ScopePath is where systemd puts the Dispatch's scope in the workers' slice, by its unit's name; empty without a
// slice. Read only: a stop kills or takes as proof only a scope it verified (OwnScope).
func (l Limit) ScopePath(dispatchID string) string {
	if l.Slice == "" {
		return ""
	}

	return filepath.Join(l.Slice, ScopeName(dispatchID))
}

// Since says what of p, read when a start timed out, tells why, against before, read as it began: the kernel killed
// a process of the worker's own scope for memory, or the slice was full (it reached its own memory.max, or ran out of
// memory, meanwhile, or holds its memory.max now). Empty when neither: the cause is not memory, as far as the kernel
// says. The scope is new with the start, so its counts are its own; systemd removes it with its last process, and a
// scope gone says nothing.
func (p Pressure) Since(before Pressure) string {
	var why []string

	if p.ScopeRead && p.ScopeOOMKill > 0 {
		why = append(why, fmt.Sprintf("the kernel killed %d process(es) of the worker's scope for memory: "+
			"memory.current %d of memory.max %s", p.ScopeOOMKill, p.ScopeCurrent, maxBytes(p.ScopeMax)))
	}

	if p.SliceRead && before.SliceRead {
		atMax, ooms := p.SliceAtMax-before.SliceAtMax, p.SliceOOM-before.SliceOOM
		full := p.SliceMax > 0 && p.SliceCurrent >= p.SliceMax

		if atMax > 0 || ooms > 0 || full {
			why = append(why, fmt.Sprintf("the workers' slice %s was full: memory.current %d of memory.max %s, "+
				"at its own limit %d times and out of memory %d times while the shim started",
				nodeproto.WorkerSlice, p.SliceCurrent, maxBytes(p.SliceMax), max(atMax, 0), max(ooms, 0)))
		}
	}

	return strings.Join(why, "; ")
}

// maxBytes is a memory.max read by cgroupValue, where 0 is "max" or unread.
func maxBytes(n int64) string {
	if n <= 0 {
		return "max"
	}

	return strconv.FormatInt(n, 10) + " bytes"
}

// ScopeWorkingSet is the non-cache working-set memory of a cgroup v2 directory now: inactive_anon + active_anon +
// unevictable from memory.stat (Koordinator's MemoryStatRaw.Usage at pkg/koordlet/util/system/cgroup.go:68-71 and
// cgroup2.go:185-234, matching SliceUsage; VPA's recommender likewise sizes from working-set rather than total
// page-cache usage at pkg/recommender/config/config.go:149). Exists on every cgroup v2 kernel, including 5.15,
// unlike memory.peak.
func ScopeWorkingSet(dir string) (int64, error) {
	memStat, err := os.ReadFile(filepath.Join(dir, "memory.stat")) //nolint:gosec // the kernel's file
	if err != nil {
		return 0, err
	}

	return workingSetBytes(memStat)
}

func workingSetBytes(memStat []byte) (int64, error) {
	var total int64
	for _, key := range []string{"inactive_anon", "active_anon", "unevictable"} {
		n, err := eventCount(memStat, key)
		if err != nil {
			return 0, fmt.Errorf("memory.stat: %w", err)
		}

		total += n
	}

	return total, nil
}

// ScopeResources is what a cgroup directory uses (issue #2287): its working-set memory (inactive_anon + active_anon +
// unevictable from memory.stat, excluding reclaimable page cache) and cpu.stat's usage_usec, user_usec and
// system_usec. Both files exist on every cgroup v2 kernel, including 5.15 (unlike memory.peak, added in 5.19). Each
// value that cannot be read is left out, and nil is returned when none could be: the Dispatch then records nothing
// rather than a guess.
func ScopeResources(dir string) *nodeproto.Resources {
	var out nodeproto.Resources

	if ws, err := ScopeWorkingSet(dir); err == nil {
		out.MemoryPeakBytes = &ws
	}

	if stat, err := os.ReadFile(filepath.Join(dir, "cpu.stat")); err == nil { //nolint:gosec // the kernel's file
		for key, field := range map[string]**int64{
			"usage_usec": &out.CPUUsec, "user_usec": &out.CPUUserUsec, "system_usec": &out.CPUSystemUsec,
		} {
			if n, err := eventCount(stat, key); err == nil {
				*field = &n
			}
		}
	}

	if out == (nodeproto.Resources{}) {
		return nil
	}

	return &out
}

// DefaultSampleInterval is how often a ResourceTracker samples a scope's memory.stat while a worker runs
// (issue #2287). One second catches short build/test working-set spikes with negligible overhead.
const DefaultSampleInterval = time.Second

// ResourceTracker periodically samples a cgroup v2 directory's working-set memory (inactive_anon + active_anon +
// unevictable from memory.stat) while a worker runs, and reports the peak observed working-set (at the sampling
// interval, plus initial and final reads; brief spikes between ticks can be missed) alongside cpu.stat when the
// worker ends (issue #2287). A nil receiver is a safe no-op.
type ResourceTracker struct {
	dir      string
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once

	mu      sync.Mutex
	peak    int64
	hasPeak bool
}

// StartResourceTracker starts sampling dir's working-set memory every interval (DefaultSampleInterval when
// interval <= 0) and takes an initial sample synchronously so even a short-lived worker records a reading. Call
// Finish or Stop when done to stop the background goroutine.
func StartResourceTracker(dir string, interval time.Duration) *ResourceTracker {
	if interval <= 0 {
		interval = DefaultSampleInterval
	}

	t := &ResourceTracker{
		dir:    dir,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	t.sample()

	go t.run(interval)

	return t
}

func (t *ResourceTracker) run(interval time.Duration) {
	defer close(t.doneCh)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			t.sample()
		}
	}
}

func (t *ResourceTracker) sample() {
	ws, err := ScopeWorkingSet(t.dir)
	if err != nil {
		return
	}

	t.mu.Lock()
	if !t.hasPeak || ws > t.peak {
		t.peak = ws
		t.hasPeak = true
	}
	t.mu.Unlock()
}

// PeakBytes returns the highest working-set sample observed so far and whether any sample succeeded.
func (t *ResourceTracker) PeakBytes() (int64, bool) {
	if t == nil {
		return 0, false
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	return t.peak, t.hasPeak
}

// Stop stops the background sampler and waits for it to exit. Safe to call on a nil receiver or more than once.
func (t *ResourceTracker) Stop() {
	if t == nil {
		return
	}

	t.stopOnce.Do(func() {
		close(t.stopCh)
	})
	<-t.doneCh
}

// Finish stops the sampler, takes one final read of memory.stat and cpu.stat, and returns the scope's peak
// working-set memory and cumulative CPU time, or nil when nothing could be read. Safe to call on a nil receiver.
func (t *ResourceTracker) Finish() *nodeproto.Resources {
	if t == nil {
		return nil
	}

	t.Stop()
	t.sample()

	res := ScopeResources(t.dir)

	t.mu.Lock()
	hasPeak, peak := t.hasPeak, t.peak
	t.mu.Unlock()

	if !hasPeak {
		return res
	}

	if res == nil {
		return &nodeproto.Resources{MemoryPeakBytes: &peak}
	}

	if res.MemoryPeakBytes == nil || peak > *res.MemoryPeakBytes {
		res.MemoryPeakBytes = &peak
	}

	return res
}

// SlicePath is a systemd slice's cgroup path under its manager: each dash of its name nests it in the slice named by
// what comes before (systemd.slice(5)), so hypomnema-workers.slice is hypomnema.slice/hypomnema-workers.slice.
func SlicePath(name string) string {
	base := strings.TrimSuffix(name, ".slice")
	parts := make([]string, 0, strings.Count(base, "-")+1)

	for i, r := range base {
		if r == '-' {
			parts = append(parts, base[:i]+".slice")
		}
	}

	return path.Join(append(parts, name)...)
}

// SliceUsage is what the processes in a cgroup directory use now: its CPU time so far in microseconds (cpu.stat
// usage_usec, which cgroup v2 keeps whether or not the cpu controller is on) and its non-cache memory
// (inactive_anon + active_anon + unevictable from memory.stat, as Koordinator's MemoryStatRaw.Usage reads cgroup v2
// at pkg/koordlet/util/system/cgroup.go:68-71 and cgroup2.go:185-234, leaving out page cache so it matches host
// Total − Available). Both files exist on every cgroup v2 kernel, unlike memory.peak
// (Documentation/admin-guide/cgroup-v2.rst). A directory that does not exist holds nothing yet: systemd makes a
// slice's directory when its first unit starts.
func SliceUsage(dir string) (cpuUsec, memoryBytes int64, err error) {
	stat, err := os.ReadFile(filepath.Join(dir, "cpu.stat")) //nolint:gosec // the kernel's file
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}

	if err != nil {
		return 0, 0, err
	}

	if cpuUsec, err = eventCount(stat, "usage_usec"); err != nil {
		return 0, 0, err
	}

	memoryBytes, err = ScopeWorkingSet(dir)
	if err != nil {
		return 0, 0, err
	}

	return cpuUsec, memoryBytes, nil
}

// eventCount is the count of a key of a cgroup's flat-keyed events file, such as memory.events or cgroup.events.
func eventCount(events []byte, key string) (int64, error) {
	sc := bufio.NewScanner(bytes.NewReader(events))
	for sc.Scan() {
		name, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok || name != key {
			continue
		}

		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s is %q", key, value)
		}

		return n, nil
	}

	if err := sc.Err(); err != nil {
		return 0, err
	}

	return 0, fmt.Errorf("no %s", key)
}

// Ceiling applies the control plane's ceiling to WorkerSlice, once each time it changes.
type Ceiling struct {
	Limit  Limit
	Logger *slog.Logger
	// Run runs a command and returns its combined output; nil: run (exec).
	Run func(ctx context.Context, argv ...string) ([]byte, error)

	mu      sync.Mutex
	applied bool
	max     int64
	// zeroSaid: a ceiling of 0 was logged, once until a real one comes again.
	zeroSaid bool
}

// Apply makes memoryMax WorkerSlice's ceiling, with `systemctl --user set-property`, which applies it to the
// running slice at once and keeps it in a drop-in for the next start (systemctl(1)). A ceiling already applied is
// not applied again; a failure is logged and tried again at the next call. A ceiling of 0 or less, the Allocatable
// of a node whose owner reserved all its memory or that never said its size, is not applied: the slice keeps the
// last ceiling it had, never infinity, and running workers stay under it (issue #1313, review round 1).
func (c *Ceiling) Apply(ctx context.Context, memoryMax int64) {
	if c == nil || !c.Limit.On() {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if memoryMax <= 0 {
		if !c.zeroSaid {
			c.zeroSaid = true
			c.logger().WarnContext(ctx, "the control plane says no memory is allocatable; the workers' ceiling stays",
				slog.String("event", "node.memory_limit_kept"), slog.Int64("memory_max", c.max))
		}

		return
	}

	c.zeroSaid = false

	if c.applied && c.max == memoryMax {
		return
	}

	run := c.Run
	if run == nil {
		run = runCommand
	}

	argv := append([]string{c.Limit.Systemctl, "--user", "set-property", nodeproto.WorkerSlice},
		SliceProperties(memoryMax)...)

	if out, err := run(ctx, argv...); err != nil {
		c.logger().WarnContext(ctx, "could not set the workers' memory ceiling",
			slog.String("event", "node.memory_limit_failed"), slog.Int64("memory_max", memoryMax),
			slog.String("error", strings.TrimSpace(err.Error()+": "+string(out))))

		return
	}

	c.applied, c.max = true, memoryMax

	c.logger().InfoContext(ctx, "set the workers' memory ceiling",
		slog.String("event", "node.memory_limit"), slog.String("slice", nodeproto.WorkerSlice),
		slog.Int64("memory_max", memoryMax))
}

func (c *Ceiling) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.Default()
	}

	return c.Logger
}

func runCommand(ctx context.Context, argv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // systemd's own tools, found on PATH
	cmd.WaitDelay = time.Second

	return cmd.CombinedOutput()
}
