package e2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	noderunner "github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2557): a Task routed to agy, which signs in to Google itself, still gets its Dispatch's gateway
// key. The node puts it in the worker's environment as HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY, the names a
// live eval reads, and with them the worker lists the gateway's models.
func TestAnAgyWorkerReachesTheGatewayWithItsDispatchKey(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(upstream.Close)

	w := newWorldWithGateway(t, upstream.URL)
	w.runtimes = []nodeproto.RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.23"}}

	_, err := w.svc.Profiles().ApplyProvider(t.Context(), "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)
	_, _, err = w.svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
	require.NoError(t, err)

	account, err := w.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
		Runtime: "antigravity", ExternalID: "g-1", Email: "me@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)

	runner := &gatewayRunner{
		fakeRunner: newFakeRunner(), started: make(chan statedb.Dispatch, 1), running: make(chan struct{}),
	}
	w.startNode(runner, w.token)
	w.task()

	ctx, cancel := context.WithTimeout(t.Context(), 3*wait)
	defer cancel()

	started := receive(t, ctx, runner.started)
	require.Equal(t, "agy", started.Offer.Runtime)
	require.Equal(t, account.ID, started.Offer.AccountRef, "the worker runs under the Antigravity account")
	require.NotEmpty(t, started.Offer.ModelKey, "the offer carries the Dispatch's gateway key")

	env := map[string]string{}
	for _, kv := range noderunner.GatewayEnv(w.url, started.Offer.ModelKey) {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env["HYPOMNEMA_GATEWAY_URL"]+"/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+env["HYPOMNEMA_GATEWAY_KEY"])

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), workerModel)
}
