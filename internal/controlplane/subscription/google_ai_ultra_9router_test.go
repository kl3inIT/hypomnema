// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package subscription_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// TestGoogleAIUltra9RouterSignInAlwaysConsentsAndDerivesNonce pins 9router-go's
// authorize contract (internal/handlers/oauth/google_ai_plan.go:103-140 at
// 9939a93f): fresh consent is always requested (Google issues a refresh token
// only with prompt=consent), the OIDC nonce is derived deterministically from
// the PKCE challenge, and ClientSecret is optional.
func TestGoogleAIUltra9RouterSignInAlwaysConsentsAndDerivesNonce(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID: ultraTestClientID,
		// ClientSecret intentionally empty: 9router-go requires only ClientID.
	}, clock)

	attempt, err := vendor.Begin(t.Context())
	require.NoError(t, err)

	parsed, err := url.Parse(attempt.URL)
	require.NoError(t, err)
	q := parsed.Query()

	assert.Equal(t, "offline", q.Get("access_type"))
	assert.Equal(t, "consent", q.Get("prompt"), "fresh consent is always required so Google issues a refresh token")
	assert.Equal(t, "S256", q.Get("code_challenge_method"))

	challenge := q.Get("code_challenge")
	require.NotEmpty(t, challenge)

	sum := sha256.Sum256([]byte("nonce:" + challenge))
	wantNonce := base64.RawURLEncoding.EncodeToString(sum[:])
	assert.Equal(t, wantNonce, q.Get("nonce"), "OIDC nonce must be base64url(sha256(\"nonce:\"+challenge))")
}

// TestGoogleAIUltra9RouterSignInVerificationRefresh pins 9router-go's 39dbe3ac
// sign-in hardening (internal/handlers/oauth/google_ai_plan.go:221-259 at
// 9939a93f): immediately after code exchange, one DPoP-bound refresh runs
// before saving so a bad key binding fails at sign-in and the stored token set
// carries the refreshed access token, rotated refresh token, and dpop_nonce.
func TestGoogleAIUltra9RouterSignInVerificationRefresh(t *testing.T) {
	t.Parallel()

	var (
		forms  []url.Values
		proofs []string
	)

	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		forms = append(forms, r.PostForm)
		proofs = append(proofs, r.Header.Get("DPoP"))

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("DPoP-Nonce", "endpoint-nonce")

		if r.PostForm.Get("grant_type") == "refresh_token" {
			_, _ = w.Write([]byte(
				`{"access_token":"verified-access","refresh_token":"rotated-refresh","expires_in":3600,"scope":"` +
					subscription.GoogleAIUltraQuotaScope + `"}`,
			))
			return
		}

		challengeSum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
		nonceSum := sha256.Sum256([]byte("nonce:" + challenge))
		nonce := base64.RawURLEncoding.EncodeToString(nonceSum[:])

		idToken := makeUnsignedTestJWT(t, map[string]any{
			"iss":   "https://accounts.google.com",
			"aud":   ultraTestClientID,
			"sub":   "google-user-123",
			"email": "ultra@example.com",
			"exp":   time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC).Unix(),
			"nonce": nonce,
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "exchange-access",
			"refresh_token": "exchange-refresh",
			"id_token":      idToken,
			"scope":         "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			"expires_in":    3600,
		})
	}))
	defer google.Close()

	w := newUltraWorld(t, subscription.GoogleAIUltraOptions{
		ClientID: ultraTestClientID,
		TokenURL: google.URL + "/token",
	})
	w.clock.now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	attempt, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
	require.NoError(t, err)

	parsed, err := url.Parse(attempt.URL)
	require.NoError(t, err)
	q := parsed.Query()

	pasted := q.Get("redirect_uri") + "?code=auth-code-xyz&state=" + q.Get("state")
	acct, err := w.subs.Complete(t.Context(), attempt, pasted, "Ultra")
	require.NoError(t, err)

	require.Len(t, forms, 2, "sign-in must make two token requests: authorization_code exchange then verification refresh")
	assert.Equal(t, "authorization_code", forms[0].Get("grant_type"))
	assert.Empty(t, forms[0].Get("client_secret"), "empty client_secret must be omitted from form")
	assert.Equal(t, "refresh_token", forms[1].Get("grant_type"))
	assert.Equal(t, "exchange-refresh", forms[1].Get("refresh_token"))
	assert.NotEmpty(t, proofs[0])
	assert.NotEmpty(t, proofs[1])

	name, ok := vault.NameFromRef(acct.SecretRef)
	require.True(t, ok)
	opened, err := w.vault.Open(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, "verified-access", opened.Payload[vault.KeyAccessToken])
	assert.Equal(t, "rotated-refresh", opened.Payload[vault.KeyRefreshToken])
	assert.Equal(t, "endpoint-nonce", opened.Payload[vault.KeyDPoPNonce])
	assert.NotEmpty(t, opened.Payload[vault.KeyDPoPKey])
}

// TestGoogleAIUltra9RouterRefreshNonceUnchangedAndExpiresIn pins 9router-go's
// refresh guards (internal/proxy/oauth/google_ai_plan.go:120,147-150 at
// 9939a93f): do not retry use_dpop_nonce when the endpoint returns the same
// nonce already sent, and reject a 200 answer with expires_in <= 0.
func TestGoogleAIUltra9RouterRefreshNonceUnchangedAndExpiresIn(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	_, privJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)
	rawKey, err := subscription.MarshalDPoPPrivateJWK(privJWK)
	require.NoError(t, err)

	t.Run("same nonce does not retry", func(t *testing.T) {
		t.Parallel()
		calls := 0
		google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("DPoP-Nonce", "same-nonce")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"use_dpop_nonce"}`))
		}))
		defer google.Close()

		vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID: ultraTestClientID,
			TokenURL: google.URL + "/token",
		}, clock)

		_, err := vendor.Refresh(t.Context(), vault.Payload{
			vault.KeyRefreshToken: "rt-1",
			vault.KeyDPoPKey:      rawKey,
			vault.KeyDPoPNonce:    "same-nonce",
		})
		require.Error(t, err)
		assert.Equal(t, 1, calls, "must not retry use_dpop_nonce when returned nonce equals current nonce")
	})

	t.Run("zero expires_in rejected", func(t *testing.T) {
		t.Parallel()
		google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":0}`))
		}))
		defer google.Close()

		vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID: ultraTestClientID,
			TokenURL: google.URL + "/token",
		}, clock)

		_, err := vendor.Refresh(t.Context(), vault.Payload{
			vault.KeyRefreshToken: "rt-2",
			vault.KeyDPoPKey:      rawKey,
		})
		require.Error(t, err, "a 200 refresh response with expires_in <= 0 must be rejected")
	})
}

// TestGoogleAIUltra9RouterUsageCatalogStringPercentAndErrors pins 9router-go's
// plan usage behavior (internal/handlers/dashboard/usage_google_ai_plan.go at
// 3954d169): 5 models including gemini-flash-lite-latest, opencode/2.5.1
// default User-Agent, string remainingPercentage parsing, and 401/403 messages.
func TestGoogleAIUltra9RouterUsageCatalogStringPercentAndErrors(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}

	t.Run("5 models, default UA opencode/2.5.1, string remainingPercentage", func(t *testing.T) {
		t.Parallel()

		var seenUA string
		google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenUA = r.Header.Get("User-Agent")
			if strings.HasSuffix(r.URL.Path, "/gemini-flash-lite-latest:getUsagePerUserQuota") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(
					`{"quotaItems":[{"type":"TOKENS","remainingPercentage":"75","resetTime":"2026-12-31T00:00:00Z"}]}`,
				))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer google.Close()

		vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID:     ultraTestClientID,
			UsageBaseURL: google.URL,
		}, clock)

		models, err := vendor.Models(t.Context(), subscription.Token{AccessToken: "tok"})
		require.NoError(t, err)
		assert.Equal(t, "opencode/2.5.1", seenUA)

		byName := make(map[string]subscription.ServedModel, len(models))
		for _, m := range models {
			byName[m.Name] = m
		}
		require.Contains(t, byName, "gemini-flash-lite-latest", "catalog must include gemini-flash-lite-latest")
		assert.InDelta(t, 0.75, byName["gemini-flash-lite-latest"].Remaining, 1e-9, "string remainingPercentage must parse")
	})

	t.Run("Limits reports 401 and 403 distinctly", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			status int
			want   string
		}{
			{http.StatusUnauthorized, "authentication failed: reconnect the account"},
			{http.StatusForbidden, "doesn't have an eligible Google AI Ultra plan"},
		} {
			google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
				ClientID:     ultraTestClientID,
				UsageBaseURL: google.URL,
			}, clock)
			_, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "tok"})
			google.Close()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		}
	})
}

// TestGoogleAIUltra9RouterDPoPVerifyProof pins 9router-go's VerifyProof helper
// (internal/proxy/oauth/dpop.go:252-268, dpop_test.go:77-79,122-125 at 9939a93f).
func TestGoogleAIUltra9RouterDPoPVerifyProof(t *testing.T) {
	t.Parallel()

	key, privJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)

	proof, err := subscription.SignDPoPProof(key, subscription.DPoPClaims{
		HTM:   http.MethodPost,
		HTU:   "https://oauth2.googleapis.com/token",
		JTI:   "jti-verify",
		IAT:   1700000000,
		Nonce: "nonce-1",
	})
	require.NoError(t, err)
	require.NoError(t, key.VerifyProof(proof))

	raw, err := subscription.MarshalDPoPPrivateJWK(privJWK)
	require.NoError(t, err)
	reloaded, err := subscription.ParseDPoPPrivateJWK(raw)
	require.NoError(t, err)
	require.NoError(t, reloaded.VerifyProof(proof))

	other, _, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)
	require.Error(t, other.VerifyProof(proof))
	require.Error(t, key.VerifyProof("not.a.valid.jwt"))
}
