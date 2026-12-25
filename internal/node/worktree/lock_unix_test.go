//go:build linux || darwin

package worktree

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

func mirrorProcessFixture(t *testing.T) (Maker, Source, *os.Root) {
	t.Helper()

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	dir := t.TempDir()
	origin(t, dir)
	maker := Maker{Root: filepath.Join(dir, "node")}
	src, err := SourceOf("github.com", "github", "kl3inIT/second-bite", "")
	require.NoError(t, err)
	src.URL = filepath.Join(dir, "kl3inIT", "second-bite")
	require.NoError(t, maker.Ensure(t.Context(), src, "main", "seed", filepath.Join(dir, "wt", "seed")))

	fake := []byte(`#!/bin/sh
command=$3
if [ "$1" = -c ]; then command=$5; fi
if [ -n "$MIRROR_TEST_HANG" ] && [ "$command" = "$MIRROR_TEST_HANG" ]; then exec sleep 10; fi
if [ "$MIRROR_TEST_ACTION" = clone-silent ] && ([ "$1" = clone ] || [ "$3" = clone ]); then
    sleep 1
    exec "$MIRROR_TEST_REAL_GIT" "$@"
fi
if [ "$MIRROR_TEST_ACTION" = clone-stall ] && ([ "$1" = clone ] || [ "$3" = clone ]); then
    for target do :; done
    mkdir -p "$target"
    echo "$$" > "$MIRROR_TEST_DIR/ready"
    sleep 10
    exit 1
fi
if [ "$command" != fetch ] || [ -z "$MIRROR_TEST_ACTION" ] || [ "$MIRROR_TEST_ACTION" = clone-silent ]; then
    exec "$MIRROR_TEST_REAL_GIT" "$@"
fi
if [ "$MIRROR_TEST_ACTION" = progress ]; then
    echo "$$" > "$MIRROR_TEST_DIR/ready"
    for count in 1 2 3 4 5 6 7 8 9 10; do
        echo "received $count" >&2
        sleep 0.12
    done
    exec "$MIRROR_TEST_REAL_GIT" "$@"
fi
if [ "$MIRROR_TEST_ACTION" = stale ]; then
    mirror=$2
    if [ "$1" = -c ]; then mirror=$4; fi
    set -C
    exec 9> "$mirror/refs/remotes/origin/main.lock"
    trap 'echo term > "$MIRROR_TEST_DIR/term"' TERM
    echo "$$" > "$MIRROR_TEST_DIR/ready"
    while :; do sleep 0.05; done
fi
if [ "$MIRROR_TEST_ACTION" = orphan-detached ]; then
    setsid sh -c 'echo "$$" > "$MIRROR_TEST_DIR/detached"; sleep 10' </dev/null >/dev/null 2>&1 &
    trap 'exit 143' TERM
fi
if [ "$MIRROR_TEST_ACTION" = orphan ] || [ "$MIRROR_TEST_ACTION" = orphan-detached ]; then
    printf '%s\n' "$$" > "$MIRROR_TEST_DIR/ready"
    attempts=0
    until [ -e "$MIRROR_TEST_DIR/release" ] || [ "$attempts" -ge 500 ]; do
        sleep 0.02
        attempts=$((attempts + 1))
    done
    exit 0
fi
(sleep 10; echo 'child still holding stderr' >&2) &
printf '%s\n' "$$" > "$MIRROR_TEST_DIR/ready"
if [ "$MIRROR_TEST_ACTION" = leader-exit ]; then exit 1; fi
wait
`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), fake, 0o700)) //nolint:gosec // executable fixture
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MIRROR_TEST_REAL_GIT", realGit)
	t.Setenv("MIRROR_TEST_DIR", dir)
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	return maker, src, root
}

func waitForMirrorGit(t *testing.T, root *os.Root) int {
	t.Helper()
	return waitForPID(t, root, "ready")
}

func waitForPID(t *testing.T, root *os.Root, file string) int {
	t.Helper()

	var pid int
	require.Eventually(t, func() bool {
		data, err := root.ReadFile(file)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 1
	}, 5*time.Second, 10*time.Millisecond)
	return pid
}

func TestHungFetchStopsItsChildrenAndReleasesMirror(t *testing.T) {
	for _, mode := range []string{"timeout", "cancel", "leader-exit"} {
		t.Run(mode, func(t *testing.T) {
			maker, src, root := mirrorProcessFixture(t)
			src.Env = []string{"MIRROR_TEST_ACTION=" + mode}
			maker.GitTimeout = time.Second
			maker.GitGrace = 150 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- maker.Ensure(ctx, src, "main", mode, filepath.Join(root.Name(), "wt", mode))
			}()
			pid := waitForMirrorGit(t, root)
			if mode == "cancel" {
				cancel()
			}
			guard, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			select {
			case err := <-result:
				switch mode {
				case "timeout":
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.NoError(t, ctx.Err())
				case "cancel":
					require.ErrorIs(t, err, context.Canceled)
				default:
					require.Error(t, err)
				}
			case <-guard.Done():
				_ = unix.Kill(-pid, unix.SIGKILL)
				t.Fatal("Git or its stderr pipe outlived the bound")
			}

			healthy := src
			healthy.Env = nil
			maker.GitTimeout = 0
			require.NoError(t, maker.Ensure(guard, healthy, "main", "next", filepath.Join(root.Name(), "wt", "next")))
		})
	}
}

// Scenario (issue #2955): the fetch for a new session in an existing worktree hangs. It ends by the node's Git timeout,
// the launch goes on, and the mirror is free for the next Task.
func TestAHungFetchForAnExistingWorktreeEndsAndTheLaunchGoesOn(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	path := filepath.Join(root.Name(), "wt", "seed")
	maker.GitTimeout, maker.GitGrace = time.Second, 150*time.Millisecond
	hung := src
	hung.Env = []string{"MIRROR_TEST_ACTION=timeout"}

	began := time.Now()
	start, err := maker.EnsureWriter(t.Context(), hung, "main", "hyp/seed", "seed", path)
	require.NoError(t, err)
	start, err = maker.CompareWithHost(t.Context(), hung, "hyp/seed", path, start)
	require.NoError(t, err)
	assert.Less(t, time.Since(began), 5*time.Second)
	assert.Contains(t, start.String(), "The node could not read `hyp/seed` from the host")

	maker.GitTimeout = 0
	guard, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	require.NoError(t, maker.Ensure(guard, src, "main", "next", filepath.Join(root.Name(), "wt", "next")))

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = maker.CompareWithHost(stopped, src, "hyp/seed", path, start)
	require.ErrorIs(t, err, context.Canceled, "a launch that was stopped does not go on")
}

// Scenario (issue #2955): a read of the mirror's refs hangs. It ends by the node's Git timeout like the commands that
// change the mirror: a new worktree's launch fails and frees the mirror, an existing one's goes on.
func TestAHungRefReadEndsByTheGitTimeout(t *testing.T) {
	for _, command := range []string{"rev-parse", "for-each-ref", "rev-list"} {
		t.Run(command, func(t *testing.T) {
			maker, src, root := mirrorProcessFixture(t)
			mirror := maker.mirrorPath(src.Repo)
			main := run(t, mirror, "rev-parse", "refs/remotes/origin/main")
			ahead := run(t, mirror, "commit-tree", main+"^{tree}", "-p", main, "-m", "local")
			run(t, mirror, "update-ref", "refs/heads/hyp/next", ahead)
			run(t, src.URL, "branch", "hyp/seed")
			seed, next := filepath.Join(root.Name(), "wt", "seed"), filepath.Join(root.Name(), "wt", "next")
			bounded := maker
			bounded.GitTimeout, bounded.GitGrace = time.Second, 150*time.Millisecond

			t.Setenv("MIRROR_TEST_HANG", command)
			began := time.Now()
			_, err := bounded.EnsureWriter(t.Context(), src, "main", "hyp/next", "next", next)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Less(t, time.Since(began), 5*time.Second)

			if command != "for-each-ref" {
				began = time.Now()
				start, err := bounded.EnsureWriter(t.Context(), src, "main", "hyp/seed", "seed", seed)
				require.NoError(t, err)
				start, err = bounded.CompareWithHost(t.Context(), src, "hyp/seed", seed, start)
				require.NoError(t, err)
				assert.Less(t, time.Since(began), 5*time.Second)
				assert.Contains(t, start.String(), "The node could not read `hyp/seed` from the host")
			}

			t.Setenv("MIRROR_TEST_HANG", "")
			_, err = maker.EnsureWriter(t.Context(), src, "main", "hyp/next", "next", next)
			require.NoError(t, err)
		})
	}
}

func TestMirrorLockOutlivesTheNodeThatStartedGit(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestMirrorNodeFixture$") //nolint:gosec // this test binary
	child.Env = append(os.Environ(), "MIRROR_TEST_NODE=1")
	require.NoError(t, child.Start())
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	pid := waitForMirrorGit(t, root)
	t.Cleanup(func() { _ = unix.Kill(-pid, unix.SIGKILL) })
	require.NoError(t, child.Process.Kill())
	require.Error(t, child.Wait())

	path := filepath.Join(root.Name(), "wt", "replacement")
	blocked, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err = maker.Ensure(blocked, src, "main", "replacement", path)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "locking mirror")
	assert.NoDirExists(t, path)

	require.NoError(t, root.WriteFile("release", nil, 0o600))
	replacement, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	require.NoError(t, maker.Ensure(replacement, src, "main", "replacement", path))
	assert.Equal(t, Branch("replacement"), run(t, path, "branch", "--show-current"))
}

func TestInterruptedFetchRecoversGitLocks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("automatic ownership verification requires procfs")
	}
	maker, src, root := mirrorProcessFixture(t)
	// Only the fetch meant to be interrupted has the short limit: the Ensure after it runs unbounded, as a slow
	// runner may take longer than the limit to add a worktree (issue #1048).
	bounded := maker
	bounded.GitTimeout, bounded.GitGrace = 400*time.Millisecond, 200*time.Millisecond
	interrupted := src
	interrupted.Env = []string{"MIRROR_TEST_ACTION=stale"}
	err := bounded.Ensure(t.Context(), interrupted, "main", "stale", filepath.Join(root.Name(), "wt", "stale"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	mirror := maker.mirrorPath(src.Repo)
	assert.NoFileExists(t, filepath.Join(mirror, "refs/remotes/origin/main.lock"))
	run(t, src.URL, "commit", "--allow-empty", "-qm", "advance the ref")
	want := run(t, src.URL, "rev-parse", "HEAD")
	planned := filepath.Join(root.Name(), "wt", "next")
	require.NoError(t, maker.Ensure(t.Context(), src, "main", "next", planned))
	assert.Equal(t, want, run(t, planned, "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(root.Name(), "term"), "SIGTERM arrived before the forced stop")
}

func TestInterruptedNodeFetchDoesNotDeleteLiveWorkerLock(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	work := filepath.Join(root.Name(), "wt", "seed")
	seed := run(t, work, "rev-parse", "HEAD")
	run(t, src.URL, "commit", "--allow-empty", "-qm", "new ref")
	next := run(t, src.URL, "rev-parse", "HEAD")
	run(t, work, "fetch", "--no-auto-gc", src.URL, "main")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	worker := exec.CommandContext(ctx, "git", "-C", work, "update-ref", "--stdin") //nolint:gosec // local Git fixture
	input, err := worker.StdinPipe()
	require.NoError(t, err)
	output, err := worker.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, worker.Start())
	t.Cleanup(func() {
		if worker.ProcessState == nil {
			_ = worker.Process.Kill()
			_ = worker.Wait()
		}
	})
	_, err = input.Write([]byte("start\nupdate refs/heads/hyp/seed " + next + " " + seed + "\nprepare\n"))
	require.NoError(t, err)
	scanner := bufio.NewScanner(output)
	for _, reply := range []string{"start: ok", "prepare: ok"} {
		require.True(t, scanner.Scan())
		require.Equal(t, reply, scanner.Text())
	}
	interrupted := src
	interrupted.Env = []string{"MIRROR_TEST_ACTION=timeout"}
	bounded := maker
	bounded.GitTimeout, bounded.GitGrace = 400*time.Millisecond, 100*time.Millisecond
	err = bounded.Ensure(ctx, interrupted, "main", "interrupted", filepath.Join(root.Name(), "wt", "interrupted"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, maker.Ensure(ctx, src, "main", "after", filepath.Join(root.Name(), "wt", "after")))
	assert.FileExists(t, filepath.Join(maker.mirrorPath(src.Repo), "refs/heads/hyp/seed.lock"))
	_, err = input.Write([]byte("commit\n"))
	require.NoError(t, err)
	require.NoError(t, input.Close())
	require.True(t, scanner.Scan())
	assert.Equal(t, "commit: ok", scanner.Text())
	require.NoError(t, worker.Wait())
}

func TestDefaultAllowsQuietClone(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	other, err := SourceOf("github.com", "github", "kl3inIT/quiet-clone", "")
	require.NoError(t, err)
	other.URL = src.URL
	other.Env = []string{"MIRROR_TEST_ACTION=clone-silent"}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	path := filepath.Join(root.Name(), "wt", "quiet")
	require.NoError(t, maker.Ensure(ctx, other, "main", "quiet", path))
	assert.FileExists(t, filepath.Join(path, "README.md"))
}

func TestProgressingFetchAndItsWaiterShareMirror(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	progressing := src
	progressing.Env = []string{"MIRROR_TEST_ACTION=progress"}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- maker.Ensure(ctx, progressing, "main", "long", filepath.Join(root.Name(), "wt", "long"))
	}()
	waitForMirrorGit(t, root)
	path := filepath.Join(root.Name(), "wt", "waiter")
	started := time.Now()
	waitErr := maker.Ensure(ctx, src, "main", "waiter", path)
	holderErr := <-result
	require.NoError(t, holderErr)
	require.NoError(t, waitErr)
	assert.Greater(t, time.Since(started), 500*time.Millisecond)
	assert.Equal(t, Branch("waiter"), run(t, path, "branch", "--show-current"))
}

func TestInterruptedCloneIsNotPublished(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	other, err := SourceOf("github.com", "github", "kl3inIT/clone-recovery", "")
	require.NoError(t, err)
	other.URL = src.URL
	other.Env = []string{"MIRROR_TEST_ACTION=clone-stall"}
	// The clone after the stalled one runs unbounded, as in TestInterruptedFetchRecoversGitLocks (issue #1048).
	bounded := maker
	bounded.GitTimeout, bounded.GitGrace = 400*time.Millisecond, 150*time.Millisecond
	path := filepath.Join(root.Name(), "wt", "clone")
	err = bounded.Ensure(t.Context(), other, "main", "clone", path)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoDirExists(t, maker.mirrorPath(other.Repo))
	other.Env = nil
	require.NoError(t, maker.Ensure(t.Context(), other, "main", "clone", path))
	assert.Equal(t, run(t, src.URL, "rev-parse", "main"), run(t, maker.mirrorPath(other.Repo), "rev-parse", "main"))
}

func TestInterruptedCheckoutIsRecreatedBeforeSetup(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	for name, data := range map[string]string{
		".gitattributes": "README.md filter=hold\n",
		SetupFile:        "scripts:\n  setup: echo ready > setup.log\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(src.URL, name), []byte(data), 0o600))
	}
	run(t, src.URL, "add", ".")
	run(t, src.URL, "commit", "-qm", "declare checkout filter and setup")
	mirror := maker.mirrorPath(src.Repo)
	require.NoError(t, root.WriteFile("block-checkout", nil, 0o600))
	run(t, mirror, "config", "filter.hold.smudge", `if test -f "$MIRROR_TEST_DIR/block-checkout"; then
        echo "$$" > "$MIRROR_TEST_DIR/ready"; sleep 10; fi; cat`)
	path := filepath.Join(root.Name(), "wt", "checkout")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	maker.GitGrace = 150 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- maker.Ensure(ctx, src, "main", "checkout", path) }()
	waitForMirrorGit(t, root)
	require.FileExists(t, filepath.Join(path, ".git"))
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	require.NoFileExists(t, filepath.Join(path, "README.md"))
	require.NoError(t, root.Remove("block-checkout"))
	require.NoError(t, maker.Ensure(t.Context(), src, "main", "checkout", path))
	assert.FileExists(t, filepath.Join(path, "README.md"))
	assert.FileExists(t, filepath.Join(path, "setup.log"))
}

func TestWorktreeAddRunsConfiguredHooks(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	mirror := maker.mirrorPath(src.Repo)
	hooks := filepath.Join(root.Name(), "hooks")
	require.NoError(t, os.Mkdir(hooks, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-checkout"), //nolint:gosec // executable test hook
		[]byte("#!/bin/sh\necho executed > \"$MIRROR_TEST_DIR/hook-ran\"\n"), 0o700))
	run(t, mirror, "config", "core.hooksPath", hooks)
	require.NoError(t, maker.Ensure(t.Context(), src, "main", "hooks", filepath.Join(root.Name(), "wt", "hooks")))
	assert.FileExists(t, filepath.Join(root.Name(), "hook-ran"))
}

func TestInterruptedSetupKeepsDetachedCommit(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	setup := `scripts:
  setup: |
    set -e
    test ! -e "$MIRROR_TEST_DIR/setup-head" || exit 0
    git switch --detach
    git -c user.name=fixture -c user.email=fixture@example.test commit --allow-empty -m 'setup commit'
    git rev-parse HEAD > "$MIRROR_TEST_DIR/setup-head"
    sleep 10
`
	require.NoError(t, os.WriteFile(filepath.Join(src.URL, SetupFile), []byte(setup), 0o600))
	run(t, src.URL, "add", SetupFile)
	run(t, src.URL, "commit", "-qm", "setup fixture")
	path := filepath.Join(root.Name(), "wt", "setup")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	maker.GitGrace = 150 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- maker.Ensure(ctx, src, "main", "setup", path) }()
	var head string
	require.Eventually(t, func() bool {
		data, err := root.ReadFile("setup-head")
		head = strings.TrimSpace(string(data))
		return err == nil && head != ""
	}, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	retry, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	require.NoError(t, maker.Ensure(retry, src, "main", "setup", path))
	assert.Equal(t, head, run(t, path, "rev-parse", "HEAD"))
	assert.Empty(t, run(t, path, "branch", "--show-current"))
}

func TestRetryDoesNotForceAddBranchCheckedOutElsewhere(t *testing.T) {
	maker, src, root := mirrorProcessFixture(t)
	other := filepath.Join(root.Name(), "wt", "second-path")
	seed := filepath.Join(root.Name(), "wt", "seed")
	for range 2 {
		err := maker.Ensure(t.Context(), src, "main", "seed", other)
		require.ErrorContains(t, err, seed)
		assert.NoDirExists(t, other)
	}
	assert.Equal(t, Branch("seed"), run(t, seed, "branch", "--show-current"))
}

func TestDetachedGitDescendantDoesNotKeepLockAfterNodeDeath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fixture uses Linux setsid")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not installed")
	}
	maker, src, root := mirrorProcessFixture(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestMirrorNodeFixture$") //nolint:gosec // this test binary
	child.Env = append(os.Environ(), "MIRROR_TEST_NODE=orphan-detached")
	require.NoError(t, child.Start())
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	waitForMirrorGit(t, root)
	detached := waitForPID(t, root, "detached")
	t.Cleanup(func() { _ = unix.Kill(-detached, unix.SIGKILL) })
	require.NoError(t, child.Process.Kill())
	require.Error(t, child.Wait())
	require.NoError(t, root.WriteFile("release", nil, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	path := filepath.Join(root.Name(), "wt", "replacement")
	require.NoError(t, maker.Ensure(ctx, src, "main", "replacement", path))
	require.NoError(t, unix.Kill(detached, 0), "the descendant is alive but not holding the mirror lock")
	assert.Equal(t, Branch("replacement"), run(t, path, "branch", "--show-current"))
}

func TestMirrorNodeFixture(t *testing.T) {
	mode := os.Getenv("MIRROR_TEST_NODE")
	if mode == "" {
		return
	}
	if mode == "1" {
		mode = "orphan"
	}

	dir := os.Getenv("MIRROR_TEST_DIR")
	maker := Maker{Root: filepath.Join(dir, "node")}
	src, err := SourceOf("github.com", "github", "kl3inIT/second-bite", "")
	require.NoError(t, err)
	src.URL = filepath.Join(dir, "kl3inIT", "second-bite")
	src.Env = []string{"MIRROR_TEST_ACTION=" + mode}
	err = maker.Ensure(t.Context(), src, "main", "orphan", filepath.Join(dir, "wt", "orphan"))
	t.Errorf("orphan fixture returned before its node was killed: %v", err)
}

// Scenario: the node is killed while its cleanup's Git is still removing a worktree. A replacement node
// that is asked for the same worktree waits for that Git to exit, then makes the worktree anew, instead of
// reusing a checkout the old Git goes on to delete.
func TestCleanGitKeepsLocksAfterTheNodeDies(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}

	dir := realTempDir(t)
	origin(t, dir)
	maker := Maker{Root: filepath.Join(dir, "node")}
	src, err := SourceOf("github.com", "github", "kl3inIT/second-bite", "")
	require.NoError(t, err)
	src.URL = filepath.Join(dir, "kl3inIT", "second-bite")
	path := filepath.Join(maker.Root, "worktrees", "run_1", "tsk_1")
	require.NoError(t, maker.Ensure(t.Context(), src, "main", "tsk_1", path))
	_, admin, err := maker.managedMirror(path)
	require.NoError(t, err)

	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o700))
	fake := []byte(`#!/bin/sh
case " $* " in
*" worktree remove "*)
    echo $$ > "$CLEAN_TEST_ADMIN/ready"
    while [ ! -e "$CLEAN_TEST_RELEASE" ]; do sleep 0.05; done
    ;;
esac
exec "$CLEAN_TEST_REAL_GIT" "$@"
`)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), fake, 0o700)) //nolint:gosec // executable fixture
	release := filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })

	exe, err := os.Executable()
	require.NoError(t, err)
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestCleanNodeFixture$") //nolint:gosec // this test binary
	child.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "CLEAN_TEST_NODE=1",
		"CLEAN_TEST_ADMIN="+admin, "CLEAN_TEST_RELEASE="+release, "CLEAN_TEST_REAL_GIT="+realGit)
	child.Dir = dir
	require.NoError(t, child.Start())
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})

	var pid int
	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(filepath.Join(admin, "ready")) //nolint:gosec // the test's own worktree metadata
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 0
	}, 10*time.Second, 20*time.Millisecond, "the cleanup's Git started")
	t.Cleanup(func() { _ = unix.Kill(pid, unix.SIGKILL) })
	require.NoError(t, child.Process.Kill())
	require.Error(t, child.Wait())
	require.NoError(t, unix.Kill(pid, 0), "the cleanup's Git outlives the node")

	blocked, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err = maker.Ensure(blocked, src, "main", "tsk_1", path)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the replacement waits for the old cleanup")

	require.NoError(t, os.WriteFile(release, nil, 0o600))
	replacement, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	require.NoError(t, maker.Ensure(replacement, src, "main", "tsk_1", path))
	assert.FileExists(t, filepath.Join(path, ".git"), "the old cleanup did not delete the new checkout")
	assert.Equal(t, Branch("tsk_1"), run(t, path, "branch", "--show-current"))
}

func TestCleanNodeFixture(t *testing.T) {
	if os.Getenv("CLEAN_TEST_NODE") == "" {
		t.Skip("run by TestCleanGitKeepsLocksAfterTheNodeDies")
	}
	dir, err := os.Getwd()
	require.NoError(t, err)
	root := filepath.Join(dir, "node")
	err = Maker{Root: root}.Clean(context.Background(), filepath.Join(root, "worktrees", "run_1", "tsk_1"), true,
		func() bool { return true })
	t.Fatalf("the node was not killed during cleanup: %v", err)
}
