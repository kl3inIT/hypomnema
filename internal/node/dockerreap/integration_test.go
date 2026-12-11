//go:build unix

package dockerreap_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario: issue #2593 on a real Docker Engine, skipped where the test reaches none. A worker runs `docker` through
// its shim's socket: a container that writes to an anonymous volume, a piped `docker run -i`, a `docker rm` without
// -v, and a run that mounts a named volume not there yet; its Dispatch ends, and what it made is gone. Only the test's own labeled objects are touched.
func TestARealDispatchsContainerAndVolumeGo(t *testing.T) {
	t.Parallel()

	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no docker CLI")
	}

	setup := dockerreap.Probe(t.Context(), "/hypomnema-test/"+platform.NewID("node"))
	if !setup.On() {
		t.Skip(setup.Reason)
	}

	id := platform.NewID("dsp")
	path := filepath.Join(shortDir(t), dockerreap.SocketFile)
	closer, err := dockerreap.Listen(t.Context(), path, setup.Socket, setup.Labels(id))
	require.NoError(t, err)
	t.Cleanup(func() { _ = closer.Close() })

	reaper := setup.Reaper(nil)
	t.Cleanup(func() { _, _ = reaper.Remove(context.WithoutCancel(t.Context()), id) })

	run := func(stdin string, args ...string) string {
		t.Helper()

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()

		cmd := exec.CommandContext(ctx, docker, args...) //nolint:gosec // the docker CLI with the test's own arguments
		cmd.Env = append(os.Environ(), "DOCKER_HOST="+dockerreap.DockerHost(path), "DOCKER_CONTEXT=")
		cmd.Stdin = strings.NewReader(stdin)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		require.NoError(t, cmd.Run(), "docker %v: %s", args, errOut.String())

		return strings.TrimSpace(out.String())
	}

	assert.Equal(t, "hello", run("hello\n", "run", "--rm", "-i", "alpine", "cat"),
		"a piped run's output comes back after its input ends")

	// Testcontainers mounts DOCKER_HOST's socket into Ryuk (testcontainers-go reaper.go:876-891).
	run("", "run", "--rm", "-v", path+":/var/run/docker.sock", "alpine", "test", "-S", "/var/run/docker.sock")

	removed := run("", "run", "-d", "-v", "/data", "alpine", "sh", "-c", "echo x > /data/x; sleep 300")
	removedVolume := run("", "inspect", "-f", "{{range .Mounts}}{{.Name}}{{end}}", removed)
	run("", "rm", "-f", removed)
	assert.False(t, exists(t, docker, "volume", removedVolume), "a `docker rm` of its own container takes its volume")

	container := run("", "run", "-d", "-v", "/data", "alpine", "sh", "-c", "echo x > /data/x; sleep 300")
	volume := run("", "inspect", "-f", "{{range .Mounts}}{{.Name}}{{end}}", container)
	require.NotEmpty(t, volume)
	assert.Equal(t, id, run("", "inspect", "-f", `{{index .Config.Labels "hypomnema.dispatch"}}`, container))

	// A named volume not there yet, which the Engine would make without labels (issue #2604).
	named := "hypomnema-test-" + id
	run("", "run", "--rm", "-v", named+":/data", "alpine", "true")

	done, err := reaper.Remove(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, 1, done.Containers)
	assert.False(t, exists(t, docker, "container", container))
	assert.False(t, exists(t, docker, "volume", volume))
	assert.False(t, exists(t, docker, "volume", named))
}

func exists(t *testing.T, docker, kind, name string) bool {
	t.Helper()

	//nolint:gosec // the docker CLI with the test's own names
	return exec.CommandContext(t.Context(), docker, kind, "inspect", name).Run() == nil
}
