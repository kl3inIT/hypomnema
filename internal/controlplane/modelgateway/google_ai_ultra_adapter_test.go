package modelgateway_test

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

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/googleinteractions"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type ultraAccounts struct {
	mu      sync.Mutex
	ids     []string
	tokens  map[string]string
	cooled  map[string]time.Time
	codes   map[string]modelgateway.CoolingCode
	refused int
}

func newUltraAccounts(ids ...string) *ultraAccounts {
	if len(ids) == 0 {
		ids = []string{"ultra_acc_1"}
	}

	toks := map[string]string{}
	for _, id := range ids {
		toks[id] = "tok-" + id
	}

	return &ultraAccounts{
		ids:    ids,
		tokens: toks,
		cooled: map[string]time.Time{},
		codes:  map[string]modelgateway.CoolingCode{},
	}
}

func (a *ultraAccounts) Token(
	_ context.Context, runtime, _ string, exclude ...string,
) (modelgateway.AccountToken, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if runtime != "google-ai-ultra" {
		return modelgateway.AccountToken{}, modelgateway.ErrNoAccount
	}

	excluded := map[string]bool{}
	for _, id := range exclude {
		excluded[id] = true
	}

	var soonest time.Time
	var soonestCode modelgateway.CoolingCode

	for _, id := range a.ids {
		if excluded[id] {
			continue
		}

		if until, ok := a.cooled[id]; ok && !until.IsZero() {
			if soonest.IsZero() || until.Before(soonest) {
				soonest = until
				soonestCode = a.codes[id]
			}

			continue
		}

		return modelgateway.AccountToken{AccountID: id, AccessToken: a.tokens[id], Version: 1}, nil
	}

	if !soonest.IsZero() {
		return modelgateway.AccountToken{}, &modelgateway.CoolingError{Until: soonest, Code: soonestCode}
	}

	return modelgateway.AccountToken{}, modelgateway.ErrNoAccount
}

func (a *ultraAccounts) TokenAfterRefusal(
	_ context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.refused++
	fresh := "refreshed-" + refused.AccountID
	a.tokens[refused.AccountID] = fresh

	return modelgateway.AccountToken{
		AccountID:   refused.AccountID,
		AccessToken: fresh,
		Version:     refused.Version + 1,
	}, nil
}

func (a *ultraAccounts) CoolDown(
	_ context.Context, _, accountID string, until time.Time, code modelgateway.CoolingCode, _ string,
) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.cooled[accountID] = until
	a.codes[accountID] = code

	return nil
}

func (a *ultraAccounts) MarkTokenRefused(context.Context, modelgateway.AccountToken) error {
	return nil
}

func (a *ultraAccounts) Quota(context.Context, string) (map[string]float64, error) {
	return map[string]float64{}, nil
}

func (a *ultraAccounts) NoteQuota(string, float64) {}

func (a *ultraAccounts) NoteAnswer(context.Context, string, string, http.Header) {}

type ultraClock struct{ t time.Time }

func (c ultraClock) Now() time.Time { return c.t }

func (a *ultraAccounts) FirstFree(
	_ context.Context, _ string, modelReset func(string) modelgateway.Rest,
) (modelgateway.Rest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	var soonest modelgateway.Rest
	for _, id := range a.ids {
		rest := modelgateway.Rest{Until: a.cooled[id], Code: a.codes[id]}
		if modelReset != nil {
			if mr := modelReset(id); mr.Until.After(rest.Until) {
				rest = mr
			}
		}

		if rest.Until.IsZero() {
			return modelgateway.Rest{}, nil
		}

		if soonest.Until.IsZero() || rest.Until.Before(soonest.Until) {
			soonest = rest
		}
	}

	return soonest, nil
}

func (a *ultraAccounts) cooledUntil(id string) (time.Time, modelgateway.CoolingCode) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cooled[id], a.codes[id]
}

func newGoogleAIUltraGateway(
	t *testing.T, clock platform.Clock, backend *httptest.Server, subs modelgateway.Subscriptions,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)
	_, err = orch.Profiles().ApplyProvider(t.Context(), "google-ai-ultra-subscription",
		"name: google-ai-ultra-subscription\n"+
			"kind: "+profilestore.ProviderGoogleAIUltraSubscription+"\n"+
			"models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite, gemini-flash-lite-latest]\n")
	require.NoError(t, err)

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
				Admits: func(model string) bool { return !p.BelowFloor(model) },
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	_, err = svc.ApplyModel(t.Context(),
		"name: ultra-hydrogen\ntargets:\n  - {provider: google-ai-ultra-subscription, model: gemini-4-hydrogen}\n")
	require.NoError(t, err)

	_, key, err := svc.AddKey(t.Context(), "tool", nil, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{
			Subscriptions:          subs,
			GoogleAIUltraBaseURL:   backend.URL + "/v1beta",
			GoogleAIUltraUserAgent: "hypomnema/test",
		})
	server.ShortenGoogleAIUltraRetries(
		[]time.Duration{time.Millisecond, time.Millisecond},
		[]time.Duration{time.Millisecond, time.Millisecond},
	)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

func writeUltraSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	for _, ev := range events {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
	}

	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func TestGoogleAIUltraStreamingAndNonStreamingChat(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		seenAuth []string
		seenUA   []string
		seenDPoP []string
		seenPath []string
	)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		seenUA = append(seenUA, r.Header.Get("User-Agent"))
		seenDPoP = append(seenDPoP, r.Header.Get("DPoP"))
		seenPath = append(seenPath, r.URL.Path)
		mu.Unlock()

		writeUltraSSE(w,
			`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
			`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Hello "}}`,
			`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Ultra!"}}`,
			`{"event_type":"step.stop","index":0}`,
			`{"event_type":"interaction.completed","interaction":{"id":"int_1","status":"completed","usage":{"total_input_tokens":12,"total_cached_tokens":4,"total_output_tokens":6,"total_thought_tokens":2,"total_tokens":18}}}`,
		)
	}))
	t.Cleanup(backend.Close)

	gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())

	// Non-streaming chat completion.
	res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
	require.Equal(t, http.StatusOK, res.Code)

	var nonStream struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &nonStream))
	require.Len(t, nonStream.Choices, 1)
	assert.Equal(t, "Hello Ultra!", nonStream.Choices[0].Message.Content)
	assert.Equal(t, "stop", nonStream.Choices[0].FinishReason)
	assert.Equal(t, int64(12), nonStream.Usage.PromptTokens)
	assert.Equal(t, int64(8), nonStream.Usage.CompletionTokens)

	// Streaming chat completion.
	streamRes := postChat(t, gw, `{"model":"ultra-hydrogen","stream":true,"messages":[{"role":"user","content":"Hi"}]}`)
	require.Equal(t, http.StatusOK, streamRes.Code)
	assert.Contains(t, streamRes.Body.String(), "Hello ")
	assert.Contains(t, streamRes.Body.String(), "Ultra!")
	assert.Contains(t, streamRes.Body.String(), "[DONE]")

	mu.Lock()
	require.Len(t, seenPath, 2)
	assert.Equal(t, "/v1beta"+googleinteractions.PerUserQuotaPath, seenPath[0])
	assert.Equal(t, "Bearer tok-ultra_acc_1", seenAuth[0])
	assert.Equal(t, "hypomnema/test", seenUA[0])
	assert.Empty(t, seenDPoP[0], "model calls must use plain Bearer without DPoP")
	mu.Unlock()
}

func TestGoogleAIUltraToolCallAndThoughtSignatureReplay(t *testing.T) {
	t.Parallel()

	const validSig = "dGhvdWdodF9zaWduYXR1cmVfMTIz" // valid base64

	var (
		mu       sync.Mutex
		turn     int
		secondIn []map[string]any
	)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		mu.Lock()
		turn++
		cur := turn
		mu.Unlock()

		if cur == 1 {
			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"`+validSig+`"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"step.start","index":1,"step":{"type":"function_call","id":"call_1","name":"get_weather"}}`,
				`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"{\"city\":\"Hanoi\"}"}}`,
				`{"event_type":"step.stop","index":1}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_1","status":"requires_action"}}`,
			)

			return
		}

		var body struct {
			Input []map[string]any `json:"input"`
		}
		if assert.NoError(t, json.Unmarshal(raw, &body)) {
			mu.Lock()
			secondIn = body.Input
			mu.Unlock()
		}

		writeUltraSSE(w,
			`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
			`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"Sunny in Hanoi"}}`,
			`{"event_type":"step.stop","index":0}`,
			`{"event_type":"interaction.completed","interaction":{"id":"int_2","status":"completed"}}`,
		)
	}))
	t.Cleanup(backend.Close)

	gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())

	// Turn 1: model emits thought signature + function_call.
	res1 := postChat(t, gw, `{
		"model":"ultra-hydrogen",
		"messages":[{"role":"user","content":"Weather in Hanoi?"}],
		"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]
	}`)
	require.Equal(t, http.StatusOK, res1.Code)
	assert.Contains(t, res1.Body.String(), `"get_weather"`)

	// Turn 2: client replays assistant tool_call WITHOUT thought_signature field;
	// gateway must replay the cached signature from Turn 1.
	res2 := postChat(t, gw, `{
		"model":"ultra-hydrogen",
		"messages":[
			{"role":"user","content":"Weather in Hanoi?"},
			{"role":"assistant","tool_calls":[{
				"id":"call_1","type":"function",
				"function":{"name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"}
			}]},
			{"role":"tool","tool_call_id":"call_1","name":"get_weather","content":"28C sunny"}
		]
	}`)
	require.Equal(t, http.StatusOK, res2.Code)
	assert.Contains(t, res2.Body.String(), "Sunny in Hanoi")

	mu.Lock()
	var foundThoughtSig bool
	for _, step := range secondIn {
		if step["type"] == "thought" && step["signature"] == validSig {
			foundThoughtSig = true
		}
		if step["type"] == "function_call" && step["signature"] == validSig {
			foundThoughtSig = true
		}
	}
	mu.Unlock()
	assert.True(t, foundThoughtSig, "cached thought signature must be replayed on subsequent turn")
}

func TestGoogleAIUltraTwoTurnThoughtReplay(t *testing.T) {
	t.Parallel()

	const validSig = "Et4CCtsCAWkUfROH5SxXBgsP"

	runReplay := func(t *testing.T, turn1Model, turn2Model string) []map[string]any {
		t.Helper()

		var (
			mu       sync.Mutex
			turn     int
			secondIn []map[string]any
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)

			mu.Lock()
			turn++
			cur := turn
			mu.Unlock()

			if cur == 1 {
				writeUltraSSE(w,
					`{"event_type":"interaction.created","interaction":{"id":"","status":"in_progress","object":"interaction","model":"gemini-4-hydrogen"}}`,
					`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
					`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"`+validSig+`"}}`,
					`{"event_type":"step.stop","index":0}`,
					`{"event_type":"step.start","index":1,"step":{"id":"call_14541487277061560791","type":"function_call","name":"read_file","arguments":{}}}`,
					`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"{\"path\":\"src/auth.py\"}"}}`,
					`{"event_type":"step.stop","index":1}`,
					`{"event_type":"interaction.completed","interaction":{"id":"","status":"requires_action","object":"interaction"}}`,
				)

				return
			}

			var body struct {
				Input []map[string]any `json:"input"`
			}
			if assert.NoError(t, json.Unmarshal(raw, &body)) {
				mu.Lock()
				secondIn = body.Input
				mu.Unlock()
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"done"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_2","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())

		turn1Body, err := json.Marshal(map[string]any{
			"model": turn1Model,
			"messages": []any{
				map[string]any{"role": "user", "content": "What is in src/auth.py?"},
			},
			"tools": []any{map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "read_file",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"path": map[string]any{"type": "string"}},
					},
				},
			}},
		})
		require.NoError(t, err)

		res1 := postChat(t, gw, string(turn1Body))
		require.Equal(t, http.StatusOK, res1.Code)

		var completion struct {
			Model   string `json:"model"`
			Choices []struct {
				Message map[string]any `json:"message"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal(res1.Body.Bytes(), &completion))
		assert.Equal(t, turn1Model, completion.Model)
		require.Len(t, completion.Choices, 1)

		turn2Body, err := json.Marshal(map[string]any{
			"model": turn2Model,
			"messages": []any{
				map[string]any{"role": "user", "content": "What is in src/auth.py?"},
				completion.Choices[0].Message,
				map[string]any{
					"role":         "tool",
					"tool_call_id": "call_14541487277061560791",
					"name":         "read_file",
					"content":      "ok",
				},
			},
		})
		require.NoError(t, err)

		res2 := postChat(t, gw, string(turn2Body))
		require.Equal(t, http.StatusOK, res2.Code)

		mu.Lock()
		defer mu.Unlock()

		return secondIn
	}

	t.Run("same model via provider-prefixed name replays signed thought", func(t *testing.T) {
		t.Parallel()

		steps := runReplay(t,
			"google-ai-ultra-subscription/gemini-4-hydrogen",
			"google-ai-ultra-subscription/gemini-4-hydrogen",
		)
		require.Len(t, steps, 4)
		assert.Equal(t, "user_input", steps[0]["type"])
		assert.Equal(t, map[string]any{
			"type":      "thought",
			"signature": validSig,
		}, steps[1])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_14541487277061560791",
			"name":      "read_file",
			"arguments": map[string]any{"path": "src/auth.py"},
		}, steps[2])
		assert.Equal(t, "function_result", steps[3]["type"])
	})

	t.Run("same model via gateway alias replays signed thought", func(t *testing.T) {
		t.Parallel()

		steps := runReplay(t, "ultra-hydrogen", "ultra-hydrogen")
		require.Len(t, steps, 4)
		assert.Equal(t, "user_input", steps[0]["type"])
		assert.Equal(t, map[string]any{
			"type":      "thought",
			"signature": validSig,
		}, steps[1])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_14541487277061560791",
			"name":      "read_file",
			"arguments": map[string]any{"path": "src/auth.py"},
		}, steps[2])
		assert.Equal(t, "function_result", steps[3]["type"])
	})

	t.Run("cross-model switch does not replay cached signature from previous model", func(t *testing.T) {
		t.Parallel()

		steps := runReplay(t,
			"google-ai-ultra-subscription/gemini-4-hydrogen",
			"google-ai-ultra-subscription/gemini-4-carbon",
		)
		require.Len(t, steps, 3)
		assert.Equal(t, "user_input", steps[0]["type"])
		assert.Equal(t, map[string]any{
			"type":      "function_call",
			"id":        "call_14541487277061560791",
			"name":      "read_file",
			"arguments": map[string]any{"path": "src/auth.py"},
			"signature": googleinteractions.SkipSignature,
		}, steps[1])
		assert.Equal(t, "function_result", steps[2]["type"])
	})
}

func TestGoogleAIUltra429ThreeWayAndAccountWideCooldown(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("unavailable fails fast without cooling account", func(t *testing.T) {
		t.Parallel()

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,`+
				`"message":"Rate limit exceeded (limit: 0 tokens per month)","status":"RESOURCE_EXHAUSTED"}}`)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1", "acc_2")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusBadRequest, res.Code)
		assert.Contains(t, res.Body.String(), "quota_unavailable")

		until1, _ := accts.cooledUntil("acc_1")
		until2, _ := accts.cooledUntil("acc_2")
		assert.True(t, until1.IsZero(), "unavailable must not cool acc_1")
		assert.True(t, until2.IsZero(), "unavailable must not rotate to acc_2")
	})

	t.Run("allowance cools whole account until reset >= 300s", func(t *testing.T) {
		t.Parallel()

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,`+
				`"message":"You have reached your monthly allowance.","status":"RESOURCE_EXHAUSTED"}}`)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res.Code)

		until, code := accts.cooledUntil("acc_1")
		assert.Equal(t, now.Add(time.Hour), until)
		assert.Equal(t, modelgateway.CoolingUsageLimit, code)
	})

	t.Run("burst cools briefly with 15s default", func(t *testing.T) {
		t.Parallel()

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,`+
				`"message":"Too many requests per minute","status":"RESOURCE_EXHAUSTED"}}`)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res.Code)

		until, code := accts.cooledUntil("acc_1")
		assert.Equal(t, now.Add(googleinteractions.DefaultBurstRetryAfter), until)
		assert.Equal(t, modelgateway.CoolingRateLimit, code)
	})
}

func TestGoogleAIUltraHighDemandCoolsModelOnly(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	const (
		hydrogenModel = "google-ai-ultra-subscription/gemini-4-hydrogen"
		neonModel     = "google-ai-ultra-subscription/gemini-4-neon"
		highDemand429 = `{"error":{"code":429,` +
			`"message":"gemini-4-hydrogen is currently experiencing high demand, spikes in demand are usually temporary",` +
			`"status":"RESOURCE_EXHAUSTED"}}`
	)

	t.Run("single account cools only overloaded model and sibling still reaches upstream", func(t *testing.T) {
		t.Parallel()

		var (
			mu    sync.Mutex
			calls = map[string]int{}
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var reqBody struct {
				Model string `json:"model"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &reqBody)

			mu.Lock()
			calls[reqBody.Model]++
			mu.Unlock()

			if reqBody.Model == "gemini-4-hydrogen" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, highDemand429)

				return
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"neon ok"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_neon","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		// 1. Model A gets a high-demand 429: model A rests, account does not.
		res1 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res1.Code)
		assert.Contains(t, res1.Body.String(), `"cooling_code":"overloaded"`)

		until, _ := accts.cooledUntil("acc_1")
		assert.True(t, until.IsZero(), "high-demand 429 must not cool the whole account")

		// 2. Next call for model A is refused locally without hitting upstream again.
		res2 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi again"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res2.Code)
		assert.Contains(t, res2.Body.String(), `"cooling_code":"overloaded"`)

		// 3. Call for model B on the same account still reaches upstream and succeeds.
		res3 := postChat(t, gw, `{"model":"`+neonModel+`","messages":[{"role":"user","content":"Hi neon"}]}`)
		require.Equal(t, http.StatusOK, res3.Code)
		assert.Contains(t, res3.Body.String(), "neon ok")

		mu.Lock()
		assert.Equal(t, 1, calls["gemini-4-hydrogen"], "resting model must not reach upstream again")
		assert.Equal(t, 1, calls["gemini-4-neon"], "sibling model must still reach upstream")
		mu.Unlock()
	})

	t.Run("two accounts rotates overloaded model to second account while sibling stays on first", func(t *testing.T) {
		t.Parallel()

		var (
			mu   sync.Mutex
			seen []string
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var reqBody struct {
				Model string `json:"model"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &reqBody)

			auth := r.Header.Get("Authorization")

			mu.Lock()
			seen = append(seen, auth+":"+reqBody.Model)
			mu.Unlock()

			if auth == "Bearer tok-acc_1" && reqBody.Model == "gemini-4-hydrogen" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, highDemand429)

				return
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"served"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_ok","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1", "acc_2")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		// 1. Model A fails on acc_1 and rotates to acc_2.
		res1 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusOK, res1.Code)

		until1, _ := accts.cooledUntil("acc_1")
		assert.True(t, until1.IsZero(), "high-demand 429 must not cool acc_1 account-wide")

		// 2. Next call for model A skips acc_1 locally and goes straight to acc_2.
		res2 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi 2"}]}`)
		require.Equal(t, http.StatusOK, res2.Code)

		// 3. Call for model B still uses acc_1.
		res3 := postChat(t, gw, `{"model":"`+neonModel+`","messages":[{"role":"user","content":"Hi neon"}]}`)
		require.Equal(t, http.StatusOK, res3.Code)

		mu.Lock()
		assert.Equal(t, []string{
			"Bearer tok-acc_1:gemini-4-hydrogen",
			"Bearer tok-acc_2:gemini-4-hydrogen",
			"Bearer tok-acc_2:gemini-4-hydrogen",
			"Bearer tok-acc_1:gemini-4-neon",
		}, seen)
		mu.Unlock()
	})

	t.Run("allowance-exhausted 429 still cools whole account and blocks sibling model", func(t *testing.T) {
		t.Parallel()

		var (
			mu    sync.Mutex
			calls = map[string]int{}
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var reqBody struct {
				Model string `json:"model"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &reqBody)

			mu.Lock()
			calls[reqBody.Model]++
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,`+
				`"message":"You have reached your monthly allowance.","status":"RESOURCE_EXHAUSTED"}}`)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res1 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res1.Code)

		until, code := accts.cooledUntil("acc_1")
		assert.Equal(t, now.Add(time.Hour), until)
		assert.Equal(t, modelgateway.CoolingUsageLimit, code)

		res2 := postChat(t, gw, `{"model":"`+neonModel+`","messages":[{"role":"user","content":"Hi neon"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res2.Code)

		mu.Lock()
		assert.Equal(t, 1, calls["gemini-4-hydrogen"])
		assert.Zero(t, calls["gemini-4-neon"], "allowance exhaustion must cool the whole account")
		mu.Unlock()
	})

	t.Run("503 transient overload cools only overloaded model and sibling still reaches upstream", func(t *testing.T) {
		t.Parallel()

		var (
			mu    sync.Mutex
			calls = map[string]int{}
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var reqBody struct {
				Model string `json:"model"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &reqBody)

			mu.Lock()
			calls[reqBody.Model]++
			mu.Unlock()

			if reqBody.Model == "gemini-4-hydrogen" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"code":503,`+
					`"message":"gemini-4-hydrogen is currently experiencing high demand, spikes in demand are usually temporary",`+
					`"status":"UNAVAILABLE"}}`)

				return
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"neon ok"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_neon_503","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		// 1. Model A exhausts 503 retries: model A rests with overloaded, account does not.
		res1 := postChat(t, gw, `{"model":"`+hydrogenModel+`","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusTooManyRequests, res1.Code)
		assert.Contains(t, res1.Body.String(), `"cooling_code":"overloaded"`)

		until, _ := accts.cooledUntil("acc_1")
		assert.True(t, until.IsZero(), "503 transient overload must not cool the whole account")

		// 2. Sibling model B on the same account still reaches upstream and succeeds.
		res2 := postChat(t, gw, `{"model":"`+neonModel+`","messages":[{"role":"user","content":"Hi neon"}]}`)
		require.Equal(t, http.StatusOK, res2.Code)
		assert.Contains(t, res2.Body.String(), "neon ok")

		mu.Lock()
		assert.Equal(t, 3, calls["gemini-4-hydrogen"], "initial try plus 2 transient retries")
		assert.Equal(t, 1, calls["gemini-4-neon"], "sibling model must still reach upstream")
		mu.Unlock()
	})
}

func TestGoogleAIUltra403PropagationAnd503Retries(t *testing.T) {
	t.Parallel()

	t.Run("403 permission propagation retries in-place and succeeds", func(t *testing.T) {
		t.Parallel()

		var (
			mu    sync.Mutex
			calls int
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()

			if n <= 2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":{"code":403,`+
					`"message":"Propagation of the new permission may take a few minutes."}}`)

				return
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"propagated"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_p","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())
		res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusOK, res.Code)
		assert.Contains(t, res.Body.String(), "propagated")

		mu.Lock()
		assert.Equal(t, 3, calls)
		mu.Unlock()
	})

	t.Run("503 retries at most 2 times then succeeds on 3rd attempt", func(t *testing.T) {
		t.Parallel()

		var (
			mu    sync.Mutex
			calls int
		)

		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()

			if n <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"code":503,"message":"Service unavailable"}}`)

				return
			}

			writeUltraSSE(w,
				`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
				`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"recovered"}}`,
				`{"event_type":"step.stop","index":0}`,
				`{"event_type":"interaction.completed","interaction":{"id":"int_r","status":"completed"}}`,
			)
		}))
		t.Cleanup(backend.Close)

		gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())
		res := postChat(t, gw, `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`)
		require.Equal(t, http.StatusOK, res.Code)
		assert.Contains(t, res.Body.String(), "recovered")

		mu.Lock()
		assert.Equal(t, 3, calls)
		mu.Unlock()
	})
}

func TestGoogleAIUltraCatalogAttributesAndZeroPlanCost(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(backend.Close)

	gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, newUltraAccounts())

	cases := []struct {
		model   string
		efforts []string
	}{
		{model: "gemini-4-hydrogen", efforts: []string{"low", "medium", "high", "xhigh"}},
		{model: "gemini-4-neon", efforts: []string{"low", "medium", "high", "xhigh"}},
		{model: "gemini-4-carbon", efforts: []string{"low", "medium", "high"}},
		{model: "gemini-3.5-flash-lite", efforts: []string{"minimal", "low", "medium", "high"}},
	}

	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			t.Parallel()

			fullName := "google-ai-ultra-subscription/" + tc.model
			m, err := gw.svc.GetModel(t.Context(), fullName)
			require.NoError(t, err)

			resolved, err := gw.svc.Resolve(t.Context(), m)
			require.NoError(t, err)

			require.NotNil(t, resolved.ContextWindow.Value)
			assert.Equal(t, int64(1_048_576), *resolved.ContextWindow.Value)
			assert.Equal(t, modelgateway.SourceGoogleAIUltra, resolved.ContextWindow.Source)

			require.NotNil(t, resolved.MaxOutput.Value)
			assert.Equal(t, int64(65_536), *resolved.MaxOutput.Value)

			require.NotNil(t, resolved.Reasoning.Value)
			assert.True(t, *resolved.Reasoning.Value)

			require.NotNil(t, resolved.Input.Value)
			assert.Equal(t, []string{modelgateway.InputText, modelgateway.InputImage}, *resolved.Input.Value)

			require.NotNil(t, resolved.Efforts.Value)
			assert.Equal(t, tc.efforts, *resolved.Efforts.Value)

			require.NotNil(t, resolved.Price)
			require.NotNil(t, resolved.Price.Input)
			require.NotNil(t, resolved.Price.Output)
			assert.Zero(t, *resolved.Price.Input)
			assert.Zero(t, *resolved.Price.Output)
			assert.Equal(t, modelgateway.PriceFreeProvider, resolved.PriceSource)
		})
	}
}

func postChat(t *testing.T, gw chatGateway, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(body),
	)
	req.Header.Set("Authorization", "Bearer "+gw.key)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	gw.mux.ServeHTTP(rec, req)

	return rec
}
