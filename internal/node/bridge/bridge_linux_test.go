package bridge_test

import (
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const fullDiskDir = "BRIDGE_TEST_FULL_DISK_DIR"

// Scenario (issue #2650): the disk fills while the worker asks. The part of the question written is removed, so the
// questions asked before it are still read. A file size limit makes the write fail as a full disk does, in a child
// process so the limit holds nothing else back.
func TestAQuestionTheDiskCannotHoldLeavesNoPart(t *testing.T) {
	if dir := os.Getenv(fullDiskDir); dir != "" {
		askOnAFullDisk(t, dir)

		return
	}

	t.Parallel()

	dir := t.TempDir()
	_, err := bridge.Ask(dir, nodeproto.Ask{Text: "first", To: "coordinator"})
	require.NoError(t, err)

	//nolint:gosec // G204: this test binary
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAQuestionTheDiskCannotHoldLeavesNoPart$")
	cmd.Env = append(os.Environ(), fullDiskDir+"="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	asked, err := bridge.Questions(dir)
	require.NoError(t, err)
	require.Len(t, asked, 1)
	assert.Equal(t, "first", asked[0].Ask.Text)
}

func askOnAFullDisk(t *testing.T, dir string) {
	signal.Ignore(syscall.SIGXFSZ)
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 64, Max: 64}))

	_, err := bridge.Ask(dir, nodeproto.Ask{Text: strings.Repeat("a long question ", 64), To: "owner"})
	require.ErrorIs(t, err, syscall.EFBIG)
}
