package worker_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubTools is a PATH of fakes for what setup.sh calls: uname says the machine, curl records the URLs it is asked for
// and fails, so the script stops at its first download. Only the commands the script needs before that are linked in.
func stubTools(t *testing.T, uname string) (dir, urls string) {
	t.Helper()

	dir = t.TempDir()
	urls = filepath.Join(dir, "urls")

	machine := strings.Fields(uname)
	write := func(name, body string) {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o600))
		require.NoError(t, os.Chmod(path, 0o700)) //nolint:gosec // a stub the test runs
	}
	write("uname", `case "$1" in -s) echo `+machine[0]+`;; -m) echo `+machine[1]+`;; esac`)
	write("curl", `for a; do case "$a" in http*) echo "$a" >>"`+urls+`";; esac; done; exit 22`)

	used := []string{
		"sh", "awk", "sed", "mktemp", "rm", "mkdir", "ln", "grep", "mv", "tar", "cat", "cut", "cp", "chmod", "head",
	}
	for _, name := range used {
		path, err := exec.LookPath(name)
		require.NoError(t, err)
		require.NoError(t, os.Symlink(path, filepath.Join(dir, name)))
	}

	return dir, urls
}

func runSetup(t *testing.T, uname string) string {
	t.Helper()

	root, err := filepath.Abs("../..")
	require.NoError(t, err)

	tools, urls := stubTools(t, uname)
	script := filepath.Join(root, "deploy/worker/setup.sh")
	cmd := exec.CommandContext(t.Context(), filepath.Join(tools, "sh"), script) //nolint:gosec // the stubbed shell
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + tools, "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
	out, _ := cmd.CombinedOutput()
	got, _ := os.ReadFile(urls) //nolint:gosec // a file of the test's own

	return string(out) + string(got)
}

// A Mac with Apple silicon gets the darwin archives, as Linux gets its own, and the script does not stop at "Linux only".
func TestSetupKnowsAppleSilicon(t *testing.T) {
	got := runSetup(t, "Darwin arm64")

	assert.Contains(t, got, ".darwin-arm64.tar.gz")
	assert.NotContains(t, got, "Linux only")
}

func TestSetupKnowsLinuxArm(t *testing.T) {
	assert.Contains(t, runSetup(t, "Linux aarch64"), ".linux-arm64.tar.gz")
}
