package shim

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
)

// workerOOMRaise is how much higher the worker's oom_score_adj is than its shim's, so that the kernel, out of memory
// in the workers' slice, kills the worker's tree before any shim (issue #2576 item 3). Kubernetes gives the kubelet
// -999 under its pods (pkg/kubelet/qos/policy.go:29-36 at b63bb470f728), containerd its shim its own parent's score
// + 1 (pkg/shim/util_unix.go:55-67 at 3837633fe76b), and conmon itself -1000 (src/conmon.c:58 at 4ceae7092e55); an
// unprivileged shim cannot go below the score systemd gave it, so the worker goes above it. The size, 500, is the
// design's (the issue's design round of 2026-12-10, measurement 4: at +500 a 30 MB stand-in for the shim outlived 44
// killed worker processes of 12 MB).
const workerOOMRaise = 500

// maxOOMScoreAdj is the kernel's OOM_SCORE_ADJ_MAX.
const maxOOMScoreAdj = 1000

// workerOOMScore is the oom_score_adj a worker gets under a shim of score own.
func workerOOMScore(own int) int { return min(own+workerOOMRaise, maxOOMScoreAdj) }

// placeWorker readies cmd to start apart from its shim when limits is set: it splits the shim's scope
// (memlimit.SplitOwn), so cmd starts straight in the worker cgroup, and raises the shim's own oom_score_adj to the
// worker's for the start, so that cmd starts with it, as conmon sets its own score for the runtime it forks and
// resets it in the child (src/conmon.c:58,283-285). Call what it returns right after the start, which lowers the shim's
// score back and closes the cgroup. What cannot be done is said in log and the worker starts as before: podman does
// not fail a container for the cgroup it ends up in (libpod/conmon_cgroup_linux.go:95-98 at 2d3f9b3943f8).
func placeWorker(cmd *exec.Cmd, limits *memlimit.Limits, dispatchID string, log io.Writer) func() {
	if limits == nil {
		return func() {}
	}

	fd, err := memlimit.SplitOwn(dispatchID, *limits)
	if err != nil {
		_, _ = fmt.Fprintf(log, "the worker runs in its shim's cgroup, without its own limits: %v\n", err)
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	}

	lower := func() {}
	if own, err := ownOOMScore(); err != nil {
		_, _ = fmt.Fprintf(log, "the worker keeps its shim's OOM score: %v\n", err)
	} else if err := setOwnOOMScore(workerOOMScore(own)); err != nil {
		_, _ = fmt.Fprintf(log, "the worker keeps its shim's OOM score: %v\n", err)
	} else {
		lower = func() {
			if err := setOwnOOMScore(own); err != nil {
				_, _ = fmt.Fprintf(log, "the shim keeps its worker's OOM score: %v\n", err)
			}
		}
	}

	return func() {
		lower()

		if fd >= 0 {
			_ = syscall.Close(fd)
		}
	}
}

func ownOOMScore() (int, error) {
	raw, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil {
		return 0, err
	}

	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

func setOwnOOMScore(score int) error {
	return os.WriteFile("/proc/self/oom_score_adj", []byte(strconv.Itoa(score)), 0o600)
}
