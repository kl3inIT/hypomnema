package bot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/bot"
	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type stubSubs struct{}

func (stubSubs) Token(_ context.Context, _, _ string, _ ...string) (modelgateway.AccountToken, error) {
	return modelgateway.AccountToken{AccountID: "acc_stub", AccessToken: "tok_stub"}, nil
}

func (stubSubs) FirstFree(_ context.Context, _ string, _ func(string) modelgateway.Rest) (modelgateway.Rest, error) {
	return modelgateway.Rest{}, nil
}

func (stubSubs) TokenAfterRefusal(
	_ context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	return refused, nil
}

func (stubSubs) MarkTokenRefused(_ context.Context, _ modelgateway.AccountToken) error { return nil }

func (stubSubs) CoolDown(_ context.Context, _, _ string, _ time.Time, _ modelgateway.CoolingCode, _ string) error {
	return nil
}

func (stubSubs) Quota(_ context.Context, _ string) (map[string]float64, error) {
	return map[string]float64{}, nil
}
func (stubSubs) NoteQuota(_ string, _ float64)                            {}
func (stubSubs) NoteAnswer(_ context.Context, _, _ string, _ http.Header) {}

// fakeAnthropicUpstream answers /v1/messages with realistic SSE frames and cache accounting:
//   - A summary request (no tools) writes its whole prompt to 1h cache (matching finding 6) and returns a structured
//     pi-compaction summary preserving exact identifiers.
//   - A chat request whose prefix matches the previous chat request reads that prefix from cache and writes only the
//     delta to 1h cache; after compaction the prefix changes so the compacted prompt is written cold.
type fakeAnthropicUpstream struct {
	mu           sync.Mutex
	lastChatLen  int
	lastChatPref string
	chatTurn     int
}

func (f *fakeAnthropicUpstream) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.lastChatLen = 0
	f.lastChatPref = ""
	f.chatTurn = 0
}

func (f *fakeAnthropicUpstream) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)

	var req struct {
		Tools    []any `json:"tools"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &req)

	promptTokens := max(len(raw)/4, 1)
	isSummary := len(req.Tools) == 0

	f.mu.Lock()
	var cacheRead, cacheWrite1h, uncached, output int
	var contentBlocks []string

	if isSummary {
		cacheWrite1h = promptTokens
		uncached = 1
		output = 240
		bodyStr := string(raw)
		var summary string
		if strings.Contains(bodyStr, "HD-2027-0419") {
			summary = "## Decisions\n- Contract reference HD-2027-0419 for Minh's 2027 renewal; draft only, never send.\n\n" +
				"## Open requests\n- Check Minh's latest Zalo message and draft an Inbox reply with HD-2027-0419.\n\n" +
				"## Rules\n- Draft client replies in Inbox; never send directly.\n\n" +
				"## Progress\n- Reviewed earlier Zalo, Inbox, and SLA history.\n\n" +
				"## Exact identifiers\n- HD-2027-0419, zc_minh"
		} else {
			summary = "## Decisions\n- Agreed throughput target 250 req/s; tracked in tdo_mig42.\n\n" +
				"## Open requests\n- Read v2/limits and v2/migration and update tdo_mig42.\n\n" +
				"## Rules\n- Use web_fetch for web pages.\n\n" +
				"## Progress\n- Loaded engineering Zalo thread, Inbox backlog, and v1 changelog.\n\n" +
				"## Exact identifiers\n- tdo_mig42, 250 req/s, docs.example.com/v2/limits, docs.example.com/v2/migration"
		}
		contentBlocks = append(contentBlocks, textBlock(summary))
	} else {
		f.chatTurn++
		turn := f.chatTurn
		bodyStr := string(raw)
		prefix := bodyStr
		if len(prefix) > 1024 {
			prefix = prefix[:1024]
		}

		if f.lastChatLen > 0 && f.lastChatPref == prefix && promptTokens >= f.lastChatLen {
			cacheRead = f.lastChatLen
			cacheWrite1h = promptTokens - f.lastChatLen
			uncached = 1
		} else {
			cacheWrite1h = promptTokens
			uncached = 1
		}

		f.lastChatLen = promptTokens
		f.lastChatPref = prefix
		output = 90

		switch {
		case strings.Contains(bodyStr, "HD-2027-0419") && turn == 1:
			contentBlocks = append(contentBlocks, toolUseBlock("call_1", "zalo_messages", `{"chat":"zc_minh"}`))
		case strings.Contains(bodyStr, "HD-2027-0419") && turn == 2:
			contentBlocks = append(contentBlocks, toolUseBlock("call_2", "inbox_add",
				`{"title":"Reply to Minh (HD-2027-0419)","due_date":"2026-12-11","draft":"Chào Minh, hợp đồng HD-2027-0419, anh gửi báo giá trước thứ 6."}`))
		case strings.Contains(bodyStr, "HD-2027-0419"):
			contentBlocks = append(contentBlocks, textBlock(
				"Added an Inbox item with a draft reply for Minh referencing HD-2027-0419.",
			))
		case strings.Contains(bodyStr, "v2/limits") && turn == 1:
			contentBlocks = append(contentBlocks, toolUseBlock(
				"call_1", "web_fetch", `{"url":"https://docs.example.com/v2/limits"}`,
			))
		case strings.Contains(bodyStr, "v2/migration") && turn == 2:
			contentBlocks = append(contentBlocks, toolUseBlock(
				"call_2", "web_fetch", `{"url":"https://docs.example.com/v2/migration"}`,
			))
		case strings.Contains(bodyStr, "tdo_mig42") && turn == 3:
			contentBlocks = append(contentBlocks, toolUseBlock("call_3", "inbox_update",
				`{"id":"tdo_mig42","note":"Target 250 req/s vs v2 sustained 180 req/s (burst 400 req/s); cutoff 2027-03-15."}`))
		default:
			contentBlocks = append(contentBlocks, textBlock(
				"Updated tdo_mig42: target 250 req/s vs v2 sustained 180 req/s (burst 400 req/s); cutoff 2027-03-15.",
			))
		}
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	msgStart := fmt.Sprintf(
		`{"type":"message_start","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d}}}}`,
		uncached, cacheRead, cacheWrite1h, cacheWrite1h,
	)
	_, _ = fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", msgStart)
	for _, blk := range contentBlocks {
		_, _ = io.WriteString(w, blk)
	}
	stopReason := "end_turn"
	if strings.Contains(strings.Join(contentBlocks, ""), `"type":"tool_use"`) {
		stopReason = "tool_use"
	}
	_, _ = fmt.Fprintf(w,
		"event: message_delta\ndata: {\"type\":\"message_delta\","+
			"\"delta\":{\"stop_reason\":\"%s\"},\"usage\":{\"output_tokens\":%d}}\n\n",
		stopReason, output,
	)
	_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

func textBlock(text string) string {
	enc, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}

	return "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0," +
		"\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\","+
			"\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", enc) +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
}

func toolUseBlock(id, name, argsJSON string) string {
	enc, err := json.Marshal(argsJSON)
	if err != nil {
		panic(err)
	}

	return fmt.Sprintf("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,"+
		"\"content_block\":{\"type\":\"tool_use\",\"id\":\"%s\",\"name\":\"%s\",\"input\":{}}}\n\n", id, name) +
		fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\","+
			"\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\n", enc) +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
}

// Scenario (issue #2552, finding 8 / query P6): replay the two long Bot cases through the real modelgateway
// /v1/chat/completions handler (fake Anthropic upstream) at 850k (pre-#1930), 200k (current main CompactReserve),
// and 150k (API default), then run query P6 on gateway_usage to verify prompt-size bucketing and cost_micros.
func TestP6LocalGatewayReplay(t *testing.T) {
	t.Parallel()

	tx, err := bot.Load(t, nil)
	require.NoError(t, err)

	longCases := bot.LongCases()
	require.Len(t, longCases, 2)

	triggers := []struct {
		name      string
		trigger   int
		wantComps int
	}{
		{name: "850k (pre-#1930 / off)", trigger: 850_000, wantComps: 0},
		{name: "200k (main CompactReserve)", trigger: 200_000, wantComps: 1},
		{name: "150k (API default)", trigger: 150_000, wantComps: 2},
	}

	for _, tc := range triggers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
			entry, err := vault.GenerateKey("test")
			require.NoError(t, err)
			kr, err := vault.ParseKeyring(entry, "test")
			require.NoError(t, err)
			kv := vault.New(db, platform.SystemClock{}, platform.NewID, kr, nil)

			svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
				func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
					p, err := orch.Profiles().GetProvider(ctx, name)
					if err != nil {
						return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
					}

					return modelgateway.ProviderInfo{
						Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
					}, nil
				},
				func(_ context.Context, ref string) (string, error) { return "sk-" + ref, nil }).WithKeyVault(kv)

			createdKey, rawKey, err := svc.AddKey(t.Context(), "bot-eval-p6", []string{"*"}, nil)
			require.NoError(t, err)

			// Mark the key as a Bot key so P6's Bot filter (`k.bot_id is not null`) matches.
			_, err = db.ExecContext(t.Context(), `UPDATE gateway_keys SET bot_id = 'bot_eval' WHERE id = ?`, createdKey.ID)
			require.NoError(t, err)

			upstream := &fakeAnthropicUpstream{}
			backend := httptest.NewServer(http.HandlerFunc(upstream.serve))
			t.Cleanup(backend.Close)

			mux := http.NewServeMux()
			srv := modelgateway.NewServer(svc, platform.NewLogger(io.Discard, platform.LogConfig{}, "test"),
				modelgateway.Config{Subscriptions: stubSubs{}, ClaudeBaseURL: backend.URL})
			srv.Register(mux)

			gwHTTP := httptest.NewServer(mux)
			t.Cleanup(gwHTTP.Close)

			gw := evalkit.Gateway{URL: gwHTTP.URL, Key: rawKey, HTTP: gwHTTP.Client()}
			model := evalkit.ParseModel("claude-subscription/claude-opus-5-5")

			totalComps := 0
			var totalSummaryUSD float64
			for _, c := range longCases {
				upstream.reset()
				s := bot.Scene(tx, c, 8)
				s.CompactTrigger = tc.trigger

				tr, err := evalkit.Play(t.Context(), gw, model, s)
				require.NoError(t, err)
				assert.Empty(t, c.Want.Check(tr, bot.Answer(tr)), "case %s should pass", c.Name)
				totalComps += tr.Compactions
				totalSummaryUSD += tr.SummaryUsage.CostUSD
			}

			assert.Equal(t, tc.wantComps, totalComps, "compactions across the 2 long cases")

			// Run query P6 on gateway_usage.
			rows, err := db.QueryContext(t.Context(), `
				SELECT
					CASE
						WHEN u.prompt_tokens < 200000 THEN '0-200k'
						WHEN u.prompt_tokens < 400000 THEN '200-400k'
						WHEN u.prompt_tokens < 600000 THEN '400-600k'
						WHEN u.prompt_tokens < 800000 THEN '600-800k'
						ELSE '800k+'
					END AS bucket,
					COUNT(*) AS reqs,
					SUM(u.prompt_tokens) AS prompt_toks,
					SUM(u.cache_write_tokens) AS write_toks,
					SUM(COALESCE(u.cost_micros, 0)) / 1e6 AS usd
				FROM gateway_usage u
				JOIN gateway_keys k ON k.id = u.key_id
				WHERE k.bot_id IS NOT NULL
					AND u.provider = 'claude-subscription'
					AND u.upstream_model = 'claude-opus-5-5'
					AND u.outcome = 'ok'
				GROUP BY 1
				ORDER BY MIN(u.prompt_tokens)
			`)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()

			var totalReqs int
			var totalUSD float64
			for rows.Next() {
				var bucket string
				var reqs, promptToks, writeToks int64
				var usd float64
				require.NoError(t, rows.Scan(&bucket, &reqs, &promptToks, &writeToks, &usd))
				totalReqs += int(reqs)
				totalUSD += usd
				t.Logf("[%s] bucket=%s reqs=%d prompt_tokens=%d cache_writes=%d usd=%.4f",
					tc.name, bucket, reqs, promptToks, writeToks, usd)
			}
			require.NoError(t, rows.Err())
			assert.Positive(t, totalReqs)
			assert.Positive(t, totalUSD)
			t.Logf("[%s] TOTAL reqs=%d compactions=%d total_usd=%.4f summary_usd=%.4f",
				tc.name, totalReqs, totalComps, totalUSD, totalSummaryUSD)
		})
	}
}
