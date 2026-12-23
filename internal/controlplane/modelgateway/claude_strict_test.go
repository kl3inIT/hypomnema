package modelgateway_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const strictSchemaRefusal = `{"type":"error","error":{"type":"invalid_request_error","message":` +
	`"tools.0.input_schema: property 'x-order' at '#' is not supported, because it is not a JSON Schema keyword."}}`

// Scenario: a client's strict tool has a schema Claude 5.6 refuses. The gateway asks once more with no strict tool,
// on the chat route and on the Messages route; any other 400, and a second refusal, reach the client (issue #2903,
// pi strict-tool-rejections.ts).
func TestARefusedStrictSchemaIsAskedAgainNotStrict(t *testing.T) {
	t.Parallel()

	const tool = `"tools":[{"name":"read","strict":true,"input_schema":{"type":"object","x-order":1}}]`

	for _, route := range []struct{ name, path, body string }{
		{"chat", "/v1/chat/completions", `{"model":"sol","stream":true,"messages":[{"role":"user","content":"hi"}],` +
			tool + `}`},
		{"messages", "/v1/messages", `{"model":"sol","stream":true,"max_tokens":64,` +
			`"messages":[{"role":"user","content":"hi"}],` + tool + `}`},
	} {
		for _, tc := range []struct {
			name, refusal string
			refusals      int32
			status        int
			asked         int32
		}{
			{"once", strictSchemaRefusal, 1, http.StatusOK, 2},
			{"twice", strictSchemaRefusal, 2, http.StatusBadRequest, 2},
			{"another 400", strings.Replace(strictSchemaRefusal, "JSON Schema keyword", "model", 1), 1,
				http.StatusBadRequest, 1},
		} {
			t.Run(route.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				var asked atomic.Int32

				answer := stream(claudeHello...)
				backend, got := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
					if asked.Add(1) <= tc.refusals {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, tc.refusal)

						return
					}

					answer(w, r)
				})
				g := newClaudeGateway(t, backend, &accounts{})

				status, _, body := g.post(t, route.path, g.key, route.body)
				require.Equal(t, tc.status, status, body)
				require.Equal(t, tc.asked, asked.Load())

				_, sent := got.last(t)
				assert.Equal(t, tc.asked == 1, strings.Contains(sent, `"strict":true`), sent)
				assert.Contains(t, sent, `"x-order":1`)
			})
		}
	}
}
