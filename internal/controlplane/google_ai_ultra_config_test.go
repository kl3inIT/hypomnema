package controlplane_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestLoadConfigReadsGoogleAIUltraEnvVars(t *testing.T) {
	t.Parallel()

	env := map[string]string{ //nolint:gosec // test fixture env map, not real credentials
		"HYPOMNEMA_DATABASE_PATH":                 t.TempDir() + "/test.db",
		"HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID":     "my-desktop-client.apps.googleusercontent.com",
		"HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET": "GOCSPX-my-secret",
		"HYPOMNEMA_GOOGLE_AI_ULTRA_USER_AGENT":    "hypomnema/2.0.0",
		"HYPOMNEMA_GOOGLE_AI_ULTRA_BASE_URL":      "https://example.invalid/v1beta",
	}

	cfg, err := controlplane.LoadConfig(func(k string) string { return env[k] })
	require.NoError(t, err)

	assert.Equal(t, "my-desktop-client.apps.googleusercontent.com", cfg.GoogleAIUltra.ClientID)
	assert.Equal(t, "GOCSPX-my-secret", cfg.GoogleAIUltra.ClientSecret)
	assert.Equal(t, "hypomnema/2.0.0", cfg.GoogleAIUltra.UserAgent)
	assert.Equal(t, "https://example.invalid/v1beta", cfg.GoogleAIUltraBaseURL)
}

func TestLoadConfigGoogleAIUltraBeginUsesDefaultOrEnv(t *testing.T) {
	t.Parallel()

	t.Run("no env set uses built-in client", func(t *testing.T) {
		t.Parallel()

		env := map[string]string{
			"HYPOMNEMA_DATABASE_PATH": t.TempDir() + "/test.db",
		}

		cfg, err := controlplane.LoadConfig(func(k string) string { return env[k] })
		require.NoError(t, err)

		v := subscription.NewGoogleAIUltra(cfg.GoogleAIUltra, platform.SystemClock{})
		attempt, err := v.Begin(t.Context())
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)
		assert.NotEmpty(t, authURL.Query().Get("client_id"))
		assert.True(t, strings.HasSuffix(authURL.Query().Get("client_id"), ".apps.googleusercontent.com"))
	})

	t.Run("env set overrides built-in client", func(t *testing.T) {
		t.Parallel()

		env := map[string]string{ //nolint:gosec // test fixture env map, not real credentials
			"HYPOMNEMA_DATABASE_PATH":                 t.TempDir() + "/test.db",
			"HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID":     "override-client.apps.googleusercontent.com",
			"HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET": "GOCSPX-override-secret",
		}

		cfg, err := controlplane.LoadConfig(func(k string) string { return env[k] })
		require.NoError(t, err)

		v := subscription.NewGoogleAIUltra(cfg.GoogleAIUltra, platform.SystemClock{})
		attempt, err := v.Begin(t.Context())
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)
		assert.Equal(t, "override-client.apps.googleusercontent.com", authURL.Query().Get("client_id"))
	})
}
