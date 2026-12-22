package subscription_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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

const (
	ultraTestClientID     = "test-desktop-client.apps.googleusercontent.com"
	ultraTestClientSecret = "GOCSPX-test-secret" //nolint:gosec // test fixture only
)

func makeUnsignedTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()

	hdr, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	require.NoError(t, err)

	body, err := json.Marshal(claims)
	require.NoError(t, err)

	return base64.RawURLEncoding.EncodeToString(hdr) + "." +
		base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func parsePublicKeyFromDPoPHeader(t *testing.T, proof string) *ecdsa.PublicKey {
	t.Helper()

	parts := strings.Split(proof, ".")
	require.Len(t, parts, 3)

	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	require.NoError(t, err)

	var header struct {
		JWK subscription.DPoPPublicJWK `json:"jwk"`
	}
	require.NoError(t, json.Unmarshal(rawHeader, &header))
	require.Equal(t, "EC", header.JWK.Kty)
	require.Equal(t, "P-256", header.JWK.Crv)

	xBytes, err := base64.RawURLEncoding.DecodeString(header.JWK.X)
	require.NoError(t, err)

	yBytes, err := base64.RawURLEncoding.DecodeString(header.JWK.Y)
	require.NoError(t, err)

	uncompressed := make([]byte, 1+len(xBytes)+len(yBytes))
	uncompressed[0] = 0x04
	copy(uncompressed[1:], xBytes)
	copy(uncompressed[1+len(xBytes):], yBytes)

	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
	require.NoError(t, err)

	return pub
}

type ultraTestWorld struct {
	t      *testing.T
	clock  *fakeClock
	vendor *subscription.GoogleAIUltra
	subs   *subscription.Service
	vault  *vault.Service
	orch   *orchestration.Service
}

func newUltraWorld(t *testing.T, opt subscription.GoogleAIUltraOptions) *ultraTestWorld {
	t.Helper()

	clock := &fakeClock{now: t0}
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	kr, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	orch := orchestration.New(db, clock, platform.NewID)
	v := vault.New(db, clock, platform.NewID, kr, orch.AccountsUsingSecretRef)
	vendor := subscription.NewGoogleAIUltra(opt, clock)
	subs := subscription.New(orch, v, clock, slog.New(slog.DiscardHandler), vendor)

	return &ultraTestWorld{
		t:      t,
		clock:  clock,
		vendor: vendor,
		subs:   subs,
		vault:  v,
		orch:   orch,
	}
}

func TestGoogleAIUltraBeginAndExchangeWithDPoPAndOIDC(t *testing.T) {
	t.Parallel()

	var (
		mu              sync.Mutex
		seenProofs      []string
		seenForm        url.Values
		seenCode        = "auth-code-xyz-123"
		expectedNonce   string
		expectedVerify  string
		tokenEndpointMu sync.Mutex
		tokenURL        string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/token", r.URL.Path)

		proof := r.Header.Get("DPoP")
		if !assert.NotEmpty(t, proof, "token exchange must carry DPoP header") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		pub := parsePublicKeyFromDPoPHeader(t, proof)
		_, payload := verifyDPoPProof(t, proof, pub)

		tokenEndpointMu.Lock()
		wantHTU := tokenURL
		tokenEndpointMu.Unlock()

		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		mu.Lock()
		seenProofs = append(seenProofs, proof)
		if seenForm == nil {
			seenForm = r.PostForm
		}
		nonce := expectedNonce
		mu.Unlock()

		if r.PostForm.Get("grant_type") == "refresh_token" {
			assert.Equal(t, http.MethodPost, payload["htm"])
			assert.Equal(t, wantHTU, payload["htu"])
			assert.NotEmpty(t, payload["jti"])

			w.Header().Set("DPoP-Nonce", "refresh-nonce-1")
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-verified",
				"refresh_token": "rt-initial",
				"scope":         "openid email profile " + subscription.GoogleAIUltraQuotaScope,
				"expires_in":    3600,
			}); err != nil {
				t.Error(err)
			}
			return
		}

		assert.Equal(t, http.MethodPost, payload["htm"])
		assert.Equal(t, wantHTU, payload["htu"])
		assert.Equal(t, subscription.DPoPCodeJTI(seenCode), payload["jti"])
		assert.NotContains(t, payload, "nonce", "code exchange proof must not include nonce")

		// Verify PKCE S256 verifier matches challenge.
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		assert.Equal(t, expectedVerify, base64.RawURLEncoding.EncodeToString(sum[:]))

		idToken := makeUnsignedTestJWT(t, map[string]any{
			"iss":   "https://accounts.google.com",
			"aud":   ultraTestClientID,
			"exp":   t0.Add(time.Hour).Unix(),
			"nonce": nonce,
			"sub":   "google-sub-999",
			"email": "ultra@example.com",
		})

		w.Header().Set("DPoP-Nonce", "exchange-only-nonce")
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-initial",
			"refresh_token": "rt-initial",
			"id_token":      idToken,
			"scope":         "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			"expires_in":    3600,
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	tokenEndpointMu.Lock()
	tokenURL = srv.URL + "/token"
	tokenEndpointMu.Unlock()

	w := newUltraWorld(t, subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		AuthURL:      srv.URL + "/auth",
		TokenURL:     tokenURL,
	})

	assert.Equal(t, subscription.ProviderGoogleAIUltra, w.vendor.Runtime())
	assert.Equal(t, 5*time.Minute, w.vendor.RefreshLead())
	assert.Equal(t, 12*time.Second, w.vendor.RefreshSpacing())

	attempt, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
	require.NoError(t, err)
	assert.True(t, attempt.Paste)
	assert.Equal(t, subscription.ProviderGoogleAIUltra, attempt.Runtime)
	assert.Equal(t, subscription.GoogleAIUltraUnpaidTermsNotice, attempt.Notice)
	assert.Equal(t, subscription.GoogleAIUltraUnpaidTermsURL, attempt.NoticeURL)

	authURL, err := url.Parse(attempt.URL)
	require.NoError(t, err)

	q := authURL.Query()
	assert.Equal(t, ultraTestClientID, q.Get("client_id"))
	assert.Equal(t, "code", q.Get("response_type"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.NotEmpty(t, q.Get("code_challenge"))
	assert.NotEmpty(t, q.Get("state"))
	assert.NotEmpty(t, q.Get("nonce"))
	assert.Empty(t, q.Get("prompt"), "prompt must be omitted on initial sign-in")
	assert.Contains(t, q.Get("redirect_uri"), "http://127.0.0.1:")
	assert.Contains(t, q.Get("redirect_uri"), "/oauth2callback")
	assert.Equal(t, "openid email profile "+subscription.GoogleAIUltraQuotaScope, q.Get("scope"))

	mu.Lock()
	expectedNonce = q.Get("nonce")
	expectedVerify = q.Get("code_challenge")
	mu.Unlock()

	pasted := q.Get("redirect_uri") + "?code=" + seenCode + "&state=" + q.Get("state")
	acct, err := w.subs.Complete(t.Context(), attempt, pasted, "Ultra Personal")
	require.NoError(t, err)
	assert.Equal(t, subscription.StateActive, acct.State)
	assert.Equal(t, "google-sub-999", acct.ExternalID)
	assert.Equal(t, "ultra@example.com", acct.Email)
	assert.Equal(t, t0.Add(time.Hour), *acct.AccessTokenExpiresAt)

	mu.Lock()
	assert.Len(t, seenProofs, 2)
	assert.Equal(t, "authorization_code", seenForm.Get("grant_type"))
	assert.Equal(t, ultraTestClientID, seenForm.Get("client_id"))
	assert.Equal(t, ultraTestClientSecret, seenForm.Get("client_secret"))
	mu.Unlock()

	secretName, ok := strings.CutPrefix(acct.SecretRef, "vault:")
	require.True(t, ok)

	opened, err := w.vault.Open(t.Context(), secretName)
	require.NoError(t, err)
	assert.Equal(t, "at-verified", opened.Payload[vault.KeyAccessToken])
	assert.Equal(t, "rt-initial", opened.Payload[vault.KeyRefreshToken])
	assert.NotEmpty(t, opened.Payload[vault.KeyDPoPKey])
	assert.Equal(t, "refresh-nonce-1", opened.Payload[vault.KeyDPoPNonce])

	// Identify reads subject & email from stored id_token.
	ident, err := w.vendor.Identify(t.Context(), opened.Payload)
	require.NoError(t, err)
	assert.Equal(t, "google-sub-999", ident.ExternalID)
	assert.Equal(t, "ultra@example.com", ident.Email)
}

func TestGoogleAIUltraRejectsOIDCNonceMismatchAndBadIDTokens(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		claims func(nonce string) map[string]any
		scope  string
		want   string
	}{
		{
			name: "nonce mismatch",
			claims: func(string) map[string]any {
				return map[string]any{
					"iss": "https://accounts.google.com", "aud": ultraTestClientID,
					"exp": t0.Add(time.Hour).Unix(), "nonce": "wrong-nonce", "sub": "sub-1",
				}
			},
			scope: "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			want:  "mismatched nonce",
		},
		{
			name: "wrong issuer",
			claims: func(nonce string) map[string]any {
				return map[string]any{
					"iss": "https://evil.example", "aud": ultraTestClientID,
					"exp": t0.Add(time.Hour).Unix(), "nonce": nonce, "sub": "sub-1",
				}
			},
			scope: "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			want:  "unexpected issuer",
		},
		{
			name: "wrong audience",
			claims: func(nonce string) map[string]any {
				return map[string]any{
					"iss": "https://accounts.google.com", "aud": "other-client",
					"exp": t0.Add(time.Hour).Unix(), "nonce": nonce, "sub": "sub-1",
				}
			},
			scope: "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			want:  "unexpected audience",
		},
		{
			name: "expired beyond 60s skew",
			claims: func(nonce string) map[string]any {
				return map[string]any{
					"iss": "https://accounts.google.com", "aud": ultraTestClientID,
					"exp": t0.Add(-61 * time.Second).Unix(), "nonce": nonce, "sub": "sub-1",
				}
			},
			scope: "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			want:  "expired ID token",
		},
		{
			name: "missing peruserquota scope",
			claims: func(nonce string) map[string]any {
				return map[string]any{
					"iss": "https://accounts.google.com", "aud": ultraTestClientID,
					"exp": t0.Add(time.Hour).Unix(), "nonce": nonce, "sub": "sub-1",
				}
			},
			scope: "openid email profile",
			want:  "peruserquota",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				mu    sync.Mutex
				nonce string
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				n := nonce
				mu.Unlock()

				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "at-1",
					"refresh_token": "rt-1",
					"id_token":      makeUnsignedTestJWT(t, tc.claims(n)),
					"scope":         tc.scope,
					"expires_in":    3600,
				}); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(srv.Close)

			w := newUltraWorld(t, subscription.GoogleAIUltraOptions{
				ClientID:     ultraTestClientID,
				ClientSecret: ultraTestClientSecret,
				AuthURL:      srv.URL + "/auth",
				TokenURL:     srv.URL + "/token",
			})

			attempt, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
			require.NoError(t, err)

			authURL, err := url.Parse(attempt.URL)
			require.NoError(t, err)

			mu.Lock()
			nonce = authURL.Query().Get("nonce")
			mu.Unlock()

			pasted := authURL.Query().Get("redirect_uri") + "?code=c1&state=" + authURL.Query().Get("state")
			_, err = w.subs.Complete(t.Context(), attempt, pasted, "test")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestGoogleAIUltraDefaultClientAndOverride(t *testing.T) {
	t.Parallel()

	t.Run("defaults to built-in client when options omit credentials", func(t *testing.T) {
		t.Parallel()

		v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{}, platform.SystemClock{})

		attempt, err := v.Begin(t.Context())
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)
		assert.Equal(t, subscription.GoogleAIUltraDefaultClientID, authURL.Query().Get("client_id"))
	})

	t.Run("uses configured client_id when provided", func(t *testing.T) {
		t.Parallel()

		v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID:     ultraTestClientID,
			ClientSecret: ultraTestClientSecret,
		}, platform.SystemClock{})

		attempt, err := v.Begin(t.Context())
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)
		assert.Equal(t, ultraTestClientID, authURL.Query().Get("client_id"))
	})
}

func TestGoogleAIUltraRefreshNonceAndClockSkewRetries(t *testing.T) {
	t.Parallel()

	key, privJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)

	privJSON, err := subscription.MarshalDPoPPrivateJWK(privJWK)
	require.NoError(t, err)

	clock := &fakeClock{now: t0}
	serverClock := t0.Add(120 * time.Second) // 2 minutes ahead of local clock

	var (
		mu       sync.Mutex
		attempts int
		jtis     []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proof := r.Header.Get("DPoP")
		if !assert.NotEmpty(t, proof) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		_, payload := verifyDPoPProof(t, proof, key.PublicKey())

		mu.Lock()
		attempts++
		n := attempts
		jti, _ := payload["jti"].(string)
		jtis = append(jtis, jti)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		switch n {
		case 1:
			// First call: challenge with use_dpop_nonce.
			assert.NotContains(t, payload, "nonce")
			w.Header().Set("DPoP-Nonce", "fresh-nonce-1")
			w.WriteHeader(http.StatusBadRequest)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "use_dpop_nonce"}); err != nil {
				t.Error(err)
			}
		case 2:
			// Second call: carries fresh-nonce-1, fail with clock-skew invalid_dpop_proof + Date.
			assert.Equal(t, "fresh-nonce-1", payload["nonce"])
			w.Header().Set("Date", serverClock.UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusBadRequest)
			if err := json.NewEncoder(w).Encode(map[string]string{"error": "invalid_dpop_proof"}); err != nil {
				t.Error(err)
			}
		case 3:
			// Third call: carries fresh-nonce-1 AND iat adjusted to serverClock.
			assert.Equal(t, "fresh-nonce-1", payload["nonce"])
			assert.InDelta(t, float64(serverClock.Unix()), payload["iat"], 1)
			w.Header().Set("DPoP-Nonce", "fresh-nonce-2")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at-refreshed",
				"expires_in":   3600,
			}); err != nil {
				t.Error(err)
			}
		default:
			assert.Failf(t, "unexpected refresh attempt", "attempt %d", n)
		}
	}))
	t.Cleanup(srv.Close)

	v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		TokenURL:     srv.URL + "/token",
	}, clock)

	refreshed, err := v.Refresh(t.Context(), vault.Payload{
		vault.KeyAccessToken:  "at-old",
		vault.KeyRefreshToken: "rt-1",
		vault.KeyDPoPKey:      privJSON,
		vault.KeyScope:        "openid email profile " + subscription.GoogleAIUltraQuotaScope,
	})
	require.NoError(t, err)
	assert.Equal(t, "at-refreshed", refreshed.Payload[vault.KeyAccessToken])
	assert.Equal(t, "rt-1", refreshed.Payload[vault.KeyRefreshToken])
	assert.JSONEq(t, privJSON, refreshed.Payload[vault.KeyDPoPKey])
	assert.Equal(t, "fresh-nonce-2", refreshed.Payload[vault.KeyDPoPNonce])
	assert.Equal(t, t0.Add(time.Hour), refreshed.AccessTokenExpiresAt)

	mu.Lock()
	assert.Equal(t, 3, attempts)
	assert.Len(t, jtis, 3)
	assert.NotEqual(t, jtis[0], jtis[1])
	assert.NotEqual(t, jtis[1], jtis[2])
	mu.Unlock()
}

func TestGoogleAIUltraRefreshDeadGrantWrapsErrLoginRejected(t *testing.T) {
	t.Parallel()

	_, privJWK, err := subscription.GenerateDPoPKey()
	require.NoError(t, err)

	privJSON, err := subscription.MarshalDPoPPrivateJWK(privJWK)
	require.NoError(t, err)

	for _, errCode := range []string{"invalid_grant", "unauthorized_client"} {
		t.Run(errCode, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				if err := json.NewEncoder(w).Encode(map[string]string{"error": errCode}); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(srv.Close)

			v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
				ClientID:     ultraTestClientID,
				ClientSecret: ultraTestClientSecret,
				TokenURL:     srv.URL + "/token",
			}, &fakeClock{now: t0})

			_, err := v.Refresh(t.Context(), vault.Payload{
				vault.KeyRefreshToken: "rt-expired-7d",
				vault.KeyDPoPKey:      privJSON,
			})
			require.ErrorIs(t, err, vault.ErrLoginRejected)
		})
	}

	t.Run("missing dpop key", func(t *testing.T) {
		t.Parallel()

		v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
			ClientID:     ultraTestClientID,
			ClientSecret: ultraTestClientSecret,
		}, &fakeClock{now: t0})

		_, err := v.Refresh(t.Context(), vault.Payload{
			vault.KeyRefreshToken: "rt-1",
		})
		require.ErrorIs(t, err, vault.ErrLoginRejected)
	})
}

func TestGoogleAIUltraRevokeSendsNoDPoPHeader(t *testing.T) {
	t.Parallel()

	var (
		seenToken string
		seenDPoP  string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/revoke", r.URL.Path)
		if !assert.NoError(t, r.ParseForm()) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		seenToken = r.PostForm.Get("token")
		seenDPoP = r.Header.Get("DPoP")

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		RevokeURL:    srv.URL + "/revoke",
	}, &fakeClock{now: t0})

	require.NoError(t, v.Revoke(t.Context(), "rt-to-revoke"))
	assert.Equal(t, "rt-to-revoke", seenToken)
	assert.Empty(t, seenDPoP, "revoke must not carry a DPoP proof")
}

func TestGoogleAIUltraModelsFixedRosterAndUsagePolling(t *testing.T) {
	t.Parallel()

	resetStr := "2026-12-31T08:00:00Z"
	resetTime, err := time.Parse(time.RFC3339, resetStr)
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "Bearer at-live", r.Header.Get("Authorization"))
		assert.Equal(t, "hypomnema/test", r.Header.Get("User-Agent"))
		assert.Empty(t, r.Header.Get("DPoP"), "usage polling must use plain Bearer without DPoP")

		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1alpha/models/gemini-4-hydrogen:getUsagePerUserQuota":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"quotaItems": []map[string]any{
					{"type": "TOKENS", "resetTime": resetStr, "remainingPercentage": 99.9},
				},
			}); err != nil {
				t.Error(err)
			}
		case "/v1alpha/models/gemini-4-neon:getUsagePerUserQuota":
			// Proto3 JSON omits remainingPercentage when 0.
			if err := json.NewEncoder(w).Encode(map[string]any{
				"quotaItems": []map[string]any{
					{"type": "TOKENS", "resetTime": resetStr},
				},
			}); err != nil {
				t.Error(err)
			}
		case "/v1alpha/models/gemini-4-carbon:getUsagePerUserQuota":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/v1alpha/models/gemini-3.5-flash-lite:getUsagePerUserQuota":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"quotaItems": []map[string]any{
					{"type": "REQUESTS", "resetTime": resetStr, "remainingPercentage": 50},
					{"type": "TOKENS", "resetTime": resetStr, "remainingPercentage": 42.5},
				},
			}); err != nil {
				t.Error(err)
			}
		case "/v1alpha/models/gemini-flash-lite-latest:getUsagePerUserQuota":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)

	v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		UsageBaseURL: srv.URL,
		UserAgent:    "hypomnema/test",
	}, &fakeClock{now: t0})

	models, err := v.Models(t.Context(), subscription.Token{AccessToken: "at-live"})
	require.NoError(t, err)
	require.Len(t, models, 5)

	byName := map[string]subscription.ServedModel{}
	for _, m := range models {
		assert.Equal(t, int64(1_048_576), m.Window)
		assert.Equal(t, int64(65_536), m.Output)
		byName[m.Name] = m
	}

	assert.InDelta(t, 0.999, byName["gemini-4-hydrogen"].Remaining, 1e-6)
	assert.Equal(t, resetTime, byName["gemini-4-hydrogen"].ResetsAt)
	assert.Equal(t, "Gemini 4 Hydrogen", byName["gemini-4-hydrogen"].DisplayName)

	assert.InDelta(t, 0.0, byName["gemini-4-neon"].Remaining, 1e-6)
	assert.Equal(t, resetTime, byName["gemini-4-neon"].ResetsAt)

	assert.InDelta(t, -1.0, byName["gemini-4-carbon"].Remaining, 1e-6)
	assert.True(t, byName["gemini-4-carbon"].ResetsAt.IsZero())

	assert.InDelta(t, 0.425, byName["gemini-3.5-flash-lite"].Remaining, 1e-6)
	assert.Equal(t, resetTime, byName["gemini-3.5-flash-lite"].ResetsAt)

	windows, err := v.Limits(t.Context(), subscription.Token{AccessToken: "at-live"})
	require.NoError(t, err)
	require.Len(t, windows, 1)
	assert.Equal(t, subscription.WindowMonth, windows[0].Name)
	assert.InDelta(t, 57.5, windows[0].UsedPercent, 1e-6)
	assert.Equal(t, resetTime, windows[0].ResetsAt)
}

func TestGoogleAIUltraForcesConsentAfterMissingRefreshToken(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		nonce string
		calls int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		n := nonce
		mu.Unlock()

		resp := map[string]any{
			"access_token": "at-1",
			"id_token": makeUnsignedTestJWT(t, map[string]any{
				"iss": "https://accounts.google.com", "aud": ultraTestClientID,
				"exp": t0.Add(time.Hour).Unix(), "nonce": n, "sub": "sub-1",
			}),
			"scope":      "openid email profile " + subscription.GoogleAIUltraQuotaScope,
			"expires_in": 3600,
		}
		if !first {
			resp["refresh_token"] = "rt-1"
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	w := newUltraWorld(t, subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
	})

	signIn := func() (url.Values, error) {
		attempt, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)

		q := authURL.Query()

		mu.Lock()
		nonce = q.Get("nonce")
		mu.Unlock()

		_, err = w.subs.Complete(t.Context(), attempt, q.Get("redirect_uri")+"?code=c1&state="+q.Get("state"), "test")

		return q, err
	}

	q, err := signIn()
	require.ErrorContains(t, err, "no refresh token")
	assert.Empty(t, q.Get("prompt"))

	q, err = signIn()
	require.NoError(t, err)
	assert.Equal(t, "consent", q.Get("prompt"), "the retry after a missing refresh token must force consent")

	q = func() url.Values {
		attempt, err := w.subs.Begin(t.Context(), subscription.ProviderGoogleAIUltra)
		require.NoError(t, err)

		authURL, err := url.Parse(attempt.URL)
		require.NoError(t, err)

		return authURL.Query()
	}()
	assert.Empty(t, q.Get("prompt"), "consent is forced once, after a successful sign-in it is dropped")
}

func TestGoogleAIUltraLimitsNeverEchoesResponseBodyValues(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, body, leak string
	}{
		{"malformed", "SECRET_BODY_VALUE", "SECRET_BODY_VALUE"},
		{"malformed-char", "SECRET_BODY_VALUE", "invalid character"},
		{"out-of-range", `{"quotaItems":[{"remainingPercentage":1e1000}]}`, "1e1000"},
		{"out-of-range-text", `{"quotaItems":[{"remainingPercentage":1e1000}]}`, "cannot unmarshal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)

			var logs bytes.Buffer
			v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
				ClientID:     ultraTestClientID,
				ClientSecret: ultraTestClientSecret,
				UsageBaseURL: srv.URL,
			}, &fakeClock{now: t0})
			subscription.New(nil, nil, &fakeClock{now: t0}, slog.New(slog.NewTextHandler(&logs, nil)), v)

			_, err := v.Limits(t.Context(), subscription.Token{AccessToken: "at-live"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "json=")
			assert.NotContains(t, err.Error(), tc.leak)
			assert.NotContains(t, logs.String(), tc.leak)
			assert.Contains(t, logs.String(), "subscription.google_ai_ultra_limits_empty")
		})
	}
}

func TestGoogleAIUltraLimitsReportsUnmeasuredItemCountAsUnknown(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"quotaItems":[{"type":"TOKENS"}]}`))
	}))
	t.Cleanup(srv.Close)

	v := subscription.NewGoogleAIUltra(subscription.GoogleAIUltraOptions{
		ClientID:     ultraTestClientID,
		ClientSecret: ultraTestClientSecret,
		UsageBaseURL: srv.URL,
	}, &fakeClock{now: t0})

	_, err := v.Limits(t.Context(), subscription.Token{AccessToken: "at-live"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "quotaItems=0")
	assert.Contains(t, err.Error(), "quotaItems=unknown")
}
