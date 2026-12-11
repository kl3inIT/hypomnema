package modelgateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func newClockedClaudeGateway(
	t *testing.T, clock platform.Clock, backend *httptest.Server, subs modelgateway.Subscriptions,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).WithKeyVault(testKeyVault(t, db))

	_, err = svc.ApplyModel(t.Context(),
		"name: sol\ntargets:\n  - {provider: claude-subscription, model: claude-sonnet-5-5}\n")
	require.NoError(t, err)

	_, key, err := svc.AddKey(t.Context(), "pi", []string{"sol"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	logger := platform.NewLogger(t.Output(), platform.LogConfig{}, "test")
	server := modelgateway.NewServer(svc, logger, modelgateway.Config{
		Subscriptions: subs, ClaudeBaseURL: backend.URL,
	})
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

// Scenario: a Bot runs a Claude chat tool loop on the same key and account. Normal turns that share a prefix (even
// when cache_control moves to the new last message) record no divergence; editing an earlier tool result at index 3
// records 3; editing the system message at index 0 records 0; an idle gap of an hour, a different account, or a
// different key starts fresh and records no divergence (#2549).
func TestClaudeChatPrefixDivergence(t *testing.T) {
	t.Parallel()

	clock := newTestClock()
	acc := &accounts{ids: []string{"acc_1"}}
	backend, _ := claudeBackend(t, stream(claudeHello...))
	g := newClockedClaudeGateway(t, clock, backend, acc)

	_, otherKey, err := g.svc.AddKey(t.Context(), "pi-other", []string{"sol"}, nil)
	require.NoError(t, err)

	toolCall := func(id, args string) string {
		return fmt.Sprintf(
			`{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":"read","arguments":%q}}]}`,
			id, args,
		)
	}
	sys := `{"role":"system","content":"You are a Bot."}`
	sysEdited := `{"role":"system","content":"You are a Bot. (edited)"}`
	user0 := `{"role":"user","content":"check status"}`
	asst0 := toolCall("call_1", `{"path":"a"}`)
	tool0Cached := `{"role":"tool","tool_call_id":"call_1","content":"ok-1","cache_control":{"type":"ephemeral"}}`
	tool0 := `{"role":"tool","tool_call_id":"call_1","content":"ok-1"}`
	tool0Edited := `{"role":"tool","tool_call_id":"call_1","content":"ok-1-edited"}`
	asst1 := toolCall("call_2", `{"path":"b"}`)
	tool1Cached := `{"role":"tool","tool_call_id":"call_2","content":"ok-2","cache_control":{"type":"ephemeral"}}`
	tool1 := `{"role":"tool","tool_call_id":"call_2","content":"ok-2"}`
	asst2 := toolCall("call_3", `{"path":"c"}`)
	tool2 := `{"role":"tool","tool_call_id":"call_3","content":"ok-3"}`

	reqBody := func(msgs ...string) string {
		out := `{"model":"sol","stream":true,"messages":[`
		for i, m := range msgs {
			if i > 0 {
				out += ","
			}
			out += m
		}
		return out + `]}`
	}

	// Turn 1: first request on (g.key, acc_1) -> no divergence, 4 messages.
	status, _, body := g.call(t, g.key, reqBody(sys, user0, asst0, tool0Cached))
	require.Equal(t, http.StatusOK, status, body)
	u := g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt, "first request has no prior prefix")
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 4, *u.PromptMessages)

	// Turn 2: identical prefix (even though cache_control moved from index 3 to index 5) -> no divergence, 6 messages.
	clock.Advance(10 * time.Second)
	status, _, body = g.call(t, g.key, reqBody(sys, user0, asst0, tool0, asst1, tool1Cached))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt, "identical prefix with moved cache_control records no divergence")
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 6, *u.PromptMessages)

	// Turn 3: earlier tool result at index 3 edited -> diverges at 3, 8 messages.
	clock.Advance(10 * time.Second)
	status, _, body = g.call(t, g.key, reqBody(sys, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	require.NotNil(t, u.PrefixDivergedAt, "edited earlier tool result must record divergence index")
	assert.EqualValues(t, 3, *u.PrefixDivergedAt)
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 8, *u.PromptMessages)

	// Turn 4: system message at index 0 edited -> diverges at 0, 8 messages.
	clock.Advance(10 * time.Second)
	status, _, body = g.call(t, g.key, reqBody(sysEdited, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	require.NotNil(t, u.PrefixDivergedAt)
	assert.EqualValues(t, 0, *u.PrefixDivergedAt)
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 8, *u.PromptMessages)

	// Turn 5: after 1 hour idle -> TTL expired, no divergence recorded.
	clock.Advance(time.Hour)
	status, _, body = g.call(t, g.key, reqBody(sys, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt, "expired prefix entry (>1h) must not report divergence")
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 8, *u.PromptMessages)

	// Turn 6: same key within 1h, switched to acc_2 -> no prior entry for acc_2, no divergence.
	clock.Advance(10 * time.Second)
	acc.mu.Lock()
	acc.ids = []string{"acc_2"}
	acc.mu.Unlock()
	status, _, body = g.call(t, g.key, reqBody(sysEdited, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt, "different account must not compare against acc_1")
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 8, *u.PromptMessages)

	// Turn 7: different key on same account acc_2 within 1h -> no prior entry for otherKey, no divergence.
	clock.Advance(10 * time.Second)
	status, _, body = g.call(t, otherKey, reqBody(sys, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)
	u = g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt, "different key must not compare against g.key")
	require.NotNil(t, u.PromptMessages)
	assert.EqualValues(t, 8, *u.PromptMessages)
}

// Scenario: a non-Claude chat request leaves both prefix-divergence columns NULL (#2549).
func TestNonClaudeChatLeavesPrefixColumnsNull(t *testing.T) {
	t.Parallel()

	upstream, _ := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)

	u := g.lastUsage(t)
	assert.Nil(t, u.PrefixDivergedAt)
	assert.Nil(t, u.PromptMessages)
}

// Scenario: local replay of a 3-turn Bot Opus 5.5 tool loop where turn 3 edits an earlier tool result at message 3,
// triggering a cold cache rewrite (P4b: same key and account within 1h, cache_write > 50% of prompt >= 20k). The
// gateway_usage row records prefix_diverged_at = 3 and prompt_messages = 8 (#2549).
func TestClaudeChatToolLoopReplayP4b(t *testing.T) {
	t.Parallel()

	clock := newTestClock()
	acc := &accounts{ids: []string{"acc_1"}}

	opusTurn := func(id, text string, cw, cr int) []string {
		start := fmt.Sprintf(
			`{"type":"message_start","message":{"id":%q,"model":"claude-opus-5-5","usage":`+
				`{"input_tokens":10,"cache_creation_input_tokens":%d,`+
				`"cache_creation":{"ephemeral_1h_input_tokens":%d},"cache_read_input_tokens":%d}}}`,
			id, cw, cw, cr,
		)
		return []string{
			event(start),
			event(`{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`),
			event(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)),
			event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50}}`),
			event(`{"type":"message_stop"}`),
		}
	}

	// Turn 1: initial 55k cold write. Turn 2: warm read (55k read, 5k write). Turn 3: edited tool result at index 3
	// causes a cold rewrite (17.2k system+tools read, 45k 1h write).
	turns := [][]string{
		opusTurn("msg_1", "t1", 55000, 0),
		opusTurn("msg_2", "t2", 5000, 55000),
		opusTurn("msg_3", "t3", 45000, 17200),
	}
	var turnIdx atomic.Int32
	backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		i := int(turnIdx.Add(1)) - 1
		stream(turns[i]...)(w, r)
	})

	g := newClockedClaudeGateway(t, clock, backend, acc)
	_, err := g.svc.ApplyModel(t.Context(),
		"name: opus\ntargets:\n  - {provider: claude-subscription, model: claude-opus-5-5}\n")
	require.NoError(t, err)

	g.chat(t, "chat_replay", "bot_hypo")
	_, botKey, err := g.svc.AddChatKey(t.Context(), "chat_replay", "bot_hypo", "opus")
	require.NoError(t, err)

	toolCall := func(id string) string {
		return fmt.Sprintf(
			`{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":"read","arguments":"{}"}}]}`,
			id,
		)
	}
	sys := `{"role":"system","content":"You are Hypo."}`
	user0 := `{"role":"user","content":"audit"}`
	asst0 := toolCall("call_1")
	tool0 := `{"role":"tool","tool_call_id":"call_1","content":"original-result"}`
	tool0Edited := `{"role":"tool","tool_call_id":"call_1","content":"edited-result"}`
	asst1 := toolCall("call_2")
	tool1 := `{"role":"tool","tool_call_id":"call_2","content":"second-result"}`
	asst2 := toolCall("call_3")
	tool2 := `{"role":"tool","tool_call_id":"call_3","content":"third-result"}`

	reqBody := func(msgs ...string) string {
		out := `{"model":"opus","stream":true,"messages":[`
		for i, m := range msgs {
			if i > 0 {
				out += ","
			}
			out += m
		}
		return out + `]}`
	}

	status, _, body := g.call(t, botKey, reqBody(sys, user0, asst0, tool0))
	require.Equal(t, http.StatusOK, status, body)

	clock.Advance(20 * time.Second)
	status, _, body = g.call(t, botKey, reqBody(sys, user0, asst0, tool0, asst1, tool1))
	require.Equal(t, http.StatusOK, status, body)

	clock.Advance(20 * time.Second)
	status, _, body = g.call(t, botKey, reqBody(sys, user0, asst0, tool0Edited, asst1, tool1, asst2, tool2))
	require.Equal(t, http.StatusOK, status, body)

	rows, err := g.db.QueryContext(t.Context(), `
		SELECT u.prompt_tokens, u.cached_tokens, u.cache_write_tokens, u.cache_write_1h_tokens,
		       u.prefix_diverged_at, u.prompt_messages
		FROM gateway_usage u
		JOIN gateway_keys k ON k.id = u.key_id
		WHERE k.bot_id IS NOT NULL AND u.provider = 'claude-subscription'
		  AND u.upstream_model = 'claude-opus-5-5' AND u.outcome = 'ok'
		ORDER BY u.created_at, u.rowid`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	type row struct {
		prompt, cached, cw, cw1h int64
		diverged, msgs           sql.NullInt64
	}
	var got []row
	for rows.Next() {
		var r row
		require.NoError(t, rows.Scan(&r.prompt, &r.cached, &r.cw, &r.cw1h, &r.diverged, &r.msgs))
		got = append(got, r)
	}
	require.NoError(t, rows.Err())
	require.Len(t, got, 3)

	// Turn 1: new conversation -> no divergence, 4 messages.
	assert.False(t, got[0].diverged.Valid)
	assert.Equal(t, sql.NullInt64{Int64: 4, Valid: true}, got[0].msgs)

	// Turn 2: warm loop, identical prefix -> no divergence, 6 messages.
	assert.False(t, got[1].diverged.Valid)
	assert.Equal(t, sql.NullInt64{Int64: 6, Valid: true}, got[1].msgs)

	// Turn 3: P4b cold rewrite (cw 45000 > 0.5 * prompt 62210, same key+account within 1h) -> diverged at 3 of 8.
	assert.Greater(t, got[2].cw, got[2].prompt/2)
	assert.Equal(t, sql.NullInt64{Int64: 3, Valid: true}, got[2].diverged)
	assert.Equal(t, sql.NullInt64{Int64: 8, Valid: true}, got[2].msgs)
}
