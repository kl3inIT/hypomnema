//go:build linux || darwin

package node

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strings"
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

	// Type only once the prompt has turned echo off, as a person does after seeing it; a token typed
	// earlier would be echoed and hide a prompt that never hid its input.
	waitForEchoOff(t, int(ptmx.Fd()))

	_, err = ptmx.WriteString(typed + "\n")
	require.NoError(t, err)

	raw, _ := io.ReadAll(ptmx) // EIO when the child exits.
	require.NoError(t, cmd.Wait())

	return string(raw)
}

// waitForEchoOff blocks until the terminal at fd stops echoing, which the token prompt does before it
// reads the token.
func waitForEchoOff(t *testing.T, fd int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		off, err := terminalEchoOff(fd)
		if err == nil && off {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the token prompt did not stop echoing the terminal: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPromptTokenReadsTheTerminalWhenStdinIsAPipe(t *testing.T) {
	out := runPromptHelper(t, true, "hyp_node_v1_fixture")

	require.Contains(t, out, "TOKEN:hyp_node_v1_fixture")
	require.Equal(t, 1, strings.Count(out, "hyp_node_v1_fixture"), "the token is printed once and never echoed")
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
