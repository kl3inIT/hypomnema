// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package modelgateway_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// TestGoogleAIUltra9RouterDefaultUAAndUpfrontError pins 9router-go's executor
// defaults (internal/proxy/executor/google_ai_plan.go:43,112-122,1310-1318 at
// 9939a93f): default User-Agent is opencode/2.5.1, no forbidden headers are
// sent, and an upfront SSE error with PERMISSION_DENIED returns HTTP 403.
func TestGoogleAIUltra9RouterDefaultUAAndUpfrontError(t *testing.T) {
	t.Parallel()

	var seenHeader http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeader = r.Header.Clone()
		writeUltraSSE(w, `{"event_type":"error","error":{"code":"PERMISSION_DENIED","message":"not eligible"}}`)
	}))
	defer backend.Close()

	clock := ultraClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	subs := newUltraAccounts("acc-ultra-1")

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
	// GoogleAIUltraUserAgent intentionally empty to verify the default UA.
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{
			Subscriptions:        subs,
			GoogleAIUltraBaseURL: backend.URL + "/v1beta",
		})
	server.Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"ultra-hydrogen","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	assert.Equal(t, "opencode/2.5.1", seenHeader.Get("User-Agent"))
	assert.Empty(t, seenHeader.Get("X-Goog-Api-Key"))
	assert.Empty(t, seenHeader.Get("X-Goog-User-Project"))
	assert.Empty(t, seenHeader.Get("DPoP"))
	assert.Equal(t, http.StatusForbidden, rec.Code,
		"upfront PERMISSION_DENIED error event must return HTTP 403, got %d: %s", rec.Code, rec.Body.String())
}

// TestGoogleAIUltra9RouterExhaustedPropagationAndZeroQuotaStatuses pins
// 9router-go's HTTP statuses for exhausted 403 permission propagation (503) and
// 429 zero-quota unavailable (400)
// (internal/proxy/executor/google_ai_plan.go:1136-1138,1153-1156 at 9939a93f).
func TestGoogleAIUltra9RouterExhaustedPropagationAndZeroQuotaStatuses(t *testing.T) {
	t.Parallel()

	t.Run("zero quota 429 returns 400", func(t *testing.T) {
		t.Parallel()
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w,
				`{"error":{"code":429,"message":"Quota exceeded","details":[{"@type":`+
					`"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerDay","quotaValue":"0"}]}]}}`)
		}))
		defer backend.Close()

		clock := ultraClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
		gw := newGoogleAIUltraGateway(t, clock, backend, newUltraAccounts("acc-u1"))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"ultra-hydrogen","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+gw.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		gw.mux.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "isn't available on the Google AI Ultra plan")
	})

	t.Run("exhausted permission propagation 403 returns 503", func(t *testing.T) {
		t.Parallel()
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w,
				`{"error":{"code":403,"message":"Propagation of the new permission may take a few minutes"}}`)
		}))
		defer backend.Close()

		clock := ultraClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
		gw := newGoogleAIUltraGateway(t, clock, backend, newUltraAccounts("acc-u2"))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"ultra-hydrogen","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+gw.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		gw.mux.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Contains(t, rec.Body.String(), "still enabling the Google AI Ultra plan")
	})
}

// TestGoogleAIUltra9RouterFlashLiteLatestCapabilities pins 9router-go's
// gemini-flash-lite-latest catalog entry and capabilities
// (internal/providers/registry_models.go:166-167, caps_tables.go:701-719 at 3954d169).
func TestGoogleAIUltra9RouterFlashLiteLatestCapabilities(t *testing.T) {
	t.Parallel()

	clock := ultraClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	gw := newGoogleAIUltraGateway(t, clock, backend, newUltraAccounts("acc-u3"))

	m, err := gw.svc.GetModel(t.Context(), "google-ai-ultra-subscription/gemini-flash-lite-latest")
	require.NoError(t, err)
	resolved, err := gw.svc.Resolve(t.Context(), m)
	require.NoError(t, err)
	require.NotNil(t, resolved.ContextWindow.Value)
	assert.Equal(t, int64(1_048_576), *resolved.ContextWindow.Value)
	assert.Equal(t, modelgateway.SourceGoogleAIUltra, resolved.ContextWindow.Source)
	require.NotNil(t, resolved.MaxOutput.Value)
	assert.Equal(t, int64(65_536), *resolved.MaxOutput.Value)
	assert.Equal(t, modelgateway.SourceGoogleAIUltra, resolved.MaxOutput.Source)
	require.NotNil(t, resolved.Reasoning.Value)
	assert.True(t, *resolved.Reasoning.Value)
	require.NotNil(t, resolved.Efforts.Value)
	assert.Equal(t, []string{"minimal", "low", "medium", "high"}, *resolved.Efforts.Value)
}
