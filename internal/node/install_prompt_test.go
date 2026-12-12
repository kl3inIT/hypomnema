//go:build unix

package node

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/require"
)

const promptHelperEnv = "HYPOMNEMA_TEST_PROMPT_HELPER"

// The helper re-runs this test binary as the process the install script starts, so that its controlling
// terminal and its stdin are the ones a real `curl | sh` gives it.
func TestPromptTokenHelper(t *testing.T) {
	if os.Getenv(promptHelperEnv) == "" {
		t.Skip("run by the prompt tests")
	}

	token, err := promptToken()
	if err != nil {
		_, _ = os.Stdout.WriteString("ERR:" + err.Error() + "\n")
		os.Exit(0)
	}

	_, _ = os.Stdout.WriteString("TOKEN:" + token + "\n")
	os.Exit(0)
}

func runPromptHelper(t *testing.T, withTTY bool, typed string) string {
	t.Helper()

	args := []string{"-test.run=^TestPromptTokenHelper$"}
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...) //nolint:gosec // G204: this test binary
	cmd.Env = append(os.Environ(), promptHelperEnv+"=1")

	// stdin is a pipe at EOF, as when the script comes from curl.
	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, pw.Close())

	cmd.Stdin = pr

	var out bytes.Buffer

	if !withTTY {
		cmd.Stdout = &out
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		require.NoError(t, cmd.Run())

		return out.String()
	}

	ptmx, tty, err := pty.Open()
	require.NoError(t, err)

	defer ptmx.Close() //nolint:errcheck // a test terminal
	defer tty.Close()  //nolint:errcheck // a test terminal

	cmd.Stdout = tty
	cmd.Stderr = tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	require.NoError(t, cmd.Start())
	require.NoError(t, tty.Close())

	go func() {
		time.Sleep(300 * time.Millisecond)
		_, _ = ptmx.WriteString(typed + "\n")
	}()

	raw, _ := io.ReadAll(ptmx) // EIO when the child exits.
	require.NoError(t, cmd.Wait())

	return string(raw)
}

func TestPromptTokenReadsTheTerminalWhenStdinIsAPipe(t *testing.T) {
	out := runPromptHelper(t, true, "hyp_node_v1_fixture")

	require.Contains(t, out, "TOKEN:hyp_node_v1_fixture")
	require.NotContains(t, out, "hyp_node_v1_fixture\r\nTOKEN", "the token is not echoed")
}

func TestPromptTokenWithoutATerminalNamesTheEnvironmentVariable(t *testing.T) {
	out := runPromptHelper(t, false, "")

	require.Contains(t, out, "HYPOMNEMA_NODE_TOKEN=<token>")
	require.Contains(t, out, "hypomnema nodes add")
}

func TestPromptTokenEmptyAnswerNamesTheEnvironmentVariable(t *testing.T) {
	out := runPromptHelper(t, true, "")

	require.Contains(t, out, "ERR:")
	require.Contains(t, out, "HYPOMNEMA_NODE_TOKEN=<token>")
}
