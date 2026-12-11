//go:build unix

package shim

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2596): the journal cannot take the worker's line, as on a full disk, and the worker waits on stdin
// for an answer to that line, which the daemon never reads. The shim stops the worker at once and records why,
// instead of leaving it waiting for ever.
func TestAJournalThatCannotBeWrittenStopsTheWorker(t *testing.T) {
	t.Parallel()
	dir := shimTestDir(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, WriteSpec(dir, Spec{Argv: []string{exe, "shim-test-worker", "line-then-lasting"}, Dir: dir,
		Env: os.Environ()}))
	// A file size limit of 8 blocks makes the journal's write fail with EFBIG, as ENOSPC fails it on a full disk;
	// the smaller files the shim writes still fit.
	//nolint:gosec // the test binary, under the shell's own ulimit
	shim := exec.CommandContext(t.Context(), "sh", "-c", `ulimit -f 8 && exec "$0" shim --dir "$1"`, exe, dir)
	require.NoError(t, shim.Start())
	t.Cleanup(func() { _ = Stop(t.Context(), dir, "test cleanup") })
	waited := make(chan error, 1)
	go func() { waited <- shim.Wait() }()

	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker went on waiting after its journal failed")
	}
	exit, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, strings.Contains(exit.Error, "the journal could not be written"), exit.Error)
	assert.Equal(t, killSignal(), exit.Signal)
}
