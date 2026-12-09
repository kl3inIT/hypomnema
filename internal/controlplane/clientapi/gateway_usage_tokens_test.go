package clientapi

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #2518): the owner reads the tokens by billing class and the first-request sizes of a week.
//   - A fresh implementer Dispatch on claude sends a 44-token side call, then its first real request (30,000 prompt
//     tokens: 10,000 read from the cache, 19,000 written, 4,000 of them for an hour), then a second.
//   - A fresh reviewer Dispatch on codex sends its first request with no cache read, then one that reads 21,000.
//   - A native agy implementer Dispatch has only a turn its node reported: it counts in the classes, as reported,
//     and has no first request.
//   - A handoff Dispatch of the implementer on claude counts in the classes, not as a first request.
//   - A Bot's chat created this week sends two requests; an owner key's request counts nowhere.
func TestGatewayTokenAccountingEndpoint(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	clock := staticClock(now)

	w := newWorldAt(t, clock)
	gw := gatewayOnWorld(t, w, clock)
	w.srv.WithGatewayUsage(gw)

	created := now.Add(-2 * 24 * time.Hour).UnixMilli()
	w.exec(`INSERT INTO bots (id, name, created_at, updated_at) VALUES ('bot_ops', 'Ops', 1000, 1000)`)
	w.exec(fmt.Sprintf(`INSERT INTO chats (id, title, bot_id, created_at, updated_at)
		VALUES ('cht_new', 'New chat', 'bot_ops', %d, %d)`, created, created))
	w.exec(`INSERT INTO runs (id, objective, status, created_by, repo, created_at, updated_at)
		VALUES ('run_a', 'Work', 'open', 'owner', 'acme/widgets', 1000, 1000)`)
	w.exec(`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at) VALUES
		('tsk_i', 'run_a', 1, 'implementer', 'Build it', 'running', 1000, 1000),
		('tsk_r', 'run_a', 2, 'reviewer', 'Review it', 'running', 1000, 1000),
		('tsk_g', 'run_a', 3, 'implementer', 'Build more', 'running', 1000, 1000)`)
	w.exec(`INSERT INTO conversations
		(id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at) VALUES
		('cnv_i', 'tsk_i', 'nod_1', '/wt/i', 'claude', 'claude', 'open', 1000, 1000),
		('cnv_r', 'tsk_r', 'nod_1', '/wt/r', 'codex', 'codex', 'open', 1000, 1000),
		('cnv_g', 'tsk_g', 'nod_1', '/wt/g', 'agy', 'agy', 'open', 1000, 1000)`)
	w.exec(fmt.Sprintf(`INSERT INTO dispatches
		(id, task_id, conversation_id, node_id, status, model, handoff, created_at, updated_at) VALUES
		('dsp_i', 'tsk_i', 'cnv_i', 'nod_1', 'running', 'claude-subscription/claude-opus-5-5', 0, %[1]d, %[1]d),
		('dsp_h', 'tsk_i', 'cnv_i', 'nod_1', 'succeeded', 'claude-subscription/claude-opus-5-5', 1, %[1]d, %[1]d),
		('dsp_r', 'tsk_r', 'cnv_r', 'nod_1', 'running', 'codex-subscription/gpt-6.2-sol', 0, %[1]d, %[1]d),
		('dsp_g', 'tsk_g', 'cnv_g', 'nod_1', 'running', 'antigravity-subscription/gemini-4-neon', 0, %[1]d, %[1]d)`,
		created))
	w.exec(`INSERT INTO gateway_keys (id, name, key_hash, models, dispatch_id, chat_id, bot_id, created_at) VALUES
		('gwk_i', 'dispatch-iiiiiiiiiiiiiiiiiiiiiiiiii', 'h_i', '["*"]', 'dsp_i', NULL, NULL, 1000),
		('gwk_h', 'dispatch-hhhhhhhhhhhhhhhhhhhhhhhhhh', 'h_h', '["*"]', 'dsp_h', NULL, NULL, 1000),
		('gwk_r', 'dispatch-rrrrrrrrrrrrrrrrrrrrrrrrrr', 'h_r', '["*"]', 'dsp_r', NULL, NULL, 1000),
		('gwk_g', 'dispatch-gggggggggggggggggggggggggg', 'h_g', '["*"]', 'dsp_g', NULL, NULL, 1000),
		('gwk_c', 'chat-cccccccccccccccccccccccccc', 'h_c', '["*"]', NULL, 'cht_new', 'bot_ops', 1000),
		('gwk_o', 'owner-cli', 'h_o', '["*"]', NULL, NULL, NULL, 1000)`)

	at := func(minutes int) int64 { return now.Add(time.Duration(minutes-24*60) * time.Minute).UnixMilli() }
	w.exec(fmt.Sprintf(`INSERT INTO gateway_usage (
		id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		prompt_tokens, completion_tokens, cached_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens,
		estimated, duration_ms, cost_micros, source, created_at
	) VALUES
		('u1', 'gwk_i', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 44, 5, 0, 0, 0, 0, 0, 1000, 1, 'gateway', %d),
		('u2', 'gwk_i', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 30000, 500, 10000, 19000, 4000, 100, 0, 9000, 300, 'gateway', %d),
		('u3', 'gwk_i', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 32000, 800, 31000, 500, 0, 0, 0, 9000, 100, 'gateway', %d),
		('u4', 'gwk_h', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 40000, 200, 30000, 0, 0, 0, 0, 9000, 50, 'gateway', %d),
		('u5', 'gwk_r', 'codex-subscription/gpt-6.2-sol', 'codex-subscription', 'gpt-6.2-sol',
			1, 1, 'ok', 200, 22000, 400, 0, 0, 0, 50, 0, 9000, 200, 'gateway', %d),
		('u6', 'gwk_r', 'codex-subscription/gpt-6.2-sol', 'codex-subscription', 'gpt-6.2-sol',
			1, 1, 'ok', 200, 23000, 300, 21000, 0, 0, 0, 0, 9000, NULL, 'gateway', %d),
		('u7', 'gwk_g', 'antigravity-subscription/gemini-4-neon', 'antigravity-subscription', 'gemini-4-neon',
			0, 1, 'ok', 0, 4000, 800, 2000, 0, 0, 0, 0, 60000, 90, 'worker', %d),
		('u8', 'gwk_c', 'claude-subscription/claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'ok', 200, 15000, 100, 5000, 9000, 0, 0, 0, 4000, 70, 'gateway', %d),
		('u9', 'gwk_c', 'claude-subscription/claude-sonnet-5-5', 'claude-subscription', 'claude-sonnet-5-5',
			1, 1, 'ok', 200, 16000, 200, 14000, 0, 0, 0, 0, 4000, 30, 'gateway', %d),
		('u10', 'gwk_o', 'claude-subscription/claude-opus-5-5', 'claude-subscription', 'claude-opus-5-5',
			1, 1, 'ok', 200, 9999, 99, 0, 0, 0, 0, 0, 1000, 10, 'gateway', %d)`,
		at(1), at(30), at(60), at(90), at(10), at(40), at(20), at(5), at(15), at(50)))

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	res, err := owner.GetGatewayTokenAccountingWithResponse(t.Context(), &openapi.GetGatewayTokenAccountingParams{
		Period: openapi.GetGatewayTokenAccountingParamsPeriodN7d,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode(), string(res.Body))
	got := *res.JSON200

	assert.Equal(t, []openapi.GatewayRoleTokens{
		{
			Role: "implementer", Runtime: "agy", Model: "antigravity-subscription/gemini-4-neon",
			Requests: 1, Reported: 1, Input: 2000, CacheRead: 2000, Output: 800, CostMicros: 90,
		},
		{
			Role: "implementer", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
			Requests: 4, Input: 44 + 1000 + 500 + 10000, CacheWrite5m: 15000 + 500, CacheWrite1h: 4000,
			CacheRead: 10000 + 31000 + 30000, Output: 5 + 500 + 800 + 200, Reasoning: 100, CostMicros: 451,
		},
		{
			Role: "reviewer", Runtime: "codex", Model: "codex-subscription/gpt-6.2-sol",
			Requests: 2, Input: 22000 + 2000, CacheRead: 21000, Output: 700, Reasoning: 50, CostMicros: 200,
			Unpriced: 1,
		},
	}, got.Roles)

	assert.Equal(t, []openapi.GatewayBotTokens{{
		BotId: "bot_ops", Bot: "Ops", Model: "claude-subscription/claude-sonnet-5-5",
		Requests: 2, Input: 1000 + 2000, CacheWrite5m: 9000, CacheRead: 19000, Output: 300, CostMicros: 100,
	}}, got.Bots)

	str := func(s string) *string { return &s }
	assert.Equal(t, []openapi.GatewayFirstRequests{
		{Role: str("implementer"), Runtime: str("agy"), Model: "antigravity-subscription/gemini-4-neon", Unmeasured: 1},
		{
			Role: str("implementer"), Runtime: str("claude"), Model: "claude-subscription/claude-opus-5-5",
			Measured: 1, Median: 30000, P25: 30000, P75: 30000, MedianCacheRead: 10000, MedianCacheWrite: 19000,
		},
		{
			Role: str("reviewer"), Runtime: str("codex"), Model: "codex-subscription/gpt-6.2-sol",
			Measured: 1, Median: 22000, P25: 22000, P75: 22000,
		},
	}, got.FirstRequestsWorkers)

	assert.Equal(t, []openapi.GatewayFirstRequests{{
		BotId: str("bot_ops"), Bot: str("Ops"), Model: "claude-subscription/claude-sonnet-5-5",
		Measured: 1, Median: 15000, P25: 15000, P75: 15000, MedianCacheRead: 5000, MedianCacheWrite: 9000,
	}}, got.FirstRequestsBots)

	denied, err := pi.GetGatewayTokenAccountingWithResponse(t.Context(), &openapi.GetGatewayTokenAccountingParams{
		Period: openapi.GetGatewayTokenAccountingParamsPeriodN7d,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode())
}
