package e2e

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// quietRuntime runs `cat` as a worker's CLI: it lives until it is killed and does nothing by itself, so the test does
// the worker's part in its worktree. It keeps the first message each worker would have been given.
type quietRuntime struct {
	mu      sync.Mutex
	prompts map[string]string
}

func (rt *quietRuntime) Prepare(_ context.Context, d statedb.Dispatch) (runner.Launch, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	rt.prompts[d.ID] = runner.Prompt(d)

	return runner.Launch{
		Format: "quiet",
		Write: func(_ string, hostEnv []string) (shim.Spec, error) {
			return shim.Spec{Argv: []string{"cat"}, Env: append(os.Environ(), hostEnv...)}, nil
		},
		First: [][]byte{[]byte(`{"session":"ses_` + d.ID + `"}`)},
		Turn:  quietTurn{},
	}, nil
}

func (rt *quietRuntime) Adopted([]byte) runner.Turn { return quietTurn{} }

func (rt *quietRuntime) prompt(id string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.prompts[id]
}

type quietTurn struct{}

func (quietTurn) Line(ctx context.Context, w *runner.Worker, raw []byte) {
	var l struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(raw, &l) == nil && l.Session != "" {
		w.Started(ctx, l.Session)
	}
}

func (quietTurn) Interrupt() []byte     { return nil }
func (quietTurn) Result() runner.Result { return runner.Result{} }
func (quietTurn) State() []byte         { return nil }
func (quietTurn) Outcome(ex nodeproto.Exit) nodeproto.Finished {
	return nodeproto.Finished{Class: "worker_error", Exit: ex}
}

type quietRunner struct {
	*runner.Supervisor

	rt *quietRuntime
}

func (r quietRunner) Start(ctx context.Context, d statedb.Dispatch, rep daemon.Reporter) error {
	return r.Supervisor.Start(ctx, r.rt, d, rep)
}

func (r quietRunner) Adopt(ctx context.Context, d statedb.Dispatch, rep daemon.Reporter) error {
	return r.Supervisor.Adopt(ctx, r.rt, d, rep)
}

func (quietRunner) ItemsAcked(nodeproto.ItemsAck) {}

// gitNode is a real daemon with the real Supervisor and its worktrees, on a line the test cuts.
type gitNode struct {
	line  *line
	rt    *quietRuntime
	root  string
	state *statedb.DB
}

func (w *world) gitNode(token, hosts string) *gitNode {
	w.t.Helper()

	exe, err := os.Executable()
	require.NoError(w.t, err)
	target, err := url.Parse(w.url)
	require.NoError(w.t, err)
	home := shortSocketTempDir(w.t)
	n := &gitNode{line: newLine(w.t, target.Host), rt: &quietRuntime{prompts: map[string]string{}}, root: w.t.TempDir()}
	n.state, err = statedb.Open(w.t.Context(), filepath.Join(w.t.TempDir(), "state.db"), time.Now)
	require.NoError(w.t, err)

	logger := slog.New(slog.DiscardHandler)
	sup := &runner.Supervisor{Home: home, Exe: exe, Logger: logger, Worktrees: worktree.Maker{
		Root: home, URL: filepath.ToSlash(hosts) + "/%s", Logger: logger,
	}}
	d := daemon.New(daemon.Config{
		URL: "http://" + n.line.listener.Addr().String(), Token: token, WorktreeRoot: n.root, Version: "test",
		Runtimes:   []nodeproto.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.319"}},
		LeaseEvery: 50 * time.Millisecond,
	}, n.state, quietRunner{Supervisor: sup, rt: n.rt}, logger)

	ctx, cancel := context.WithCancel(context.WithoutCancel(w.t.Context()))
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	w.t.Cleanup(func() {
		cancel()
		assert.NoError(w.t, <-done)
		// Release returns after the worker's last checkpoint and report, which write in the home and the state.
		for id := range n.rt.prompts {
			sup.Release(id)
		}
		assert.NoError(w.t, n.state.Close())
	})

	return n
}

// place schedules the Task's next Dispatch, waits until its worker runs, and returns its id and worktree.
func (w *world) place(n *gitNode, task string) (id, path string) {
	w.t.Helper()

	require.Eventually(w.t, func() bool {
		s, err := w.svc.Schedule(w.t.Context())
		require.NoError(w.t, err)
		if len(s.Created) == 1 {
			id = s.Created[0]
		}

		return id != ""
	}, silentWait, 20*time.Millisecond, "the Task is placed")
	require.Eventually(w.t, func() bool { return w.dispatch(id).Status == orchestration.DispatchRunning },
		silentWait, 20*time.Millisecond, "the worker runs")
	require.NotEmpty(w.t, n.rt.prompt(id), "on the node expected")

	held, err := n.state.Get(w.t.Context(), id)
	require.NoError(w.t, err)
	require.Contains(w.t, held.Offer.Worktree, task)

	return id, held.Offer.Worktree
}

// lose cuts the node's line and lets the control plane end its Dispatch as lost.
func (w *world) lose(n *gitNode, id string) {
	w.t.Helper()

	n.line.set(true)
	require.Eventually(w.t, func() bool {
		w.clock.advance(orchestration.UnknownTimeout + time.Minute)
		_, err := w.svc.Reap(w.t.Context())
		require.NoError(w.t, err)

		return w.dispatch(id).Status == orchestration.DispatchFailed
	}, silentWait, 20*time.Millisecond, "the Dispatch is given up")
	w.clock.advance(orchestration.BackoffMax)
	require.Equal(w.t, orchestration.FailureLost, w.dispatch(id).FailureClass)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()

	// No maintenance is left running in a repository the test removes.
	args = append([]string{"-c", "maintenance.auto=false"}, args...)
	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // the test's own git commands
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)

	return strings.TrimSpace(string(out))
}

// Scenario (issue #2955, acceptance 3): node A pushes a commit, leaves uncommitted work and is lost; the Task goes to
// node B, which goes on from A's commit, pushes one of its own and is lost; the Task comes back to A. A's old worktree
// is as its worker left it, and the new worker is told of B's commit, how to merge it, and of the uncommitted work.
func TestATaskBackOnItsFirstNodeIsToldWhatTheHostHas(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the quiet worker is cat")
	}

	hosts := t.TempDir()
	host := filepath.Join(hosts, "kl3inIT", "second-bite")
	require.NoError(t, os.MkdirAll(host, 0o700))
	git(t, host, "init", "-q", "--bare", "-b", "main")
	seed := t.TempDir()
	git(t, seed, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(seed, "README.md"), []byte("widgets\n"), 0o600))
	git(t, seed, "add", ".")
	git(t, seed, "commit", "-q", "-m", "base")
	git(t, seed, "push", "-q", host, "main")

	w := newWorld(t)
	a := w.gitNode(w.token, hosts)
	run, err := w.svc.CreateRun(t.Context(), orchestration.NewRun{
		Objective: "o", CreatedBy: "owner", Repo: "kl3inIT/second-bite",
	})
	require.NoError(t, err)
	tasks, err := w.svc.CreateTasks(t.Context(), run.ID, []orchestration.NewTask{
		{Ref: "a", Profile: "implementer", Spec: "add the Google login button"},
	})
	require.NoError(t, err)
	task := tasks[0].ID
	push := "hyp/" + task

	work := func(path, name string) string {
		require.NoError(t, os.WriteFile(filepath.Join(path, name), []byte(name+"\n"), 0o600))
		git(t, path, "add", name)
		git(t, path, "commit", "-q", "-m", name)
		git(t, path, "push", "-q", "origin", "HEAD:refs/heads/"+push)

		return git(t, path, "rev-parse", "HEAD")
	}

	first, onA := w.place(a, task)
	assert.Contains(t, a.rt.prompt(first), "started from main. ")
	x := work(onA, "x.txt")
	require.NoError(t, os.WriteFile(filepath.Join(onA, "README.md"), []byte("half done\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(onA, "notes.txt"), []byte("untracked\n"), 0o600))

	// B connects after the clock moved: its hello says that it is there now, with no wait for its next heartbeat.
	w.lose(a, first)
	_, token, err := w.svc.AddNode(t.Context(), "node_b", 2)
	require.NoError(t, err)
	b := w.gitNode(token, hosts)

	second, onB := w.place(b, task)
	assert.Contains(t, b.rt.prompt(second), "started from commit "+x+", then the head of `"+push+"` on the host. ")
	y := work(onB, "y.txt")

	// A is back while B works, and lets go of the worker it lost.
	a.line.set(false)
	require.Eventually(t, func() bool {
		held, err := a.state.List(t.Context())
		require.NoError(t, err)

		return len(held) == 0
	}, silentWait, 20*time.Millisecond, "A forgets its first Dispatch")
	w.lose(b, second)
	// A says hello again, as the clock moved past its last heartbeat.
	a.line.set(true)
	a.line.set(false)
	third, again := w.place(a, task)
	require.Equal(t, onA, again)

	prompt := a.rt.prompt(third)
	merge := "git fetch origin " + push + " && git merge FETCH_HEAD"
	assert.Contains(t, prompt, "already here, now at commit "+x+". This directory may hold changes that are not "+
		"committed: check `git status` before you edit, and discard none you did not make. `"+push+"` on the host has "+
		"1 commit this worktree lacks: merge it with `"+merge+"`. ")
	assert.Contains(t, prompt, "An earlier worker was assigned this task, and Hypomnema has no completed turn from its last attempt.")
	assert.Equal(t, x, git(t, onA, "rev-parse", "HEAD"))
	assert.Equal(t, "M README.md\n?? notes.txt", git(t, onA, "status", "--porcelain"))

	git(t, onA, "fetch", "-q", "origin", push)
	git(t, onA, "merge", "-q", "FETCH_HEAD")
	assert.Equal(t, y, git(t, onA, "rev-parse", "HEAD"))
	assert.Equal(t, "M README.md\n?? notes.txt", git(t, onA, "status", "--porcelain"), "the merge keeps what was not committed")
}
