package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
)

// daemonSpec is what fakeDaemon starts, and the request it waits for the agent to have read before it dies.
type daemonSpec struct {
	Home, Gate string
	Dispatch   statedb.Dispatch
}

// fakeDaemon is a node daemon in a process of its own: it starts a worker and, once the agent has read the request
// it holds, exits, as a daemon that restarts does.
func fakeDaemon(path string) int {
	var spec daemonSpec

	raw, err := os.ReadFile(path) //nolint:gosec // the test's own file
	if err == nil {
		err = json.Unmarshal(raw, &spec)
	}

	exe, exeErr := os.Executable()
	if err != nil || exeErr != nil {
		fmt.Fprintln(os.Stderr, err, exeErr)

		return 2
	}

	sup := &runner.Supervisor{Home: spec.Home, Exe: exe, Logger: slog.New(slog.DiscardHandler)}
	rt := &ACPRuntime{
		Home: spec.Home, Exe: exe, Paths: map[string]string{"omp": exe}, URL: "https://hypomnema.example/",
		Env: []string{"FAKE_ACP=success", "FAKE_ACP_GATE=" + spec.Gate},
	}

	if err := sup.Start(context.Background(), rt, spec.Dispatch, newReporter()); err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 2
	}

	seen := filepath.Join(spec.Dispatch.Offer.Worktree, "methods.txt")
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		//nolint:gosec // the test's own file
		if methods, err := os.ReadFile(seen); err == nil && strings.HasSuffix(string(methods), spec.Gate) {
			return 0
		}
	}

	fmt.Fprintln(os.Stderr, "the agent never read "+spec.Gate)

	return 2
}

// Scenario (issue #2971, item 5): the daemon restarts during the ACP handshake. The adopted worker is sent its
// Task's prompt, in the session the Dispatch asks for, and each request once.
func TestAnAdoptedWorkerIsSentItsPromptOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, gate, session, methods string
		// replay forgets what the earlier daemon read of the journal, as one that died before it saved that.
		replay bool
	}{
		{name: "before initialize is answered", gate: "initialize", methods: "initialize\nsession/new\nsession/prompt"},
		{
			name: "of a follow-up", gate: "initialize", session: "ses_old",
			methods: "initialize\nsession/resume\nsession/prompt",
		},
		{name: "before the session is open", gate: "session/new", methods: "initialize\nsession/new\nsession/prompt"},
		{
			name: "after the prompt", gate: "session/prompt", replay: true,
			methods: "initialize\nsession/new\nsession/prompt",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newRig(t, "success")
			d := g.dispatch("omp", tc.session)

			raw, err := json.Marshal(daemonSpec{Home: g.sup.Home, Gate: tc.gate, Dispatch: d})
			require.NoError(t, err)
			spec := filepath.Join(t.TempDir(), "daemon.json")
			require.NoError(t, os.WriteFile(spec, raw, 0o600))

			first := exec.CommandContext(t.Context(), g.rt.Exe) //nolint:gosec // the test binary
			first.Env = append(os.Environ(), "FAKE_DAEMON="+spec)
			out, err := first.CombinedOutput()
			require.NoError(t, err, string(out))
			t.Cleanup(func() { g.sup.Release(d.ID) })

			if tc.replay {
				require.NoError(t, os.Remove(filepath.Join(g.sup.Home, "run", d.ID, "offset")))
			}

			r := newReporter()
			require.NoError(t, g.sup.Adopt(t.Context(), g.rt, d, r))
			require.NoError(t, os.WriteFile(filepath.Join(g.worktree, "gate"), nil, 0o600))
			r.wait(t)

			assert.Contains(t, g.file("prompt.txt"), "add the Google login button")
			assert.Equal(t, tc.methods, g.file("methods.txt"))
			require.Len(t, r.finished, 1)
			assert.Equal(t, "added the button", r.finished[0].Summary)
		})
	}
}
