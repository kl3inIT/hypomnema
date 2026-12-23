// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package subscription_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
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

// TestGoogleAIUltra9RouterSignInConditionalConsentAndDerivesNonce pins
// conditional re-consent (decolua/9router google-ai-plan.js:65,77-80,94-102,
// issue #2546): an ordinary sign-in omits prompt and login_hint; a required or
// forced re-consent sets prompt=consent plus login_hint when email is known;
// the OIDC nonce is derived from the PKCE challenge; and ClientSecret is
// optional.
func TestGoogleAIUltra9RouterSignInConditionalConsentAndDerivesNonce(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID: ultraTestClientID,
		// ClientSecret intentionally empty: 9router-go requires only ClientID.
	}, clock)

	// 1. Ordinary sign-in has no prompt=consent and no login_hint.
	attempt, err := vendor.Begin(t.Context())
	require.NoError(t, err)

	parsed, err := url.Parse(attempt.URL)
	require.NoError(t, err)
	q := parsed.Query()

	assert.Equal(t, "offline", q.Get("access_type"))
	assert.Empty(t, q.Get("prompt"), "ordinary sign-in must not force prompt=consent")
	assert.Empty(t, q.Get("login_hint"), "ordinary sign-in must not set login_hint")
	assert.Equal(t, "S256", q.Get("code_challenge_method"))

	challenge := q.Get("code_challenge")
	require.NotEmpty(t, challenge)

	sum := sha256.Sum256([]byte("nonce:" + challenge))
	wantNonce := base64.RawURLEncoding.EncodeToString(sum[:])
	assert.Equal(t, wantNonce, q.Get("nonce"), "OIDC nonce must be base64url(sha256(\"nonce:\"+challenge))")

	// 2. Forced re-consent sets prompt=consent and login_hint when email is known.
	forced, err := vendor.BeginReconsent(t.Context(), "ultra@example.com")
	require.NoError(t, err)

	forcedURL, err := url.Parse(forced.URL)
	require.NoError(t, err)
	fq := forcedURL.Query()
	assert.Equal(t, "consent", fq.Get("prompt"))
	assert.Equal(t, "ultra@example.com", fq.Get("login_hint"))

	forcedNoEmail, err := vendor.BeginReconsent(t.Context(), "")
	require.NoError(t, err)

	forcedNoEmailURL, err := url.Parse(forcedNoEmail.URL)
	require.NoError(t, err)
	assert.Equal(t, "consent", forcedNoEmailURL.Query().Get("prompt"))
	assert.Empty(t, forcedNoEmailURL.Query().Get("login_hint"))
}

// TestGoogleAIUltra9RouterReconsentSetsLoginHintOnMissingRefreshOrScope pins
// decolua/9router google-ai-plan.js:65,77-80,94-102: when Google omits
// refresh_token or the peruserquota scope, the next Begin sends prompt=consent
// plus login_hint from the verified ID token, and clears both after success.
func TestGoogleAIUltra9RouterReconsentSetsLoginHintOnMissingRefreshOrScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		firstRefresh string
		firstScope   string
		wantErr      string
	}{
		{
			name:         "missing refresh token",
			firstRefresh: "",
			firstScope:   "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			wantErr:      "no refresh token",
		},
		{
			name:         "missing peruserquota scope",
			firstRefresh: "rt-without-scope",
			firstScope:   "openid email profile",
			wantErr:      "peruserquota",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !assert.NoError(t, r.ParseForm()) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}

				w.Header().Set("Content-Type", "application/json")
				if r.PostForm.Get("grant_type") == "refresh_token" {
					_, _ = w.Write([]byte(`{"access_token":"verified-access","refresh_token":"rt-ok","expires_in":3600}`))
					return
				}

				calls++
				challengeSum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
				challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
				nonceSum := sha256.Sum256([]byte("nonce:" + challenge))
				nonce := base64.RawURLEncoding.EncodeToString(nonceSum[:])

				idToken := makeUnsignedTestJWT(t, map[string]any{
					"iss":   "https://accounts.google.com",
					"aud":   ultraTestClientID,
					"sub":   "google-user-reconsent",
					"email": "reconsent@example.com",
					"exp":   time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC).Unix(),
					"nonce": nonce,
				})

				resp := map[string]any{
					"access_token": "exchange-access",
					"id_token":     idToken,
					"expires_in":   3600,
				}
				if calls == 1 {
					resp["refresh_token"] = tc.firstRefresh
					resp["scope"] = tc.firstScope
				} else {
					resp["refresh_token"] = "rt-ok"
					resp["scope"] = "openid email profile " + subscription.GoogleAIUltraQuotaScope
				}
				if err := json.NewEncoder(w).Encode(resp); err != nil {
					t.Error(err)
				}
			}))
			defer google.Close()

			w := newUltraWorld(t, subscription.GoogleAIUltraOptions{
				ClientID: ultraTestClientID,
				TokenURL: google.URL + "/token",
			})
			w.clock.now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

			// Attempt 1: ordinary sign-in (no prompt, no login_hint) -> fails.
			a1, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
			require.NoError(t, err)
			q1, err := url.Parse(a1.URL)
			require.NoError(t, err)
			assert.Empty(t, q1.Query().Get("prompt"))
			assert.Empty(t, q1.Query().Get("login_hint"))

			p1 := q1.Query().Get("redirect_uri") + "?code=c1&state=" + q1.Query().Get("state")
			_, err = w.subs.Complete(t.Context(), a1, p1, "Ultra")
			require.ErrorContains(t, err, tc.wantErr)

			// Attempt 2: required re-consent carries prompt=consent and login_hint.
			a2, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
			require.NoError(t, err)
			q2, err := url.Parse(a2.URL)
			require.NoError(t, err)
			assert.Equal(t, "consent", q2.Query().Get("prompt"))
			assert.Equal(t, "reconsent@example.com", q2.Query().Get("login_hint"))

			p2 := q2.Query().Get("redirect_uri") + "?code=c2&state=" + q2.Query().Get("state")
			_, err = w.subs.Complete(t.Context(), a2, p2, "Ultra")
			require.NoError(t, err)

			// Attempt 3: after success, both prompt and login_hint are cleared.
			a3, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
			require.NoError(t, err)
			q3, err := url.Parse(a3.URL)
			require.NoError(t, err)
			assert.Empty(t, q3.Query().Get("prompt"))
			assert.Empty(t, q3.Query().Get("login_hint"))
		})
	}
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
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "exchange-access",
			"refresh_token": "exchange-refresh",
			"id_token":      idToken,
			"scope":         "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			"expires_in":    3600,
		}); err != nil {
			t.Error(err)
		}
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

// TestGoogleAIUltraLimitsQuotaShapesAndDiagnostics pins the quota response
// shapes from decolua/9router (open-sse/services/usage/google-ai-plan.js at
// 61d3e1b3d2) and luqman-v1/9router-go
// (internal/handlers/dashboard/usage_google_ai_plan.go at 3954d169), plus the
// safe per-model diagnostic detail and logging when no model yields quota.
func TestGoogleAIUltraLimitsQuotaShapesAndDiagnostics(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	resetStr := "2026-12-31T08:00:00Z"
	resetTime, err := time.Parse(time.RFC3339, resetStr)
	require.NoError(t, err)

	t.Run("omitted remainingPercentage yields 100 percent used with reset time", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "RFC3339 resetTime",
				body: `{"quotaItems":[{"type":"TOKENS","resetTime":"` + resetStr + `"}]}`,
			},
			{
				name: "numeric resetTime and null leading entry",
				body: `{"quotaItems":[null,{"type":"TOKENS","resetTime":1798704000}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				defer google.Close()

				vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
					ClientID:     ultraTestClientID,
					UsageBaseURL: google.URL,
				}, clock)

				windows, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "tok"})
				require.NoError(t, err)
				require.Len(t, windows, 1)
				assert.Equal(t, subscription.WindowMonth, windows[0].Name)
				assert.InDelta(t, 100.0, windows[0].UsedPercent, 1e-6)
				assert.Equal(t, resetTime, windows[0].ResetsAt)
			})
		}
	})

	t.Run("string and numeric remainingPercentage", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name     string
			body     string
			wantUsed float64
		}{
			{
				name:     "numeric percentage",
				body:     `{"quotaItems":[{"type":"TOKENS","remainingPercentage":75.5,"resetTime":"` + resetStr + `"}]}`,
				wantUsed: 24.5,
			},
			{
				name:     "string percentage",
				body:     `{"quotaItems":[{"type":"TOKENS","remainingPercentage":"75","resetTime":"` + resetStr + `"}]}`,
				wantUsed: 25.0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				defer google.Close()

				vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
					ClientID:     ultraTestClientID,
					UsageBaseURL: google.URL,
				}, clock)

				windows, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "tok"})
				require.NoError(t, err)
				require.Len(t, windows, 1)
				assert.Equal(t, subscription.WindowMonth, windows[0].Name)
				assert.InDelta(t, tc.wantUsed, windows[0].UsedPercent, 1e-6)
				assert.Equal(t, resetTime, windows[0].ResetsAt)
			})
		}
	})

	t.Run("empty or omitted body reports safe per-model detail", func(t *testing.T) {
		t.Parallel()

		const secretToken = "tok-ultra-secret-do-not-leak"

		for _, tc := range []struct {
			name         string
			body         string
			wantContains []string
			wantAbsent   []string
		}{
			{
				name:         "empty body",
				body:         "",
				wantContains: []string{"gemini-3.5-flash-lite:", "status=200", "json=empty body", "quotaItems=0"},
				wantAbsent:   []string{secretToken},
			},
			{
				name:         "omitted quotaItems",
				body:         `{}`,
				wantContains: []string{"gemini-3.5-flash-lite:", "status=200", "keys=[]", "quotaItems=0"},
				wantAbsent:   []string{secretToken},
			},
			{
				name:         "unexpected top-level keys omit values",
				body:         `{"unexpected":"body-secret-value","other":123}`,
				wantContains: []string{"gemini-4-neon:", "status=200", "keys=[other,unexpected]", "quotaItems=0"},
				wantAbsent:   []string{"body-secret-value", secretToken},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.body))
				}))
				defer google.Close()

				var logs bytes.Buffer
				vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
					ClientID:     ultraTestClientID,
					UsageBaseURL: google.URL,
				}, clock)
				_ = subscription.New(nil, nil, clock, slog.New(slog.NewJSONHandler(&logs, nil)), vendor)

				_, err := vendor.Limits(t.Context(), subscription.Token{
					AccountID:   "acc_ultra_1",
					AccessToken: secretToken,
				})
				require.Error(t, err)

				for _, want := range tc.wantContains {
					assert.Contains(t, err.Error(), want)
				}
				for _, absent := range tc.wantAbsent {
					assert.NotContains(t, err.Error(), absent)
				}

				logged := logs.String()
				assert.Contains(t, logged, "subscription.google_ai_ultra_limits_empty")
				assert.Contains(t, logged, "quotaItems=0")
				for _, absent := range tc.wantAbsent {
					assert.NotContains(t, logged, absent)
				}
			})
		}
	})

	t.Run("400 for one model is skipped when another returns 200", func(t *testing.T) {
		t.Parallel()

		google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/gemini-3.5-flash-lite:getUsagePerUserQuota") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"not supported for per-user quota"}}`))
				return
			}
			_, _ = w.Write([]byte(
				`{"quotaItems":[{"type":"TOKENS","remainingPercentage":80,"resetTime":"` + resetStr + `"}]}`,
			))
		}))
		defer google.Close()

		vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID:     ultraTestClientID,
			UsageBaseURL: google.URL,
		}, clock)

		windows, err := vendor.Limits(t.Context(), subscription.Token{AccessToken: "tok"})
		require.NoError(t, err)
		require.Len(t, windows, 1)
		assert.Equal(t, subscription.WindowMonth, windows[0].Name)
		assert.InDelta(t, 20.0, windows[0].UsedPercent, 1e-6)
		assert.Equal(t, resetTime, windows[0].ResetsAt)
	})

	t.Run("transport error reports sanitized per-model detail and logs once", func(t *testing.T) {
		t.Parallel()

		const secretToken = "tok-transport-secret"

		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := closed.URL
		closed.Close()

		var logs bytes.Buffer
		vendor := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID:     ultraTestClientID,
			UsageBaseURL: closedURL,
		}, clock)
		_ = subscription.New(nil, nil, clock, slog.New(slog.NewJSONHandler(&logs, nil)), vendor)

		_, err := vendor.Limits(t.Context(), subscription.Token{
			AccountID:   "acc_ultra_2",
			AccessToken: secretToken,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gemini-3.5-flash-lite: transport=")
		assert.Contains(t, err.Error(), "gemini-4-neon: transport=")
		assert.NotContains(t, err.Error(), secretToken)

		logged := logs.String()
		assert.Contains(t, logged, "subscription.google_ai_ultra_limits_empty")
		assert.Contains(t, logged, "transport=")
		assert.NotContains(t, logged, secretToken)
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
