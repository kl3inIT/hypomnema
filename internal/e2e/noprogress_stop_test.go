package e2e

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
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
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// slowStops is a quietRunner whose workers take as long to stop as the test wants, as a CLI that ignores its interrupt
// does. It keeps, for each worker about to start, the workers on the node whose end was not confirmed by then.
type slowStops struct {
	quietRunner

	home string
	may  chan struct{}

	mu     sync.Mutex
	ids    []string
	beside map[string][]string
}

func (r *slowStops) Start(ctx context.Context, d statedb.Dispatch, rep daemon.Reporter) error {
	r.mu.Lock()
	for _, id := range r.ids {
		if exit, done, err := shim.ReadExit(r.dir(id)); err != nil || !done || exit.Unconfirmed {
			r.beside[d.ID] = append(r.beside[d.ID], id)
		}
	}
	r.ids = append(r.ids, d.ID)
	r.mu.Unlock()

	return r.quietRunner.Start(ctx, d, rep)
}

func (r *slowStops) Stop(id string) {
	go func() {
		<-r.may
		r.quietRunner.Stop(id)
	}()
}

func (r *slowStops) dir(id string) string { return filepath.Join(r.home, "run", id) }

func (r *slowStops) startedBeside(id string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.beside[id]
}

// slowStopNode runs a real daemon with the real Supervisor and its shims. It renews leases as rarely as a node does, so
// a refused renewal does not end a worker within the test.
func (w *world) slowStopNode() *slowStops {
	w.t.Helper()

	exe, err := os.Executable()
	require.NoError(w.t, err)
	home := shortSocketTempDir(w.t)
	state, err := statedb.Open(w.t.Context(), filepath.Join(w.t.TempDir(), "state.db"), time.Now)
	require.NoError(w.t, err)

	logger := slog.New(slog.DiscardHandler)
	sup := &runner.Supervisor{Home: home, Exe: exe, Logger: logger}
	r := &slowStops{
		quietRunner: quietRunner{Supervisor: sup, rt: &quietRuntime{prompts: map[string]string{}}},
		home:        home, may: make(chan struct{}), beside: map[string][]string{},
	}
	d := daemon.New(daemon.Config{
		URL: w.url, Token: w.token, WorktreeRoot: w.t.TempDir(), Version: "test",
		Runtimes: []nodeproto.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.319"}},
	}, state, r, logger)

	ctx, cancel := context.WithCancel(context.WithoutCancel(w.t.Context()))
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	w.t.Cleanup(func() {
		cancel()
		assert.NoError(w.t, <-done)
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, id := range r.ids {
			sup.Release(id)
		}
		assert.NoError(w.t, state.Close())
	})

	return r
}

// runs schedules until a Dispatch is created and its worker runs, the node in contact.
func (w *world) runs(node string) string {
	w.t.Helper()

	var id string
	require.Eventually(w.t, func() bool {
		if node != "" {
			require.NoError(w.t, w.svc.NodeHeartbeat(w.t.Context(), node))
		}
		s, err := w.svc.Schedule(w.t.Context())
		require.NoError(w.t, err)
		if len(s.Created) == 1 {
			id = s.Created[0]
		}

		return id != ""
	}, silentWait, 20*time.Millisecond, "the Task is placed")
	require.Eventually(w.t, func() bool { return w.dispatch(id).Status == orchestration.DispatchRunning },
		silentWait, 20*time.Millisecond, "the worker runs")

	return id
}

// Scenario (issue #2956): a worker makes no progress, for five minutes since its start or for four hours, and is slow
// to stop. While its shim is alive no other worker starts for its Task. Once its stop is confirmed the Dispatch ends as
// its case does, and the next worker starts alone and is told that an earlier one was interrupted.
func TestTheNextWorkerStartsOnlyOnceTheOneWithoutProgressStopped(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the quiet worker is cat")
	}

	const backup = "claude-sonnet-5-5"

	for _, tt := range []struct {
		name     string
		profile  string
		quiet    time.Duration
		class    orchestration.FailureClass
		failures int
		next     string
	}{
		{name: "five minutes since its start", profile: "builder", quiet: orchestration.WorkerErrorFirstProgress,
			class: orchestration.FailureWorkerError, next: backup},
		{name: "four hours", profile: "implementer", quiet: orchestration.ZombieNoProgressAfter,
			class: orchestration.FailureLost, failures: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			_, err := w.svc.Profiles().ApplyProvider(t.Context(), "gateway",
				"name: gateway\nkind: model_gateway\nmodels: ["+workerModel+", "+backup+"]\n")
			require.NoError(t, err)
			_, _, err = w.svc.Profiles().ApplyProfile(t.Context(), "", "name: builder\ndescription: d\nruntime: claude\n"+
				"model: {provider: gateway, name: "+workerModel+"}\nfallbacks: [gateway/"+backup+"]\n")
			require.NoError(t, err)
			r := w.slowStopNode()

			run, err := w.svc.CreateRun(t.Context(), orchestration.NewRun{Objective: "o", CreatedBy: "owner"})
			require.NoError(t, err)
			tasks, err := w.svc.CreateTasks(t.Context(), run.ID, []orchestration.NewTask{
				{Ref: "a", Profile: tt.profile, Spec: "add the Google login button"},
			})
			require.NoError(t, err)
			task := tasks[0].ID

			first := w.runs("")
			d := w.dispatch(first)
			pid, err := shim.PID(r.dir(first))
			require.NoError(t, err)

			for i := range int(tt.quiet / time.Minute) {
				w.clock.advance(time.Minute)
				_, err := w.svc.Heartbeat(t.Context(), orchestration.NodeCall{
					NodeID: d.NodeID, DispatchID: first, Epoch: d.Epoch, RequestID: fmt.Sprintf("req_beat_%d", i),
				})
				require.NoError(t, err)
			}
			_, err = w.svc.Reap(t.Context())
			require.NoError(t, err)

			// Past the back-off of a first failure, and within the lease.
			w.clock.advance(orchestration.BackoffBase * 3 / 2)
			require.NoError(t, w.svc.NodeHeartbeat(t.Context(), d.NodeID))
			s, err := w.svc.Schedule(t.Context())
			require.NoError(t, err)
			require.True(t, shim.Alive(pid), "the first worker's shim is alive")
			require.Empty(t, s.Created, "no second worker starts beside it")
			assert.Equal(t, orchestration.DispatchStopping, w.dispatch(first).Status)

			close(r.may)
			require.Eventually(t, func() bool { return w.dispatch(first).Settled() }, silentWait, 20*time.Millisecond,
				"the stop is confirmed")
			ended := w.dispatch(first)
			assert.Equal(t, orchestration.DispatchFailed, ended.Status)
			assert.Equal(t, tt.class, ended.FailureClass)
			got, err := w.svc.GetTask(t.Context(), task)
			require.NoError(t, err)
			assert.Equal(t, tt.failures, got.FailureCount)

			w.clock.advance(orchestration.BackoffMax)
			second := w.runs(d.NodeID)
			assert.Empty(t, r.startedBeside(second), "the first worker's end was confirmed before the second began")
			if tt.next != "" {
				assert.Equal(t, tt.next, w.dispatch(second).Model)
			}
			assert.True(t, w.dispatch(second).Recovery)
			assert.Contains(t, r.rt.prompt(second), "An earlier worker was assigned this task, and Hypomnema has no "+
				"completed turn from its last attempt.")
		})
	}
}
