package runner

import (
	"context"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap/dockertest"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// createContainer creates a container through the worker's DOCKER_HOST, as `docker run` does.
func createContainer() bool {
	path, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if !ok {
		return false
	}

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/v1.47/containers/create",
		strings.NewReader(`{"Image":"clickhouse"}`))
	if err != nil {
		return false
	}

	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()

	return resp.StatusCode == http.StatusCreated
}

// Scenario: issue #2593. A worker starts a container through Docker and its Dispatch ends, however it ends: what the
// worker made goes, with its anonymous volume; the owner's container and another Dispatch's stay.
func TestAWorkersDockerObjectsEndWithIt(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("the node cleans Docker objects on Linux only")
	}

	for _, tc := range []struct {
		name, mode string
		// end ends the worker as the outcome does; nil: it ends by itself.
		end func(g *rig)
		// noInterrupt: the worker does not answer an interrupt, and its stop kills it.
		noInterrupt bool
	}{
		{name: "success", mode: "docker-finish"},
		{name: "failure", mode: "docker-fail"},
		{name: "cancel", mode: "docker", end: func(g *rig) { g.sup.Stop("dsp_1") }},
		{name: "timeout", mode: "docker", noInterrupt: true, end: func(g *rig) { g.sup.Stop("dsp_1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			engine := dockertest.Start(t)
			g := newRig(t, tc.mode)
			g.sup.Docker = dockerreap.NewWatch(dockerreap.Setup{Socket: engine.Socket, Node: g.sup.Home}, nil)
			t.Cleanup(func() { _ = shim.KillRecorded(g.sup.dir("dsp_1")) })

			made := engine.AddContainer(dockerreap.Setup{Node: g.sup.Home}.Labels("dsp_1"), 10, 100)
			anon := engine.VolumesOf(made)[0]
			owners := engine.AddContainer(nil, 10, 100)
			another := engine.AddContainer(dockerreap.Setup{Node: g.sup.Home}.Labels("dsp_2"), 10, 0)

			var rt Runtime = g.rt
			if tc.noInterrupt {
				rt = noInterruptRuntime{g.rt}
			}

			report := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), rt, g.dispatch(), report))
			require.Eventually(t, func() bool { return len(engine.Creates()) == 1 }, 20*time.Second, 20*time.Millisecond,
				"the worker creates its container through its shim")

			labels, _ := engine.Creates()[0]["Labels"].(map[string]any)
			assert.Equal(t, map[string]any{dockerreap.LabelDispatch: "dsp_1", dockerreap.LabelNode: g.sup.Home}, labels)

			if tc.end != nil {
				require.Eventually(t, func() bool { return report.startedCount() == 1 }, 20*time.Second,
					20*time.Millisecond)
				tc.end(g)
			}

			report.wait(t)
			require.Eventually(t, func() bool { return len(engine.Containers()) == 2 }, 20*time.Second,
				20*time.Millisecond, "the worker's containers go once its end is reported")

			assert.False(t, engine.HasContainer(made))
			assert.False(t, engine.HasVolume(anon))
			assert.True(t, engine.HasContainer(owners))
			assert.True(t, engine.HasContainer(another))
		})
	}
}
