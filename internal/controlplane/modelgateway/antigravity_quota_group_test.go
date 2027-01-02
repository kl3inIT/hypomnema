package modelgateway_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newQuotaGroupAntigravityGateway sets up an Antigravity gateway with models
// spanning gemini and 3p (Claude & GPT) quota groups.
func newQuotaGroupAntigravityGateway(
	t *testing.T, backend *http.HandlerFunc, subs *googleAccount,
) (chatGateway, *seen) {
	t.Helper()

	srv, got := cloudCode(t, *backend)
	g := newAntigravityGateway(t, srv, subs)

	for _, spec := range []string{
		"name: sonnet\ntargets: [{provider: antigravity-subscription, model: claude-sonnet-5-5-high}]\n",
		"name: opus\ntargets: [{provider: antigravity-subscription, model: claude-opus-5-5-high}]\n",
		"name: gpt\ntargets: [{provider: antigravity-subscription, model: gpt-oss-120b-medium}]\n",
	} {
		_, err := g.svc.ApplyModel(t.Context(), spec)
		require.NoError(t, err)
	}

	return g, got
}

// Scenario (From: Orca f696224dc28, agy-quota-group.ts:16-118):
// Exhausting a 3p (Claude/GPT) model cools all 3p models (Claude Sonnet, Claude
// Opus, GPT) on that account without cooling Gemini models on the same account.
func TestAntigravity3PExhaustionCoolsAll3PWithoutCoolingGemini(t *testing.T) {
	t.Parallel()

	exhausted := plain(http.StatusTooManyRequests, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED",
	  "message":"You have exhausted your capacity on this model.","details":[
	  {"reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetDelay":"2h0m0s"}}]}}`)

	var got *seen
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, body := got.last(t); containsModel(body, "gemini-3.8-flash-high") ||
			containsModel(body, "gemini-3.1-pro-high") {
			stream(geminiEvents...)(w, r)

			return
		}

		exhausted(w, r)
	})

	g, requests := newQuotaGroupAntigravityGateway(t, &handler, &googleAccount{})
	got = requests

	// Exhaust claude-sonnet-5-5-high (3p).
	status, headers, body := g.call(t, g.key, `{"model":"sonnet","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")
	assert.Equal(t, "7200", headers.Get("Retry-After"))
	assert.Equal(t, 1, got.calls())

	// Sibling 3p models (claude-opus-5-5-high and gpt-oss-120b-medium) are cooled
	// immediately without sending any upstream request.
	for _, model := range []string{"opus", "gpt"} {
		status, headers, _ = g.call(t, g.key, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		assert.Equal(t, http.StatusTooManyRequests, status, "3p sibling %s should be cooled", model)
		assert.NotEmpty(t, headers.Get("Retry-After"))
		assert.Equal(t, 1, got.calls(), "3p sibling %s must not hit upstream", model)
	}

	// Gemini models on the same account are NOT cooled.
	for _, model := range []string{"flash", "pro"} {
		status, _, body = g.call(t, g.key, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		assert.Equal(t, http.StatusOK, status, "gemini model %s should still succeed: %s", model, body)
	}
	assert.Equal(t, 3, got.calls(), "only the two gemini calls hit upstream after 3p exhaustion")
}

// Scenario (From: Orca f696224dc28, agy-quota-group.ts:16-28):
// Soft-quota reserve (nearQuota) checks only the matching quota group: acc_1
// being near quota on 3p (claude-sonnet-5-5-high at 5%) moves acc_1 last for
// other 3p models (claude-opus-5-5-high) while keeping acc_1 preferred for
// gemini models.
func TestAntigravitySoftQuotaReserveIsScopedByQuotaGroup(t *testing.T) {
	t.Parallel()

	handler := stream(geminiEvents...)
	subs := &googleAccount{accounts: accounts{
		ids: []string{"acc_1", "acc_2"},
		quota: map[string]map[string]float64{
			"acc_1": {
				"claude-sonnet-5-5-high": 0.05,
				"gemini-3.8-flash-high":  0.90,
			},
			"acc_2": {
				"claude-sonnet-5-5-high": 0.80,
				"gemini-3.8-flash-high":  0.80,
			},
		},
	}}

	g, got := newQuotaGroupAntigravityGateway(t, &handler, subs)

	// Trigger quota read on acc_1.
	status, _, body := g.call(t, g.key, `{"model":"sonnet","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool { return subs.asked("acc_1") == 1 }, 5*time.Second, 10*time.Millisecond)

	// Wait until reading is stored: sibling 3p model (opus, absent from quota map)
	// sees acc_1's 3p group is near quota and routes to acc_2.
	require.Eventually(t, func() bool {
		g.call(t, g.key, `{"model":"opus","messages":[{"role":"user","content":"hi"}]}`)
		h, _ := got.last(t)

		return h.Get("Authorization") == "Bearer acc_2-access-0"
	}, 5*time.Second, 20*time.Millisecond)

	// Gemini model (pro, absent from quota map) sees acc_1's gemini group has 90%
	// remaining and still routes to acc_1!
	status, _, body = g.call(t, g.key, `{"model":"pro","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)
	h, _ := got.last(t)
	assert.Equal(t, "Bearer access-0", h.Get("Authorization"), "gemini group must not be put in reserve by 3p quota")
}
