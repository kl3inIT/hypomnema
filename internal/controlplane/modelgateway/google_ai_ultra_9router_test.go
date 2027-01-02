// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package modelgateway_test

import (
	"context"
	"fmt"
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
