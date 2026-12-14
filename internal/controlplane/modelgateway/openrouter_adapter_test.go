package modelgateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agentconfig"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// newOpenRouterGateway serves the OpenRouter provider with one chat model, meta/muse-ember-1.1:free, under the
// key of the accounts fake (issue #2679), OpenRouter's catalog saying it is free.
func newOpenRouterGateway(t *testing.T, backend *httptest.Server, subs modelgateway.Subscriptions) chatGateway {
	t.Helper()

	g, _ := newOpenRouterGatewayOf(t, backend, subs, map[string]bool{"meta/muse-ember-1.1:free": true})

	return g
}

// newOpenRouterGatewayOf serves the OpenRouter provider with the models of catalog, each free as catalog says
// (OpenRouter's list read, issue #2684), and returns the provider store too.
func newOpenRouterGatewayOf(
	t *testing.T, backend *httptest.Server, subs modelgateway.Subscriptions, catalog map[string]bool,
) (chatGateway, *orchestration.Service) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	models := make([]string, 0, len(catalog))
	for name := range catalog {
		models = append(models, name)
	}

	slices.Sort(models)

	_, err = orch.Profiles().ApplyProvider(t.Context(), "",
		"name: openrouter\nkind: openrouter\nmodels: ["+strings.Join(models, ", ")+"]\n")
	require.NoError(t, err)

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
				FreeModelsOnly: p.FreeModelsOnly,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			providers, err := orch.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(providers))
			for _, p := range providers {
				out = append(out, modelgateway.ProviderInfo{
					Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
					FreeModelsOnly: p.FreeModelsOnly,
				})
			}

			return out, nil
		}).
		WithOpenRouterFree(func(_ context.Context, model string) (free, known bool) {
			free, known = catalog[model]

			return free, known
		})

	_, key, err := svc.AddKey(t.Context(), "pi", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{Subscriptions: subs, OpenRouterBaseURL: backend.URL + "/api/v1"})
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}, orch
}

// openRouterProvider is a fake OpenRouter that records each chat request on its API root and answers with handle.
func openRouterProvider(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()

	got := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/chat/completions" || r.Method != http.MethodPost {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)

			return
		}

		got.add(r)
		handle(w, r)
	}))
	t.Cleanup(srv.Close)

	return srv, got
}

const askOpenRouter = `{"model":"openrouter/meta/muse-ember-1.1:free","messages":[{"role":"user","content":"hi"}],` +
	`"stream":true}`

// Scenario (issue #2679): an omp worker asks OpenRouter's free chat model through the gateway. The body passes on
// with the model's upstream name under the OpenRouter key, a streamed tool call comes back as OpenAI's chunks, and
// the request costs nothing.
func TestOpenRouterServesAChatModelWithToolCalls(t *testing.T) {
	t.Parallel()

	srv, got := openRouterProvider(t, stream(
		event(`{"id":"gen-1","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,`+
			`"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`),
		event(`{"id":"gen-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,`+
			`"function":{"arguments":"\"README.md\"}"}}]},"finish_reason":"tool_calls"}]}`),
		event(`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":18,"total_tokens":138,"cost":0}}`),
		event("[DONE]"),
	))
	g := newOpenRouterGateway(t, srv, &accounts{})

	status, _, body := g.call(t, g.key, askOpenRouter)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"tool_calls"`)
	assert.Contains(t, body, `"read"`)

	header, sent := got.last(t)
	assert.Equal(t, "Bearer access-0", header.Get("Authorization"))
	assert.Contains(t, sent, `"model":"meta/muse-ember-1.1:free"`)

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/meta/muse-ember-1.1:free", u.Model)
	assert.Equal(t, "meta/muse-ember-1.1:free", u.UpstreamModel)
	require.NotNil(t, u.CostMicros)
	assert.Zero(t, *u.CostMicros)
	assert.EqualValues(t, 120, u.Tokens.Prompt)
	assert.EqualValues(t, 18, u.Tokens.Completion)
}

// Scenario (issue #2684): while the OpenRouter provider serves free models only, as it does by default, a request
// for a model OpenRouter's catalog prices is refused before it reaches OpenRouter, as a model no account serves;
// with the option off the same request reaches OpenRouter.
func TestAPaidOpenRouterModelIsRefusedWhileFreeModelsOnlyIsOn(t *testing.T) {
	t.Parallel()

	srv, got := openRouterProvider(t, plain(http.StatusOK,
		`{"id":"gen-1","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	g, orch := newOpenRouterGatewayOf(t, srv, &accounts{},
		map[string]bool{"meta/muse-ember-1.1:free": true, "vendor/paid": false})

	const askPaid = `{"model":"openrouter/vendor/paid","messages":[{"role":"user","content":"hi"}]}`

	status, _, body := g.call(t, g.key, askPaid)
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Contains(t, body, `"code":"model_not_served"`)
	assert.Zero(t, got.calls(), "OpenRouter is not asked")

	_, err := orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	status, _, body = g.call(t, g.key, askPaid)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, got.calls())
}

// Scenario (review of PR #2686): a request for a free model names a paid one among OpenRouter's fallback models
// (the request's models field, openrouter.ai/docs/guides/routing/model-fallbacks), which OpenRouter would bill when
// it falls back. While the provider serves free models only it is refused before OpenRouter is asked; free fallbacks
// pass on, and with the option off so does the paid one.
func TestAPaidOpenRouterFallbackModelIsRefusedWhileFreeModelsOnlyIsOn(t *testing.T) {
	t.Parallel()

	srv, got := openRouterProvider(t, plain(http.StatusOK,
		`{"id":"gen-1","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	g, orch := newOpenRouterGatewayOf(t, srv, &accounts{}, map[string]bool{
		"meta/muse-ember-1.1:free": true, "vendor/other:free": true, "vendor/paid": false,
	})

	const askWithPaidFallback = `{"model":"openrouter/meta/muse-ember-1.1:free",` +
		`"models":["vendor/other:free","vendor/paid"],"messages":[{"role":"user","content":"hi"}]}`

	status, _, body := g.call(t, g.key, askWithPaidFallback)
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Contains(t, body, `"code":"model_not_served"`)
	assert.Zero(t, got.calls(), "OpenRouter is not asked")

	status, _, body = g.call(t, g.key, `{"model":"openrouter/meta/muse-ember-1.1:free",`+
		`"models":["vendor/other:free"],"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)
	_, sent := got.last(t)
	assert.Contains(t, sent, `"models":["vendor/other:free"]`)

	_, err := orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	status, _, body = g.call(t, g.key, askWithPaidFallback)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 2, got.calls())
}

// Scenario (issue #2684): OpenRouter's catalog says a ":free" variant is not free (is_free false). With the option
// off it is served, and its usage is not counted at 0 on the strength of its name.
func TestAnOpenRouterModelTheCatalogPricesIsNotFreeByItsName(t *testing.T) {
	t.Parallel()

	srv, _ := openRouterProvider(t, plain(http.StatusOK,
		`{"id":"gen-1","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	g, orch := newOpenRouterGatewayOf(t, srv, &accounts{}, map[string]bool{"meta/muse-ember-1.1:free": false})

	_, err := orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	status, _, body := g.call(t, g.key,
		`{"model":"openrouter/meta/muse-ember-1.1:free","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)

	u := g.lastUsage(t)
	assert.Nil(t, u.CostMicros, "not priced 0 by its name")
}

// Scenario (issue #2679): OpenRouter answers 429 with the moment its rate limit starts again. The model rests until
// then, and a second request for it is answered without asking OpenRouter again.
func TestOpenRouterRestsAModelUntilItsRateLimitResets(t *testing.T) {
	t.Parallel()

	reset := time.Now().Add(90 * time.Second).Unix()
	calls := 0
	srv, _ := openRouterProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(reset))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Rate limit exceeded"}}`))
	})
	g := newOpenRouterGateway(t, srv, &accounts{})

	status, _, body := g.call(t, g.key, askOpenRouter)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	require.Equal(t, 1, calls)

	status, header, body := g.call(t, g.key, askOpenRouter)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 1, calls, "the second request is not sent to OpenRouter")
	assert.NotEmpty(t, header.Get("Retry-After"))
}

// Scenario (review of PR #2682): the free models' daily quota is spent at 16:00 UTC and OpenRouter names midnight
// as its reset, eight hours on. The model rests until that moment, not for the two hours other providers' resets
// are cut to, so the gateway does not ask OpenRouter again before the quota is back.
func TestOpenRouterRestsAModelUntilItsDailyQuotaResets(t *testing.T) {
	t.Parallel()

	reset := time.Now().Add(8 * time.Hour)
	calls := 0
	srv, _ := openRouterProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Limit", "1000")
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(reset.UnixMilli()))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Rate limit exceeded: free-models-per-day"}}`))
	})
	g := newOpenRouterGateway(t, srv, &accounts{})

	status, _, body := g.call(t, g.key, askOpenRouter)
	require.Equal(t, http.StatusTooManyRequests, status, body)

	status, header, body := g.call(t, g.key, askOpenRouter)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 1, calls, "the second request is not sent to OpenRouter")

	after, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err, header.Get("Retry-After"))
	assert.Greater(t, after, int((7*time.Hour + 59*time.Minute).Seconds()), "the rest lasts until the daily reset")
}

// Scenario (issue #2683): OpenRouter answers 429 with both Retry-After and X-RateLimit-Reset naming different times.
// The model rests until the later of the two, whether X-RateLimit-Reset is later (e.g. daily reset vs short
// Retry-After) or Retry-After is later (OmniRoute openrouterFreeWindow.ts:207-215).
func TestOpenRouter429TakesLaterOfRetryAfterAndRateLimitReset(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		retryAfter string
		resetIn    time.Duration
		minWait    time.Duration
	}{
		{
			name:       "X-RateLimit-Reset later than Retry-After",
			retryAfter: "60",
			resetIn:    8 * time.Hour,
			minWait:    7*time.Hour + 59*time.Minute,
		},
		{
			name:       "Retry-After later than X-RateLimit-Reset",
			retryAfter: "3600",
			resetIn:    60 * time.Second,
			minWait:    59 * time.Minute,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reset := time.Now().Add(tc.resetIn)
			calls := 0
			srv, _ := openRouterProvider(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++

				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", tc.retryAfter)
				w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(reset.UnixMilli()))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Rate limit exceeded"}}`))
			})
			g := newOpenRouterGateway(t, srv, &accounts{})

			status, _, body := g.call(t, g.key, askOpenRouter)
			require.Equal(t, http.StatusTooManyRequests, status, body)
			require.Equal(t, 1, calls)

			status, header, body := g.call(t, g.key, askOpenRouter)
			require.Equal(t, http.StatusTooManyRequests, status, body)
			assert.Equal(t, 1, calls, "the second request is not sent to OpenRouter")

			after, err := strconv.Atoi(header.Get("Retry-After"))
			require.NoError(t, err, header.Get("Retry-After"))
			assert.Greater(t, after, int(tc.minWait.Seconds()), "the rest lasts until the later reset")
		})
	}
}

// Scenario (issues #2688, #2707): an alias whose targets are all paid OpenRouter models is created while "free models
// only" is off, then the option is turned on. The owner's list (ListModels) keeps the alias and marks it
// HiddenByFreeModelsOnly, while the worker/caller list (ModelsFor / GET /v1/models) hides it; an alias with at least
// one served target stays unmarked and served; turning the option off clears the mark.
func TestGatewayMarksAliasWhoseOpenRouterTargetsAreAllPaidWhenFreeOnlyIsOn(t *testing.T) {
	t.Parallel()

	srv, _ := openRouterProvider(t, plain(http.StatusOK, `{}`))
	g, orch := newOpenRouterGatewayOf(t, srv, &accounts{},
		map[string]bool{"meta/muse-ember-1.1:free": true, "vendor/paid": false, "vendor/paid-2": false})

	_, err := orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	_, err = g.svc.ApplyModel(t.Context(), "name: paid-alias\ncapability: chat\ntargets:\n"+
		"  - provider: openrouter\n    model: vendor/paid\n"+
		"  - provider: openrouter\n    model: vendor/paid-2\n")
	require.NoError(t, err)

	_, err = g.svc.ApplyModel(t.Context(), "name: mixed-alias\ncapability: chat\ntargets:\n"+
		"  - provider: openrouter\n    model: vendor/paid\n"+
		"  - provider: openrouter\n    model: meta/muse-ember-1.1:free\n")
	require.NoError(t, err)

	find := func(models []modelgateway.Model, name string) (modelgateway.Model, bool) {
		for _, m := range models {
			if m.Name == name {
				return m, true
			}
		}

		return modelgateway.Model{}, false
	}

	listed, err := g.svc.ListModels(t.Context())
	require.NoError(t, err)
	paid, ok := find(listed, "paid-alias")
	require.True(t, ok, "listed while free-models-only is off")
	assert.False(t, paid.HiddenByFreeModelsOnly)
	mixed, ok := find(listed, "mixed-alias")
	require.True(t, ok)
	assert.False(t, mixed.HiddenByFreeModelsOnly)

	_, err = orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", true)
	require.NoError(t, err)

	listed, err = g.svc.ListModels(t.Context())
	require.NoError(t, err)
	paid, ok = find(listed, "paid-alias")
	require.True(t, ok, "kept in the owner's list when every target is refused by free-only OpenRouter")
	assert.True(t, paid.HiddenByFreeModelsOnly, "marked hidden by free-only mode")
	mixed, ok = find(listed, "mixed-alias")
	require.True(t, ok, "kept when at least one target is served")
	assert.False(t, mixed.HiddenByFreeModelsOnly, "not marked when at least one target is served")

	forKey, err := g.svc.ModelsFor(t.Context(), modelgateway.Key{Models: []string{modelgateway.AllModels}})
	require.NoError(t, err)
	_, ok = find(forKey, "paid-alias")
	assert.False(t, ok, "omitted from worker/caller list when every target is refused by free-only OpenRouter")
	_, ok = find(forKey, "mixed-alias")
	assert.True(t, ok)

	_, err = orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	listed, err = g.svc.ListModels(t.Context())
	require.NoError(t, err)
	paid, ok = find(listed, "paid-alias")
	require.True(t, ok, "still listed when free-models-only is off")
	assert.False(t, paid.HiddenByFreeModelsOnly, "mark cleared when free-models-only is off")
}

// Scenario (issue #2679): the gateway lists the provider's chat models as openrouter/<model>, as it lists a
// subscription's.
func TestOpenRouterListsItsChatModels(t *testing.T) {
	t.Parallel()

	srv, _ := openRouterProvider(t, plain(http.StatusOK, `{}`))
	g := newOpenRouterGateway(t, srv, &accounts{})

	models, err := g.svc.ListModels(t.Context())
	require.NoError(t, err)

	found := false
	for _, m := range models {
		if m.Name == "openrouter/meta/muse-ember-1.1:free" {
			found = true
			require.Len(t, m.Targets, 1)
			assert.Equal(t, "openrouter", m.Targets[0].Provider)
			assert.Equal(t, "meta/muse-ember-1.1:free", m.Targets[0].UpstreamModel)
		}
	}
	assert.True(t, found, "the OpenRouter model is listed: %v", models)
}

// Scenario (issue #2572): OpenRouter supports prompt_cache_options
// (https://openrouter.ai/docs/features/prompt-caching#disabling-prompt-caching), so a caller's
// prompt_cache_options reaches OpenRouter intact instead of being stripped as for upstreams that do not support it.
func TestOpenRouterForwardsPromptCacheOptions(t *testing.T) {
	t.Parallel()

	srv, got := openRouterProvider(t, plain(http.StatusOK, answer))
	g := newOpenRouterGateway(t, srv, &accounts{})

	status, _, body := g.call(t, g.key,
		`{"model":"openrouter/meta/muse-ember-1.1:free","prompt_cache_options":{"mode":"explicit"},`+
			`"messages":[{"role":"user","content":"summarize"}]}`)
	require.Equal(t, http.StatusOK, status, body)

	_, sent := got.last(t)
	var request map[string]any
	require.NoError(t, json.Unmarshal([]byte(sent), &request))
	assert.Equal(t, map[string]any{"mode": "explicit"}, request["prompt_cache_options"],
		"OpenRouter receives the caller's prompt_cache_options")
}

// Scenario (review of PR #2686): the provider's stored list still holds a paid model, as one synced before the
// option existed or before the option was turned on again does until the next sync of OpenRouter's catalog. While
// the option is on the gateway does not list it, nor a model the catalog does not name, as it would refuse them;
// with the option off it lists every one.
func TestAFreeModelsOnlyOpenRouterProviderListsOnlyFreeModelsBeforeItsListIsSynced(t *testing.T) {
	t.Parallel()

	srv, _ := openRouterProvider(t, plain(http.StatusOK, `{}`))
	g, orch := newOpenRouterGatewayOf(t, srv, &accounts{},
		map[string]bool{"meta/muse-ember-1.1:free": true, "vendor/paid": false})
	_, err := orch.Profiles().ApplyProvider(t.Context(), "",
		"name: openrouter\nkind: openrouter\nmodels: [meta/muse-ember-1.1:free, vendor/paid, vendor/unknown]\n")
	require.NoError(t, err)

	listed := func() []string {
		t.Helper()

		models, err := g.svc.ModelsFor(t.Context(), modelgateway.Key{Models: []string{modelgateway.AllModels}})
		require.NoError(t, err)

		var names []string
		for _, m := range models {
			if strings.HasPrefix(m.Name, "openrouter/") {
				names = append(names, m.Name)
			}
		}

		return names
	}

	assert.Equal(t, []string{"openrouter/meta/muse-ember-1.1:free"}, listed())

	_, err = orch.Profiles().SetFreeModelsOnly(t.Context(), "openrouter", false)
	require.NoError(t, err)

	assert.Equal(t, []string{"openrouter/meta/muse-ember-1.1:free", "openrouter/vendor/paid",
		"openrouter/vendor/unknown"}, listed())
}

// Scenario (issue #2679): an omp worker runs on an OpenRouter free chat model through this gateway, with a tool
// call. Its first turn names openrouter/meta/muse-ember-1.1:free, carries its tools, and reaches OpenRouter as
// meta/muse-ember-1.1:free under the account's key; OpenRouter answers with a call of omp's read tool on a file
// of the worktree; omp reads it and sends the file back as the tool's result, and OpenRouter's text answer ends
// the turn. With HYPOMNEMA_TEST_OMP naming a real omp binary (omp 19.5.1) the turn is omp's own; without one omp
// is not run.
func TestOmpWorkerReachesOpenRouterThroughTheGateway(t *testing.T) {
	t.Parallel()

	omp := os.Getenv("HYPOMNEMA_TEST_OMP")
	if omp == "" {
		t.Skip("set HYPOMNEMA_TEST_OMP to a real omp binary to run its turn through the gateway")
	}

	cli, err := exec.LookPath(omp)
	require.NoError(t, err)
	cli, err = filepath.Abs(cli)
	require.NoError(t, err)

	const note = "the note says plum-4721"

	callRead := stream(
		event(`{"id":"gen-1","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,`+
			`"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`),
		event(`{"id":"gen-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,`+
			`"function":{"arguments":"\"note.txt\"}"}}]},"finish_reason":"tool_calls"}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18}}`),
		event("[DONE]"),
	)
	answer := stream(
		event(`{"id":"gen-2","choices":[{"index":0,"delta":{"content":"plum-4721"},"finish_reason":null}]}`),
		event(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":30,"completion_tokens":4,"total_tokens":34}}`),
		event("[DONE]"),
	)

	var got *seen

	srv, got := openRouterProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, body := got.last(t)
		if toolResult(t, body) == "" {
			callRead(w, r)

			return
		}

		answer(w, r)
	})
	g := newOpenRouterGateway(t, srv, &accounts{})

	gateway := httptest.NewServer(g.mux)
	t.Cleanup(gateway.Close)

	dir := t.TempDir()
	agent := filepath.Join(dir, "agent")
	work := filepath.Join(dir, "work")
	require.NoError(t, os.MkdirAll(agent, 0o750))
	require.NoError(t, os.MkdirAll(work, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(work, "note.txt"), []byte(note+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(agent, "models.yml"), []byte(agentconfig.OmpModels(
		agentconfig.Gateway{URL: gateway.URL + "/v1", Key: g.key, Model: "openrouter/meta/muse-ember-1.1:free"},
	)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(agent, "config.yml"),
		[]byte("web_search:\n  enabled: false\ngenerate_image:\n  enabled: false\n"), 0o600))

	const prompt = "read note.txt and say what it says"

	cmd := exec.CommandContext(t.Context(), cli, "-p", prompt, //nolint:gosec // cli is the operator-named omp binary
		"--model", "hypomnema/openrouter/meta/muse-ember-1.1:free",
		"--offline", "--no-skills", "--no-extensions", "--no-rules", "--no-context-files", "--no-title")
	cmd.Dir = work
	cmd.Env = append(os.Environ(),
		"PI_CODING_AGENT_DIR="+agent, "PI_NO_PTY=1", "HOME="+dir, "XDG_CACHE_HOME="+filepath.Join(dir, "cache"))

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "plum-4721", string(out))

	got.mu.Lock()
	defer got.mu.Unlock()

	require.Len(t, got.bodies, 2, "a turn with the tool call, then one with its result: %v", got.bodies)

	for i, body := range got.bodies {
		var sent map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &sent))

		tools, _ := sent["tools"].([]any)
		assert.NotEmpty(t, tools, "turn %d carries omp's tools", i)
		assert.Equal(t, "meta/muse-ember-1.1:free", sent["model"])
		assert.Equal(t, "Bearer access-0", got.headers[i].Get("Authorization"))
	}

	assert.Contains(t, toolResult(t, got.bodies[1]), note, "omp sends the file it read back as call_1's result")
}

// toolResult is the content of the message that answers tool call call_1 in a chat request; "" when there is none.
func toolResult(t *testing.T, body string) string {
	t.Helper()

	var sent struct {
		Messages []struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"tool_call_id"`
			Content    json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &sent))

	for _, m := range sent.Messages {
		if m.Role == "tool" && m.ToolCallID == "call_1" {
			return string(m.Content)
		}
	}

	return ""
}
