//go:build unix

package shim

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
)

func init() {
	platformWorkers["docker-host"] = func() int {
		root, err := os.OpenRoot(".")
		if err != nil {
			return 1
		}
		defer root.Close() //nolint:errcheck // directory handle
		if err := root.WriteFile("docker-host.txt", []byte(os.Getenv("DOCKER_HOST")), 0o600); err != nil {
			return 1
		}
		return 0
	}
}

// Issue #2604: when the shim cannot serve its worker the Docker socket, the worker's DOCKER_HOST names the Engine
// itself rather than a socket nothing serves, and the shim says so in its stderr log.
func TestAWorkerReachesTheEngineWhenItsDockerSocketCannotBeServed(t *testing.T) {
	t.Parallel()

	dir := shimTestDir(t)
	// A directory in the socket's place, with something in it, which the shim cannot remove to listen there.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, dockerreap.SocketFile, "taken"), 0o700))

	exe, err := os.Executable()
	require.NoError(t, err)
	env := append(os.Environ(), "DOCKER_HOST="+dockerreap.DockerHost(filepath.Join(dir, dockerreap.SocketFile)))
	require.NoError(t, WriteSpec(dir, Spec{
		Argv: []string{exe, "shim-test-worker", "docker-host"}, Dir: dir, Env: env,
		Docker: &Docker{Upstream: "/run/engine/docker.sock", Labels: map[string]string{"k": "v"}},
	}))
	_, err = Start(exe, dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Stop(t.Context(), dir, "test cleanup") })

	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	var got []byte
	require.Eventually(t, func() bool {
		got, err = root.ReadFile("docker-host.txt")
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, "unix:///run/engine/docker.sock", string(got))

	stderr, err := root.ReadFile(StderrFile)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "unix:///run/engine/docker.sock")
}
