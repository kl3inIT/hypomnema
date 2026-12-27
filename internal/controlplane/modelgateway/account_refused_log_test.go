package modelgateway_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// loggedCodexGateway is a gateway over the accounts acc_1 and acc_2 whose log is read by refusals: the
// modelgateway.account_refused lines.
func loggedCodexGateway(t *testing.T, handle http.HandlerFunc) (
	g chatGateway, got *seen, logs *bytes.Buffer, refusals func() []map[string]any,
) {
	t.Helper()

	backend, got := codexBackend(t, handle)
	subs := &accounts{ids: []string{"acc_1", "acc_2"}}
	g = newCodexGateway(t, backend, subs)
	logs = &bytes.Buffer{}

	g.mux = http.NewServeMux()
	g.server = modelgateway.NewServer(g.svc, platform.NewLogger(logs, platform.LogConfig{}, "test"),
		modelgateway.Config{Subscriptions: subs, CodexBaseURL: backend.URL})
	g.server.Register(g.mux)

	return g, got, logs, func() []map[string]any {
		var out []map[string]any

		for line := range bytes.Lines(logs.Bytes()) {
			var e map[string]any
			if json.Unmarshal(line, &e) == nil && e["event"] == "modelgateway.account_refused" {
				out = append(out, e)
			}
		}

		return out
	}
}

// Scenario (review of PR #3019): the provider's refusal names a cooling_code of its own making. The log says a code
// of the gateway's, never the provider's text.
func TestARefusalsLogNamesNoCodeOfTheProviders(t *testing.T) {
	t.Parallel()

	g, _, logs, refusals := loggedCodexGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" {
			plain(http.StatusTooManyRequests,
				`{"error":{"type":"rate_limit_error","message":"slow down","cooling_code":"made-up-marker"}}`)(w, r)

			return
		}

		stream(helloEvents...)(w, r)
	})

	status, _, body := g.respond(t, g.key, `{"model":"sol","input":"hi"}`)
	require.Equal(t, http.StatusOK, status, body)

	refused := refusals()
	require.Len(t, refused, 1)
	assert.Equal(t, "acc_1", refused[0]["account_id"])
	assert.Equal(t, "unknown", refused[0]["code"])
	assert.NotContains(t, logs.String(), "made-up-marker")
}

// Scenario (review of PR #3019): a model rests on the first account after an overload. The next request is not sent
// there, so no refusal is logged for it.
func TestAModelThatRestsLogsNoRefusal(t *testing.T) {
	t.Parallel()

	g, got, _, refusals := loggedCodexGateway(t, overloadedFor("access-0"))

	for range 2 {
		status, _, body := g.respond(t, g.key, `{"model":"sol","input":"hi"}`)
		require.Equal(t, http.StatusOK, status, body)
	}

	require.Equal(t, 3, got.calls(), "the resting account is not asked")

	refused := refusals()
	require.Len(t, refused, 1, "one refusal for the one the provider made")
	assert.Equal(t, "overloaded", refused[0]["code"])
}
