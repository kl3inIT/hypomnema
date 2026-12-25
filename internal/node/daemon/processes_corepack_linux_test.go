package daemon

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startWaiting runs a shell script that waits on its standard input as argv0 with args, so the process shows that
// command line in /proc for as long as the test runs.
func startWaiting(t *testing.T, argv0, script, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{script}, args...)...)
	cmd.Args[0] = argv0
	cmd.Dir = dir
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	ready := make([]byte, 1)
	_, err = io.ReadFull(stdout, ready)
	require.NoError(t, err)
}

// Scenario: issue #2961. Corepack loads the package manager into its own Node process and changes only the
// JavaScript process.argv, so no path of the install shows in /proc. The launcher it was started from does.
func TestACorepackProcessUsesTheInstallsOfItsHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	launcher := filepath.Join(root, "lib", "node_modules", "corepack", "dist", "pnpm.js")
	bin := filepath.Join(root, "bin")
	require.NoError(t, os.MkdirAll(filepath.Dir(launcher), 0o700))
	require.NoError(t, os.MkdirAll(bin, 0o700))
	require.NoError(t, os.WriteFile(launcher, []byte("echo ready\nread -r _\n"), 0o600))
	shim := filepath.Join(bin, "pnpm")
	require.NoError(t, os.Symlink("../lib/node_modules/corepack/dist/pnpm.js", shim))
	other := filepath.Join(root, "standalone", "pnpm")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o700))
	require.NoError(t, os.WriteFile(other, []byte("echo ready\nread -r _\n"), 0o600))

	for name, tc := range map[string]struct {
		argv0, script, cwd string
		env                func(home string) []string
		pnpm, npm          bool
	}{
		"a shim": {
			argv0: "node", script: shim, pnpm: true, npm: true,
			env: func(home string) []string { return []string{"COREPACK_HOME=" + home} },
		},
		"a shim named relative to its directory": {
			argv0: "node", script: "bin/pnpm", cwd: root, pnpm: true, npm: true,
			env: func(home string) []string { return []string{"COREPACK_HOME=" + home} },
		},
		"the default home under XDG_CACHE_HOME": {
			argv0: "node", script: shim, pnpm: true, npm: true,
			env: func(home string) []string {
				return []string{"XDG_CACHE_HOME=" + filepath.Dir(filepath.Dir(home))}
			},
		},
		"npm, which writes its title over its command line": {
			argv0: "npm install", script: other, npm: true,
			env: func(home string) []string { return []string{"COREPACK_HOME=" + home} },
		},
		"another corepack home": {
			argv0: "node", script: shim,
			env: func(home string) []string { return []string{"COREPACK_HOME=" + home + "-other"} },
		},
		"a pnpm that is not corepack's": {
			argv0: "node", script: other,
			env: func(home string) []string { return []string{"COREPACK_HOME=" + home} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			cache, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			home := filepath.Join(cache, "node", "corepack")
			pnpm := filepath.Join(home, "v1", "pnpm", "10.28.2")
			npm := filepath.Join(home, "v1", "npm", "10.9.2")
			require.NoError(t, os.MkdirAll(pnpm, 0o700))
			require.NoError(t, os.MkdirAll(npm, 0o700))
			startWaiting(t, tc.argv0, tc.script, tc.cwd, tc.env(home), "install")

			began := time.Now()
			used, known := ProcessesUsingAny([]string{pnpm, npm, filepath.Dir(home), cache + "-unrelated"})
			t.Logf("scan took %s", time.Since(began))
			require.True(t, known)
			assert.Equal(t, tc.pnpm, used[pnpm], "pnpm install")
			assert.Equal(t, tc.npm, used[npm], "npm install")
			assert.Equal(t, tc.pnpm || tc.npm, used[filepath.Dir(home)], "a directory that holds the corepack home")
			assert.False(t, used[cache+"-unrelated"])
		})
	}
}
