package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2666, second case, replayed through the scheduler): Codex tasks waited two hours behind "no account
// free for codex-subscription/gpt-5.6-sol until 16:59:41Z" while an active Codex account did not rest. One account
// rests on its 5-hour window; the other's token is due and its refresh fails this once, so a request through the
// gateway is refused. The scheduler keeps a stored wait until it ends (#1424), so the gateway must not store one:
// a Codex Task made after that refusal is placed at once.
func TestATaskIsPlacedAfterARefusalThatPassedOverAnAccountThatDoesNotRest(t *testing.T) {
	t.Parallel()
	w := newCodexWaitWorld(t, "resting", "free")
	ctx := t.Context()
	resets := w.clock.Now().Add(2 * time.Hour).Truncate(time.Second)
	require.NoError(t, w.orch.CoolAccount(ctx, "codex", w.ids["resting"], resets, "usage_limit",
		"The 5-hour usage window is used up."))
	w.exec(`UPDATE secret_versions SET access_token_expires_at = ?
		WHERE secret_id = (SELECT id FROM secrets WHERE name = 'free')`, w.clock.Now().Add(time.Second).UnixMilli())
	w.vendor.err = errors.New("the token endpoint answered 503")

	rec, bearers := w.ask()
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	require.Empty(t, bearers)

	_, err := w.orch.Profiles().AddProviderModels(ctx, "codex-subscription", []string{codexRefusalModel})
	require.NoError(t, err)
	_, _, err = w.orch.Profiles().ApplyProfile(ctx, "",
		"name: codex-worker\ndescription: d\nruntime: codex\nmodel: {provider: codex-subscription, name: "+
			codexRefusalModel+"}\n")
	require.NoError(t, err)
	connectCodexNode(t, w.orch)
	run, err := w.orch.CreateRun(ctx, orchestration.NewRun{Objective: "o", CreatedBy: "owner"})
	require.NoError(t, err)
	tasks, err := w.orch.CreateTasks(ctx, run.ID, []orchestration.NewTask{
		{Ref: "c", Profile: "codex-worker", Spec: "through the gateway"},
	})
	require.NoError(t, err)

	sch, err := w.orch.Schedule(ctx)
	require.NoError(t, err)
	task, err := w.orch.GetTask(ctx, tasks[0].ID)
	require.NoError(t, err)
	assert.Len(t, sch.Created, 1, "an account that does not rest may serve the model: wait %q, stored waits %v",
		task.WaitingReason, w.waits())
}

// connectCodexNode adds a node with the Codex CLI and connects it, so the scheduler may place a Codex Task on it.
func connectCodexNode(t *testing.T, svc *orchestration.Service) {
	t.Helper()
	ctx := t.Context()
	mux := http.NewServeMux()
	nodeapi.New(svc, slog.New(slog.DiscardHandler)).Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, token, err := svc.AddNode(ctx, "node_a", 4)
	require.NoError(t, err)
	hello, err := json.Marshal(nodeproto.HelloRequest{
		InstanceID: "inst_1", DaemonVersion: "test", WorktreeRoot: "/srv/wt",
		Runtimes: []nodeproto.RuntimeInfo{{Runtime: "codex", Path: "/usr/local/bin/codex", Version: "0.159.0"}},
	})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+nodeproto.PathHello, bytes.NewReader(hello))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	//nolint:bodyclose // the library closes the body of a successful upgrade
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+nodeproto.PathSocket,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })
}
