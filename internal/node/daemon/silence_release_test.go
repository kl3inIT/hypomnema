package daemon_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// endingTurn is a turn whose result is read only once the reader of its journal was canceled, so that a release always
// lands while the worker's end is being reported.
type endingTurn struct {
	test, reader context.Context //nolint:containedctx // the test waits for the reader's cancellation
	ending       chan struct{}
}

func (e *endingTurn) Line(ctx context.Context, _ *runner.Worker, _ []byte) { e.reader = ctx }

func (e *endingTurn) Result() runner.Result {
	close(e.ending)

	select {
	case <-e.reader.Done():
	case <-e.test.Done():
	}

	return runner.Result{Done: true}
}

func (*endingTurn) Interrupt() []byte                            { return nil }
func (*endingTurn) State() []byte                                { return nil }
func (*endingTurn) Outcome(ex nodeproto.Exit) nodeproto.Finished { return nodeproto.Finished{Exit: ex} }
func (e *endingTurn) Adopted([]byte) runner.Turn                 { return e }
func (*endingTurn) Prepare(context.Context, statedb.Dispatch) (runner.Launch, error) {
	return runner.Launch{}, nil
}

// supervised is the daemon's Runner over a real Supervisor.
type supervised struct {
	*runner.Supervisor

	runtime runner.Runtime
}

func (s supervised) Start(context.Context, statedb.Dispatch, daemon.Reporter) error { return nil }
func (s supervised) ItemsAcked(nodeproto.ItemsAck)                                  {}
func (s supervised) Adopt(ctx context.Context, d statedb.Dispatch, r daemon.Reporter) error {
	return s.Supervisor.Adopt(ctx, s.runtime, d, r)
}

// Scenario: a worker that called finish has exited, and the limit passes while the Supervisor reports its end. The
// release cancels the reader of its journal, not the report: the Dispatch stays held for a final report that says what
// the worker said.
func TestAReleaseKeepsTheReportOfAWorkerThatIsEnding(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	dir := filepath.Join(home, "run", "dsp_1")
	require.NoError(t, bridge.Finish(bridge.Dir(dir), bridge.Final{Summary: "the work is done"}))
	for name, content := range map[string]string{
		shim.JournalFile: "{}\n", shim.PIDFile: "0", shim.ExitFile: `{"code":0}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	turn := &endingTurn{test: t.Context(), ending: make(chan struct{})}
	workers := supervised{
		Supervisor: &runner.Supervisor{Home: home, Logger: slog.New(slog.DiscardHandler)}, runtime: turn,
	}
	hello, pending := daemon.ReleaseWhileEndingForTest(t, "dsp_1", workers, turn.ending)

	assert.Equal(t, []string{"dsp_1"}, hello.Held)
	assert.Empty(t, hello.Claims)

	require.NotEmpty(t, pending, "the final report is queued")
	last := pending[len(pending)-1]
	assert.Equal(t, nodeproto.ReportFinished, last.Kind)
	var said nodeproto.Finished
	require.NoError(t, json.Unmarshal(last.Payload, &said))
	assert.Equal(t, "the work is done", said.Summary)
	assert.Empty(t, said.Class)
}
