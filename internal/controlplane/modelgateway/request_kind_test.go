package modelgateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario (issue #2661): a usage row tells an agent's turn from a side request, so that a check of the efforts
// workers were launched with counts their turns only: a client's request that offers its tools is a turn, one that
// offers none (a title, a compaction's summary) is a side request, on chat, Messages and Responses alike, and the control
// plane's own call is internal.
func TestAUsageRowTellsATurnFromASideRequest(t *testing.T) {
	t.Parallel()

	answering := func(t *testing.T) *httptest.Server {
		t.Helper()

		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w,
				`{"id":"1","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}))
		t.Cleanup(s.Close)

		return s
	}

	const tools = `"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}],`

	for _, tc := range []struct {
		name, path, body string
		want             modelgateway.RequestKind
	}{
		{"chat with tools", "/v1/chat/completions",
			`{"model":"gpt",` + tools + `"messages":[{"role":"user","content":"hi"}]}`, modelgateway.RequestTurn},
		{"chat without tools", "/v1/chat/completions",
			`{"model":"gpt","messages":[{"role":"user","content":"title this"}]}`, modelgateway.RequestSide},
		{"chat with an empty tools list", "/v1/chat/completions",
			`{"model":"gpt","tools":[],"messages":[{"role":"user","content":"hi"}]}`, modelgateway.RequestSide},
		{"messages with tools", "/v1/messages",
			`{"model":"gpt","max_tokens":100,"tools":[{"name":"read","input_schema":{"type":"object"}}],` +
				`"messages":[{"role":"user","content":"hi"}]}`, modelgateway.RequestTurn},
		{"messages without tools", "/v1/messages",
			`{"model":"gpt","max_tokens":100,"messages":[{"role":"user","content":"summarize"}]}`,
			modelgateway.RequestSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newChatGateway(t, modelgateway.Config{}, answering(t))

			status, _, body := g.send(t, tc.path, tc.body, "Authorization", "Bearer "+g.key)
			require.Equal(t, http.StatusOK, status, body)

			assert.Equal(t, tc.want, g.lastUsage(t).Kind)
		})
	}

	for _, tc := range []struct {
		name, extra string
		want        modelgateway.RequestKind
	}{
		{"responses with tools", `,"tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]`,
			modelgateway.RequestTurn},
		{"responses without tools", ``, modelgateway.RequestSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend, _ := codexBackend(t, stream(event(`{"type":"response.output_text.delta","delta":"hello"}`)))
			g := newCodexGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: &accounts{}})

			status, _, body := g.respond(t, g.key, `{"model":"sol","input":"hi"`+tc.extra+`}`)
			require.Equal(t, http.StatusOK, status, body)

			assert.Equal(t, tc.want, g.lastUsage(t).Kind)
		})
	}

	t.Run("the control plane's own call", func(t *testing.T) {
		t.Parallel()

		g := newChatGateway(t, modelgateway.Config{}, answering(t))

		keyID, err := g.svc.MeetingsKey(t.Context())
		require.NoError(t, err)

		_, err = g.server.Complete(t.Context(), keyID,
			[]byte(`{"model":"gpt",`+tools+`"messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)

		assert.Equal(t, modelgateway.RequestInternal, g.lastUsage(t).Kind)
	})
}
