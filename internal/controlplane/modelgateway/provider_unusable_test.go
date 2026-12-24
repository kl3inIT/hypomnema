package modelgateway_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// The answers production got (issue #2895), sanitized: Anthropic's 429 for a model the plan does not cover without
// usage credits (its details as sub2api ratelimit_service.go persistAnthropicFableCreditsRequired reads them), a
// disabled organization said with a 400, and OpenCode Go's refusal of a model hosted outside the allowed regions.
const (
	claudeCreditsWords = `{"type":"error","error":{"type":"rate_limit_error",` +
		`"message":"Usage credits are required for this model."},"request_id":"req_fake"}`
	claudeCreditsCode = `{"type":"error","error":{"type":"rate_limit_error","message":"Rate limited",` +
		`"details":{"error_code":"credits_required"}},"request_id":"req_fake"}`
	claudeOrgDisabled400 = `{"type":"error","error":{"type":"invalid_request_error",` +
		`"message":"This organization has been disabled."},"request_id":"req_fake"}`
	goRegionRefused = `{"type":"error","error":{"type":"invalid_request_error","message":"This OpenCode Go model is ` +
		`hosted outside Europe and the United States. An owner or admin can turn on \"Allow models hosted in China\" ` +
		`at https://opencode.ai/console/org/settings/privacy#regions to use it."}}`
)

// claudeCreditsBackend refuses claude-sonnet-5-5 with refusal and serves every other model.
func claudeCreditsBackend(refusal string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("X-Test-Model"), "claude-sonnet") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, refusal)

			return
		}

		stream(claudeHello...)(w, r)
	}
}

// byBodyModel reads the model of a request before the backend's recorder drains it.
func byBodyModel(handle http.HandlerFunc, got **seen) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal([]byte((*got).lastBody()), &body)
		r.Header.Set("X-Test-Model", body.Model)
		handle(w, r)
	}
}

// Scenario (issue #2895): Anthropic asks usage credits for one model. That model alone rests on the account, for
// billing and long enough not to be asked again at once; the account keeps serving its other models, and the gateway
// writes the model's wait, which is what moves a Task to the next entry of its chain.
func TestAClaudeModelThatNeedsCreditsRestsAloneOnTheAccount(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]string{"by its words": claudeCreditsWords, "by its code": claudeCreditsCode} {
		for _, route := range []string{"/v1/chat/completions", "/v1/messages"} {
			t.Run(name+" on "+route, func(t *testing.T) {
				t.Parallel()

				var got *seen
				backend, seenBy := claudeBackend(t, byBodyModel(claudeCreditsBackend(refusal), &got))
				got = seenBy
				acc := &accounts{}
				g := newClaudeGateway(t, backend, acc)
				_, err := g.svc.ApplyModel(t.Context(),
					"name: luna\ntargets:\n  - {provider: claude-subscription, model: claude-opus-5-5}\n")
				require.NoError(t, err)
				_, key, err := g.svc.AddKey(t.Context(), "worker", []string{"sol", "luna"}, nil)
				require.NoError(t, err)

				ask := func(model string) (int, http.Header, string) {
					return g.send(t, route, fmt.Sprintf(
						`{"model":%q,"max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, model),
						"Authorization", "Bearer "+key)
				}

				status, headers, body := ask("sol")
				require.Equal(t, http.StatusTooManyRequests, status, body)
				assert.Contains(t, body, `"cooling_code":"billing"`)
				wait, err := strconv.Atoi(headers.Get("Retry-After"))
				require.NoError(t, err)
				assert.Greater(t, wait, 3500, "nothing changes until the owner adds credit")
				assert.True(t, acc.cooledUntil().IsZero(), "the account itself does not rest")

				status, _, body = ask("sol")
				require.Equal(t, http.StatusTooManyRequests, status, body)
				assert.Equal(t, 1, got.calls(), "the resting model is not asked again")

				status, _, body = ask("luna")
				assert.Equal(t, http.StatusOK, status, body)

				var waits int
				require.NoError(t, g.db.QueryRowContext(t.Context(),
					`SELECT count(*) FROM gateway_model_cooling WHERE route = ? AND model = 'sol'`, route).Scan(&waits))
				assert.Equal(t, 1, waits, "placement reads the model's wait")
			})
		}
	}
}

// Scenario (issue #2895): one account needs credits for the model, the other one serves it.
func TestAModelThatNeedsCreditsOnOneAccountIsServedByTheNext(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, claudeAnswers(
		claudeAnswer{http.StatusTooManyRequests, claudeCreditsWords}, claudeAnswer{http.StatusOK, ""}))
	g := newClaudeGateway(t, backend, &accounts{ids: []string{"acc_1", "acc_2"}})

	for range 2 {
		status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
		require.Equal(t, http.StatusOK, status, body)
	}

	assert.Equal(t, 3, got.calls(), "the first account is asked for the model once")
}

// Scenario (issue #2895): Anthropic says the organization is disabled with a 400. The account is taken out of use, as
// for its 403, and the request goes on to the next account instead of ending the worker.
func TestADisabledOrganizationSaidWithA400MovesToTheNextAccount(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"/v1/chat/completions", "/v1/messages"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			backend, got := claudeBackend(t, claudeAnswers(
				claudeAnswer{http.StatusBadRequest, claudeOrgDisabled400}, claudeAnswer{http.StatusOK, ""}))
			acc := &accounts{ids: []string{"acc_1", "acc_2"}}
			g := newClaudeGateway(t, backend, acc)

			status, _, body := g.send(t, route,
				`{"model":"sol","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
				"Authorization", "Bearer "+g.key)
			assert.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, 2, got.calls())

			refused, _ := acc.accountsRefused()
			assert.Equal(t, []string{"acc_1"}, refused)
		})
	}
}

// Scenario (issue #2895): OpenCode Go refuses a model for its region with a 400. That model of the key rests until an
// owner may have changed the setting, the wait is written for placement, and the key serves its other models.
func TestAGoModelRefusedForItsRegionRestsAlone(t *testing.T) {
	t.Parallel()

	var backend *goBackend
	backend = newGoBackend(t, goByModel(&backend, map[string]http.HandlerFunc{
		"glm-5.3": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, goRegionRefused)
		},
	}))
	acc := &accounts{}
	g := newGoGatewayPriced(t, backend, acc, goPricing)

	for range 2 {
		status, headers, body := g.call(t, g.key, fmt.Sprintf(askGo, "glm-5.3"))
		require.Equal(t, http.StatusTooManyRequests, status, body)
		assert.Contains(t, body, `"cooling_code":"`+string(modelgateway.CoolingAuth)+`"`)
		assert.NotEmpty(t, headers.Get("Retry-After"))
	}

	assert.Equal(t, 1, backend.got.calls(), "the resting model is not asked again")
	assert.True(t, acc.cooledUntil().IsZero(), "the key itself does not rest")
	assert.NotZero(t, g.modelCooling(t, "opencode-go/glm-5.3"))

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "kimi-k3"))
	assert.Equal(t, http.StatusOK, status, body)
}

// Scenario (issue #2924, item 4): the refusal for want of credits carries the account's limit headers, which are noted
// as any refusal's are; the model still rests for the credits, not until a window's reset.
func TestACreditsRefusalsHeadersAreNoted(t *testing.T) {
	t.Parallel()

	backend, _ := claudeBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.42")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, claudeCreditsWords)
	})
	acc := &accounts{}
	g := newClaudeGateway(t, backend, acc)

	status, headers, body := g.call(t, g.key, askClaude+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, `"cooling_code":"billing"`)
	wait, err := strconv.Atoi(headers.Get("Retry-After"))
	require.NoError(t, err)
	assert.Greater(t, wait, 3500)
	assert.Equal(t, "claude 0.42", acc.answerNoted("acc_1"))
	left, known := acc.quotaNoted("acc_1")
	require.True(t, known)
	assert.InDelta(t, 0.58, left, 0.001)
}
