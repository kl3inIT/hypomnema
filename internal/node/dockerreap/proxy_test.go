//go:build unix

package dockerreap_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap/dockertest"
)

func shortDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "px-") //nolint:usetesting // t.TempDir's path can pass the socket limit
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

func serve(t *testing.T, upstream string) *http.Client {
	t.Helper()

	path := filepath.Join(shortDir(t), dockerreap.SocketFile)
	closer, err := dockerreap.Listen(t.Context(), path, upstream, labels("/home/n", "dsp_1"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = closer.Close() })

	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func call(t *testing.T, c *http.Client, method, path, body string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, "http://docker"+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	return resp.StatusCode
}

func TestTheProxyLabelsWhatTheWorkerCreates(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	c := serve(t, engine.Socket)

	require.Equal(t, http.StatusCreated, call(t, c, http.MethodPost, "/v1.47/containers/create?name=ch",
		`{"Image":"clickhouse","Labels":{"org.testcontainers.sessionId":"abc","hypomnema.dispatch":"dsp_forged"}}`))
	require.Equal(t, http.StatusCreated, call(t, c, http.MethodPost, "/networks/create", `{"Name":"n"}`))
	require.Equal(t, http.StatusCreated,
		call(t, c, http.MethodPost, "/v1.47/volumes/create", `{"Name":"v","Labels":null}`))

	creates := engine.Creates()
	require.Len(t, creates, 3)
	assert.Equal(t, "clickhouse", creates[0]["Image"], "the rest of the create passes as it came")
	assert.Equal(t, map[string]any{
		"org.testcontainers.sessionId": "abc", "hypomnema.dispatch": "dsp_1", "hypomnema.node": "/home/n",
	}, creates[0]["Labels"])

	for _, create := range creates[1:] {
		assert.Equal(t, map[string]any{"hypomnema.dispatch": "dsp_1", "hypomnema.node": "/home/n"}, create["Labels"])
	}

	reaper := dockerreap.Setup{Socket: engine.Socket, Node: "/home/n"}.Reaper(nil)
	done, err := reaper.Remove(t.Context(), "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, dockerreap.Usage{Containers: 1, Networks: 1, Volumes: 1}, done)
	assert.Empty(t, engine.Containers())
}

func TestRemovingItsOwnContainerTakesItsAnonymousVolumes(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	c := serve(t, engine.Socket)

	mine := engine.AddContainer(labels("/home/n", "dsp_1"), 0, 10)
	anon := engine.VolumesOf(mine)[0]
	owners := engine.AddContainer(nil, 0, 10)
	ownersVolume := engine.VolumesOf(owners)[0]

	require.Equal(t, http.StatusNoContent, call(t, c, http.MethodDelete, "/v1.47/containers/"+mine, ""))
	require.Equal(t, http.StatusNoContent, call(t, c, http.MethodDelete, "/containers/"+owners+"?force=1", ""))

	assert.False(t, engine.HasVolume(anon))
	assert.True(t, engine.HasVolume(ownersVolume), "a container the Dispatch did not make is removed as asked")
	assert.Equal(t, []string{mine + "?v=1", owners + "?force=1"}, engine.Deletes())
}

// The worker's attach sends its input, closes its write side when the input ends, and still reads what the command
// says after, as `echo x | docker run -i` does.
func TestAnAttachPassesBothWaysWithAHalfClose(t *testing.T) {
	t.Parallel()

	upstream := filepath.Join(shortDir(t), "up.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", upstream)
	require.NoError(t, err)

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec // test
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck // test

		_, _ = conn.Write([]byte("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
		in, _ := io.ReadAll(buf)
		_, _ = conn.Write([]byte("got " + string(in) + " path " + r.URL.Path))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	path := filepath.Join(shortDir(t), dockerreap.SocketFile)
	closer, err := dockerreap.Listen(t.Context(), path, upstream, labels("/home/n", "dsp_1"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = closer.Close() })

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck // test

	_, err = conn.Write([]byte("POST /v1.47/containers/abc/attach?stream=1&stdin=1 HTTP/1.1\r\nHost: docker\r\n" +
		"Connection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\nhello"))
	require.NoError(t, err)
	unix, ok := conn.(*net.UnixConn)
	require.True(t, ok)
	require.NoError(t, unix.CloseWrite())

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // test
	assert.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "got hello path /v1.47/containers/abc/attach", string(rest))
}

// A detached exec is an ordinary 200: the Engine keeps the connection, so the proxy must not take it over. When it
// did, a create that followed on the same pooled connection went to the Engine unlabelled (#2593).
func TestADetachedExecLeavesTheConnectionForALabelledCreate(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	path := filepath.Join(shortDir(t), dockerreap.SocketFile)
	closer, err := dockerreap.Listen(t.Context(), path, engine.Socket, labels("/home/n", "dsp_1"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = closer.Close() })

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck // test

	reader := bufio.NewReader(conn)
	send := func(path, body string, want int) {
		t.Helper()
		_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\n"+
			"Content-Length: %d\r\n\r\n%s", path, len(body), body)
		require.NoError(t, err)

		resp, err := http.ReadResponse(reader, nil)
		require.NoError(t, err)
		defer resp.Body.Close() //nolint:errcheck // test
		_, _ = io.Copy(io.Discard, resp.Body)
		require.Equal(t, want, resp.StatusCode)
	}

	send("/v1.47/exec/e1/start", `{"Detach":true}`, http.StatusOK)
	send("/v1.47/containers/create?name=second", `{"Image":"alpine"}`, http.StatusCreated)

	creates := engine.Creates()
	require.Len(t, creates, 1)
	assert.Equal(t, map[string]any{"hypomnema.dispatch": "dsp_1", "hypomnema.node": "/home/n"}, creates[0]["Labels"])
}

// An attached exec does take the connection over, and its stream passes through.
func TestAnAttachedExecIsSpliced(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	path := filepath.Join(shortDir(t), dockerreap.SocketFile)
	closer, err := dockerreap.Listen(t.Context(), path, engine.Socket, labels("/home/n", "dsp_1"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = closer.Close() })

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck // test

	body := `{"Detach":false}`
	_, err = fmt.Fprintf(conn, "POST /v1.47/exec/e1/start HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\n"+
		"Content-Length: %d\r\n\r\n%s", len(body), body)
	require.NoError(t, err)

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // test
	assert.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
}

func TestProbeFindsTheEngineDockerHostNames(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the node cleans Docker objects on Linux only")
	}

	engine := dockertest.Start(t)
	t.Setenv("DOCKER_HOST", dockerreap.DockerHost(engine.Socket))

	setup := dockerreap.Probe(t.Context(), "/home/n")
	if !assert.True(t, setup.On(), setup.Reason) {
		return
	}

	assert.Equal(t, engine.Socket, setup.Socket)
}

// Issue #2604: a `docker run -v name:/data` or a `--mount type=volume` of a volume not there yet has the Engine make
// it, without the Dispatch's labels; the proxy makes it with them first, so it ends with the Dispatch. A volume that
// was there, and a bind of a host path, stay as they were.
func TestANamedVolumeTheEngineWouldMakeEndsWithTheDispatch(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	engine.AddVolume("owners", map[string]string{"owner": "yes"}, 5)
	c := serve(t, engine.Socket)

	require.Equal(t, http.StatusCreated, call(t, c, http.MethodPost, "/v1.47/containers/create", `{"Image":"alpine",
		"HostConfig":{"Binds":["data:/data","owners:/owners:ro","/srv:/srv"],
		"Mounts":[{"Type":"volume","Source":"cache","Target":"/cache","VolumeOptions":{"Labels":{"app":"x"}}},
			{"Type":"volume","Target":"/anon"},{"Type":"bind","Source":"/etc","Target":"/etc"}]}}`))

	assert.Equal(t, labels("/home/n", "dsp_1"), engine.VolumeLabels("data"))
	assert.Equal(t, map[string]string{"app": "x", dockerreap.LabelDispatch: "dsp_1", dockerreap.LabelNode: "/home/n"},
		engine.VolumeLabels("cache"))

	reaper := dockerreap.Setup{Socket: engine.Socket, Node: "/home/n"}.Reaper(nil)
	done, err := reaper.Remove(t.Context(), "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, dockerreap.Usage{Containers: 1, Volumes: 2}, done)
	assert.False(t, engine.HasVolume("data"))
	assert.False(t, engine.HasVolume("cache"))
	assert.Equal(t, map[string]string{"owner": "yes"}, engine.VolumeLabels("owners"), "a volume that was there stays")
}
