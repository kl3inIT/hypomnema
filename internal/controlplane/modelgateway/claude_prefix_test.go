package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
