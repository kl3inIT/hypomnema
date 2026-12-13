package subscription_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: the owner adds an OpenRouter API key as an account (issue #1216), as an OpenCode Go key is added: the
// gateway is given the key for the runtime openrouter, there is no sign-in to begin, and nothing to refresh
// (9Router providers/registry/openrouter.js authType apikey).
func TestAnOpenRouterKeyIsAnAccount(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	clock := &fakeClock{now: t0}
	orch := orchestration.New(db, clock, platform.NewID)
	secrets := vault.New(db, clock, platform.NewID, keys, orch.AccountsUsingSecretRef)
	vendor := subscription.NewOpenRouter()
	subs := subscription.New(orch, secrets, clock, slog.New(slog.DiscardHandler), vendor)

	name := func(id string) string { return "account-" + strings.ReplaceAll(strings.ToLower(id), "_", "-") }

	a, err := orch.AddTokenAccount(t.Context(), orchestration.OpenRouterRuntime, "main",
		func(id string) string { return vault.Ref(name(id)) })
	require.NoError(t, err)

	_, err = secrets.Create(t.Context(), vault.NewSecret{
		Name: name(a.ID), Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: "test-token"},
	})
	require.NoError(t, err)

	token, err := subs.Token(t.Context(), subscription.OpenRouterRuntime, "")
	require.NoError(t, err)
	assert.Equal(t, "test-token", token.AccessToken)
	assert.Equal(t, a.ID, token.AccountID)

	_, err = vendor.Begin(t.Context())
	require.ErrorContains(t, err, "accounts add openrouter")
}

// Scenario (issue #2679): OpenRouter's list names its chat models, its text-output ones served on chat, a variant
// ending ":free" free; an image-only model is not chat.
func TestOpenRouterListsItsChatModels(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/models", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":[
			{"id":"meta/muse-ember-1.1:free","name":"Meta: Muse Ember 1.1 (free)","context_length":131072,
			 "architecture":{"output_modalities":["text"]},"top_provider":{"max_completion_tokens":8192}},
			{"id":"vendor/painter","name":"Painter","context_length":4096,
			 "architecture":{"output_modalities":["image"]}},
			{"id":"vendor/plain","name":"Plain","context_length":8192}
		]}`))
	}))
	t.Cleanup(backend.Close)

	vendor := subscription.NewOpenRouterAt(backend.URL+"/api/v1", &fakeClock{now: t0})

	models, err := vendor.Models(t.Context(), subscription.Token{AccessToken: "test-token"})
	require.NoError(t, err)
	require.Len(t, models, 2)

	assert.Equal(t, "meta/muse-ember-1.1:free", models[0].Name)
	assert.True(t, models[0].Free)
	assert.Equal(t, int64(131072), models[0].Window)
	assert.Equal(t, int64(8192), models[0].Output)
	assert.Equal(t, subscription.WireChat, models[0].Wire)
	assert.Equal(t, "Meta: Muse Ember 1.1 (free)", models[0].DisplayName)

	assert.Equal(t, "vendor/plain", models[1].Name)
	assert.False(t, models[1].Free)
}

// Scenario (issue #2684): OpenRouter's list says which models are free by the one check (prices.CatalogFree): an
// explicit is_free false makes a ":free" variant paid, and a model priced 0 in and out is free whatever its id.
func TestOpenRouterSaysWhichModelsAreFreeByTheirRows(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"vendor/vetoed:free","is_free":false,"pricing":{"prompt":"0","completion":"0"}},
			{"id":"vendor/zero","pricing":{"prompt":"0","completion":"0","request":"0"}},
			{"id":"vendor/paid","pricing":{"prompt":"0.000001","completion":"0.000002"}}
		]}`))
	}))
	t.Cleanup(backend.Close)

	vendor := subscription.NewOpenRouterAt(backend.URL+"/api/v1", &fakeClock{now: t0})

	models, err := vendor.Models(t.Context(), subscription.Token{AccessToken: "test-token"})
	require.NoError(t, err)

	free := map[string]bool{}
	for _, m := range models {
		free[m.Name] = m.Free
	}

	assert.Equal(t, map[string]bool{"vendor/vetoed:free": false, "vendor/zero": true, "vendor/paid": false}, free)
}

// Scenario (issue #2679): an OpenRouter key's free models share a daily cap, shown as a window that starts again at
// midnight UTC.
func TestOpenRouterShowsItsFreeDailyRequests(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/key", r.URL.Path)
		_, _ = w.Write([]byte(`{"data":{"free_model_daily_requests":{"limit":50,"remaining":38,"used":12}}}`))
	}))
	t.Cleanup(backend.Close)

	now := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	vendor := subscription.NewOpenRouterAt(backend.URL+"/api/v1", &fakeClock{now: now})

	windows, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "test-token"})
	require.NoError(t, err)
	require.Len(t, windows, 1)
	assert.Equal(t, subscription.WindowDay, windows[0].Name)
	assert.InDelta(t, 24, windows[0].UsedPercent, 0.01)
	assert.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), windows[0].ResetsAt)
}

// A key whose answer names no free daily allowance has no window.
func TestOpenRouterWithoutAFreeAllowanceShowsNoWindow(t *testing.T) {
	t.Parallel()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"label":"test-token"}}`))
	}))
	t.Cleanup(backend.Close)

	vendor := subscription.NewOpenRouterAt(backend.URL+"/api/v1", &fakeClock{now: t0})

	_, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "test-token"})
	require.ErrorIs(t, err, subscription.ErrNoLimits)
}
