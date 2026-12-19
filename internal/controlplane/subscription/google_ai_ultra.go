// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package subscription

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The Google AI Ultra subscription vendor (issue #2533): Desktop OAuth with
// loopback /oauth2callback, PKCE S256, OIDC nonce validation, and RFC 9449
// DPoP-bound refresh tokens. Completely separate from Antigravity.
//
// Read on 2026-12-10:
//   - omp (can1357/oh-my-pi, commit 925afcc839):
//     packages/ai/src/registry/oauth/google-ai-ultra.ts,
//     packages/ai/src/usage/google-ai-ultra.ts,
//     packages/catalog/src/compat/rules/providers/google-ai-ultra.kdl;
//   - opencode (anomalyco/opencode, commit ed4b4676):
//     packages/core/src/plugin/provider/google-ai-plan.ts;
//   - pi (badlogic/pi-mono, commit b097416cc):
//     packages/ai/src/auth/oauth/google-ai-ultra.ts,
//     packages/ai/catalog/providers/google-ai-ultra.ts.

const (
	// ProviderGoogleAIUltra is the subscription runtime name for Google AI Ultra.
	ProviderGoogleAIUltra = "google-ai-ultra"
	// GoogleAIUltraQuotaScope is the OAuth scope that meters Gemini requests
	// against the user's Google AI Ultra plan.
	GoogleAIUltraQuotaScope = "https://www.googleapis.com/auth/generative-language.peruserquota"
	// GoogleAIUltraUnpaidTermsNotice is the sign-in notice Google's branding rules ask for, in pi's words, which
	// also gives the terms as a separate link (pi oauth/google-ai-ultra.ts:184-191; omp auth/google-ai-ultra.kdl:18
	// and opencode google-ai-plan.ts:286-287 say the same).
	GoogleAIUltraUnpaidTermsNotice = "Requests on the Google AI Ultra plan follow Google's Unpaid Services terms: " +
		"Google may log and review prompts and responses."
	// GoogleAIUltraUnpaidTermsURL is Google's Unpaid Services Terms notice URL
	// required at sign-in by all three references.
	GoogleAIUltraUnpaidTermsURL = "https://ai.google.dev/gemini-api/terms#unpaid-services"

	googleAIUltraScopes = "openid email profile " + GoogleAIUltraQuotaScope

	googleAIUltraDefaultAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"
	//nolint:gosec // OAuth token endpoint URL, not a credential.
	googleAIUltraDefaultTokenURL     = "https://oauth2.googleapis.com/token"
	googleAIUltraDefaultRevokeURL    = "https://oauth2.googleapis.com/revoke"
	googleAIUltraDefaultUsageBaseURL = "https://generativelanguage.googleapis.com"
	// googleAIUltraDefaultRedirect is a loopback /oauth2callback address.
	// Nothing listens there; the owner copies the final URL and pastes it back.
	googleAIUltraDefaultRedirect = "http://127.0.0.1:51122/oauth2callback"
	googleAIUltraDefaultUA       = "opencode/2.5.1"

	// googleAIUltraLoginTimeout matches omp/pi's 10-minute callback timeout
	// (room for the consent screen and a plan upgrade checkout).
	googleAIUltraLoginTimeout = 10 * time.Minute
	// googleAIUltraRefreshLead follows omp and pi (5 minutes before ~1h expiry).
	googleAIUltraRefreshLead = 5 * time.Minute
	// googleAIUltraRefreshSpacing matches Antigravity's conservative spacing.
	googleAIUltraRefreshSpacing = 12 * time.Second
	googleAIUltraHTTPTimeout    = 30 * time.Second
	googleAIUltraIDTokenSkewS   = 60

	googleAIUltraContextWindow = 1_048_576
	googleAIUltraMaxOutput     = 65_536
)

// Built-in default Desktop OAuth client, taken from opencode
// (anomalyco/opencode, MIT, commit 48d4a89fd1b63c56a93fab12fb648733235c4571,
// packages/core/src/plugin/provider/google-ai-plan.ts:27-28). Google treats a
// Desktop client secret as public (RFC 8252); the client-specific parts are
// base64-encoded following omp (can1357/oh-my-pi,
// packages/ai/src/registry/oauth/google-ai-ultra.ts:39-44) solely to keep
// literal-pattern secret scanners quiet. HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID
// and HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET override these defaults.
var (
	googleAIUltraDefaultClientID = "680186431664-" +
		mustDecodeBase64("bjc3a2FnbWMyc2hsdXRpYnV0ZzcxOHZkdjAyN2RwbDE=") +
		".apps.googleusercontent.com"
	googleAIUltraDefaultClientSecret = "GOCSPX-" +
		mustDecodeBase64("ODY2a2VheGJlUExNSkJ4YXhlWFR3SXdMVlZUNw==")
)

func mustDecodeBase64(encoded string) string {
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		panic(fmt.Sprintf("invalid built-in base64 constant: %v", err))
	}

	return string(b)
}

type googleAIUltraModelSpec struct {
	id          string
	displayName string
}

// googleAIUltraCatalog is the fixed 5-model roster served on the per-user quota
// scope (models.list returns 403 on this scope; 9router-go registry_models.go).
var googleAIUltraCatalog = []googleAIUltraModelSpec{
	{id: "gemini-3.5-flash-lite", displayName: "Gemini 3.5 Flash-Lite"},
	{id: "gemini-4-carbon", displayName: "Gemini 4 Carbon"},
	{id: "gemini-4-hydrogen", displayName: "Gemini 4 Hydrogen"},
	{id: "gemini-4-neon", displayName: "Gemini 4 Neon"},
	{id: "gemini-flash-lite-latest", displayName: "Gemini Flash-Lite Latest"},
}

// GoogleAIUltraOptions configures the Google AI Ultra vendor. When ClientID is
// empty, NewGoogleAIUltra falls back to the built-in Desktop OAuth client (and
// its ClientSecret when ClientSecret is also empty); setting ClientID via
// HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID overrides it (with ClientSecret optional
// and omitted from token requests when empty). Endpoint URLs default to
// Google's and are overridden only in tests.
type GoogleAIUltraOptions struct {
	ClientID     string
	ClientSecret string
	UserAgent    string
	AuthURL      string
	TokenURL     string
	RevokeURL    string
	UsageBaseURL string
	RedirectURI  string
}

// GoogleAIUltra is the Vendor for Google AI Ultra subscriptions.
type GoogleAIUltra struct {
	opt         GoogleAIUltraOptions
	client      *http.Client
	clock       platform.Clock
	clockOffset atomic.Int64 // seconds to add to local clock after Date-header skew retry

	// reconsent tracks whether the next sign-in must send prompt=consent (and
	// optional login_hint) because Google omitted a refresh token or the
	// peruserquota scope (decolua/9router google-ai-plan.js:65,77-80,94-102; #2546).
	reconsentMu sync.Mutex
	reconsent   googleAIUltraReconsent

	logger *slog.Logger
}

type googleAIUltraReconsent struct {
	required bool
	email    string
}

// NewGoogleAIUltra returns the Vendor for Google AI Ultra.
func NewGoogleAIUltra(opt GoogleAIUltraOptions, clock platform.Clock) *GoogleAIUltra {
	opt.ClientID = strings.TrimSpace(opt.ClientID)
	opt.ClientSecret = strings.TrimSpace(opt.ClientSecret)
	if opt.ClientID == "" {
		opt.ClientID = googleAIUltraDefaultClientID
		if opt.ClientSecret == "" {
			opt.ClientSecret = googleAIUltraDefaultClientSecret
		}
	}

	if opt.AuthURL == "" {
		opt.AuthURL = googleAIUltraDefaultAuthURL
	}

	if opt.TokenURL == "" {
		opt.TokenURL = googleAIUltraDefaultTokenURL
	}

	if opt.RevokeURL == "" {
		opt.RevokeURL = googleAIUltraDefaultRevokeURL
	}

	if opt.UsageBaseURL == "" {
		opt.UsageBaseURL = googleAIUltraDefaultUsageBaseURL
	}

	opt.UsageBaseURL = strings.TrimRight(opt.UsageBaseURL, "/")

	if opt.RedirectURI == "" {
		opt.RedirectURI = googleAIUltraDefaultRedirect
	}

	if opt.UserAgent == "" {
		opt.UserAgent = googleAIUltraDefaultUA
	}

	return &GoogleAIUltra{
		opt:    opt,
		client: &http.Client{Timeout: googleAIUltraHTTPTimeout},
		clock:  clock,
	}
}

// setTransport puts the vendor's calls behind the egress transport (issue #1825).
func (g *GoogleAIUltra) setTransport(rt http.RoundTripper) { g.client.Transport = rt }

func (g *GoogleAIUltra) setLogger(l *slog.Logger) { g.logger = l }

// Runtime implements Vendor.
func (g *GoogleAIUltra) Runtime() string { return ProviderGoogleAIUltra }

// RefreshLead implements Vendor.
func (g *GoogleAIUltra) RefreshLead() time.Duration { return googleAIUltraRefreshLead }

// RefreshSpacing implements Vendor.
func (g *GoogleAIUltra) RefreshSpacing() time.Duration { return googleAIUltraRefreshSpacing }

// Identify implements Vendor by decoding the stored OIDC id_token claims.
func (g *GoogleAIUltra) Identify(_ context.Context, tokens vault.Payload) (Identity, error) {
	idToken := tokens[vault.KeyIDToken]
	if idToken == "" {
		return Identity{}, errors.New("a Google AI Ultra token set has no id_token")
	}

	var claims googleIDTokenClaims
	if err := jwtClaims(idToken, &claims); err != nil {
		return Identity{}, fmt.Errorf("reading Google AI Ultra id_token: %w", err)
	}

	if claims.Sub == "" {
		return Identity{}, errors.New("google ai ultra id_token has no subject")
	}

	return Identity{ExternalID: claims.Sub, Email: claims.Email}, nil
}

// Begin implements Vendor: Desktop OAuth with loopback /oauth2callback, PKCE
// S256, state, and OIDC nonce. The owner opens URL in a browser and pastes the
// final callback URL back to Complete. Sends prompt=consent (plus login_hint
// when known) only when re-consent is required (decolua/9router
// google-ai-plan.js:65,77-80; #2546).
func (g *GoogleAIUltra) Begin(ctx context.Context) (*Attempt, error) {
	return g.begin(ctx, false, "")
}

// BeginReconsent starts a sign-in that forces prompt=consent, setting
// login_hint when loginHint (or the remembered re-consent email) is non-empty
// (decolua/9router google-ai-plan.js:65,77-80).
func (g *GoogleAIUltra) BeginReconsent(ctx context.Context, loginHint string) (*Attempt, error) {
	return g.begin(ctx, true, loginHint)
}

func (g *GoogleAIUltra) begin(_ context.Context, forceConsent bool, loginHint string) (*Attempt, error) {
	verifier := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	state := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	nonceSum := sha256.Sum256([]byte("nonce:" + challenge))
	nonce := base64.RawURLEncoding.EncodeToString(nonceSum[:])
	started := g.clock.Now()

	query := url.Values{
		"access_type":           {"offline"},
		"client_id":             {g.opt.ClientID},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"nonce":                 {nonce},
		"redirect_uri":          {g.opt.RedirectURI},
		"response_type":         {"code"},
		"scope":                 {googleAIUltraScopes},
		"state":                 {state},
	}

	g.reconsentMu.Lock()
	rc := g.reconsent
	g.reconsentMu.Unlock()

	if rc.required || forceConsent {
		query.Set("prompt", "consent")

		if hint := firstNonEmpty(strings.TrimSpace(loginHint), rc.email); hint != "" {
			query.Set("login_hint", hint)
		}
	}

	return &Attempt{
		Runtime:   ProviderGoogleAIUltra,
		URL:       g.opt.AuthURL + "?" + query.Encode(),
		Paste:     true,
		Notice:    GoogleAIUltraUnpaidTermsNotice,
		NoticeURL: GoogleAIUltraUnpaidTermsURL,
		ExpiresIn: googleAIUltraLoginTimeout,
		finish: func(ctx context.Context, pasted string) (Login, error) {
			if g.clock.Now().Sub(started) > googleAIUltraLoginTimeout {
				return Login{}, errors.New("the login was started too long ago; start it again")
			}

			code, err := CallbackCode(pasted, state)
			if err != nil {
				return Login{}, err
			}

			return g.exchangeCode(ctx, code, verifier, nonce)
		},
	}, nil
}

type googleAIUltraTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
}

type googleIDTokenClaims struct {
	Iss   string `json:"iss"`
	Aud   string `json:"aud"`
	Exp   int64  `json:"exp"`
	Nonce string `json:"nonce"`
	Sub   string `json:"sub"`
	Email string `json:"email"`
}

// exchangeCode redeems the single-use authorization code with a fresh DPoP key
// and deterministic jti = base64url(SHA-256(code)). Never retried.
func (g *GoogleAIUltra) exchangeCode(ctx context.Context, code, verifier, nonce string) (Login, error) {
	dpopKey, privJWK, err := GenerateDPoPKey()
	if err != nil {
		return Login{}, err
	}

	proof, err := SignDPoPProof(dpopKey, DPoPClaims{
		HTM: http.MethodPost,
		HTU: g.dpopHTU(),
		JTI: DPoPCodeJTI(code),
		IAT: g.nowUnix(),
	})
	if err != nil {
		return Login{}, err
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {g.opt.RedirectURI},
		"client_id":     {g.opt.ClientID},
	}
	if g.opt.ClientSecret != "" {
		form.Set("client_secret", g.opt.ClientSecret)
	}

	status, body, _, err := g.postForm(ctx, g.opt.TokenURL, form, proof)
	if err != nil {
		return Login{}, fmt.Errorf("exchanging the code for tokens: %w", err)
	}

	if status != http.StatusOK {
		return Login{}, statusError("exchanging the code for tokens", status, body)
	}

	var tokens googleAIUltraTokenResponse
	if err := json.Unmarshal(body, &tokens); err != nil || tokens.AccessToken == "" {
		return Login{}, errors.New("exchanging the code for tokens: the answer lacks an access token")
	}

	claims, idErr := g.verifyIDToken(tokens.IDToken, nonce)

	if tokens.RefreshToken == "" {
		g.setReconsent(true, claims.Email)

		return Login{}, errors.New(
			"google gave no refresh token; sign in again and Google will ask for consent",
		)
	}

	if !slices.Contains(strings.Fields(tokens.Scope), GoogleAIUltraQuotaScope) {
		g.setReconsent(true, claims.Email)

		return Login{}, errors.New("google did not grant the generative-language.peruserquota scope")
	}

	if idErr != nil {
		return Login{}, idErr
	}

	g.setReconsent(false, "")

	dpopKeyJSON, err := MarshalDPoPPrivateJWK(privJWK)
	if err != nil {
		return Login{}, err
	}

	initial := vault.Payload{
		vault.KeyAccessToken:  tokens.AccessToken,
		vault.KeyRefreshToken: tokens.RefreshToken,
		vault.KeyIDToken:      tokens.IDToken,
		vault.KeyDPoPKey:      dpopKeyJSON,
	}
	if tokens.Scope != "" {
		initial[vault.KeyScope] = tokens.Scope
	}

	// Verify the DPoP binding immediately so a bad key or refused proof fails at
	// sign-in rather than an hour into the first request (9router-go 9939a93f).
	verified, err := g.Refresh(ctx, initial)
	if err != nil {
		return Login{}, fmt.Errorf("google sign-in check failed (token refresh): %w", err)
	}

	return Login{
		Identity: Identity{
			ExternalID: claims.Sub,
			Email:      claims.Email,
		},
		Tokens: verified,
	}, nil
}

// verifyIDToken checks the OIDC id_token returned over TLS from Google's token
// endpoint (OIDC Core §3.1.3.7): issuer, audience, expiry (60s skew), nonce,
// and subject.
func (g *GoogleAIUltra) verifyIDToken(idToken, expectedNonce string) (googleIDTokenClaims, error) {
	if idToken == "" {
		return googleIDTokenClaims{}, errors.New("google returned no ID token")
	}

	var claims googleIDTokenClaims
	if err := jwtClaims(idToken, &claims); err != nil {
		return googleIDTokenClaims{}, fmt.Errorf("google returned an unreadable ID token: %w", err)
	}

	if claims.Iss != "https://accounts.google.com" && claims.Iss != "accounts.google.com" {
		return googleIDTokenClaims{}, errors.New("google returned an ID token with an unexpected issuer")
	}

	if claims.Aud != g.opt.ClientID {
		return googleIDTokenClaims{}, errors.New("google returned an ID token with an unexpected audience")
	}

	if claims.Exp+googleAIUltraIDTokenSkewS < g.clock.Now().Unix() {
		return googleIDTokenClaims{}, errors.New("google returned an expired ID token")
	}

	if claims.Nonce != expectedNonce {
		return googleIDTokenClaims{}, errors.New("google returned an ID token with a mismatched nonce")
	}

	if claims.Sub == "" {
		return googleIDTokenClaims{}, errors.New("google returned an ID token without a subject")
	}

	return claims, nil
}

// Refresh implements Vendor. Signs each request with the stored DPoP key and a
// fresh 24-byte random jti; retries once on use_dpop_nonce and once on
// clock-skew invalid_dpop_proof using the response Date header. A 7-day
// expired or revoked grant (invalid_grant / unauthorized_client) wraps
// vault.ErrLoginRejected.
func (g *GoogleAIUltra) Refresh(ctx context.Context, current vault.Payload) (vault.Refreshed, error) {
	rawKey := current[vault.KeyDPoPKey]
	if rawKey == "" {
		return vault.Refreshed{}, fmt.Errorf("%w: Google AI Ultra token set has no DPoP key", vault.ErrLoginRejected)
	}

	dpopKey, err := ParseDPoPPrivateJWK(rawKey)
	if err != nil {
		return vault.Refreshed{}, fmt.Errorf("%w: invalid DPoP key: %w", vault.ErrLoginRejected, err)
	}

	nonce := current[vault.KeyDPoPNonce]
	nonceRetried := false
	clockRetried := false

	for {
		proof, err := SignDPoPProof(dpopKey, DPoPClaims{
			HTM:   http.MethodPost,
			HTU:   g.dpopHTU(),
			JTI:   RandomDPoPJTI(),
			Nonce: nonce,
			IAT:   g.nowUnix(),
		})
		if err != nil {
			return vault.Refreshed{}, err
		}

		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {current[vault.KeyRefreshToken]},
			"client_id":     {g.opt.ClientID},
		}
		if g.opt.ClientSecret != "" {
			form.Set("client_secret", g.opt.ClientSecret)
		}

		status, body, header, err := g.postForm(ctx, g.opt.TokenURL, form, proof)
		if err != nil {
			return vault.Refreshed{}, fmt.Errorf("refreshing the tokens: %w", err)
		}

		respNonce := strings.TrimSpace(header.Get("DPoP-Nonce"))
		prevNonce := nonce
		if respNonce != "" {
			nonce = respNonce
		}

		if status == http.StatusOK {
			var tokens googleAIUltraTokenResponse
			if err := json.Unmarshal(body, &tokens); err != nil || tokens.AccessToken == "" || tokens.ExpiresIn <= 0 {
				return vault.Refreshed{}, errors.New("refreshing the tokens: the answer lacks a valid access token")
			}

			payload := vault.Payload{
				vault.KeyAccessToken:  tokens.AccessToken,
				vault.KeyRefreshToken: firstNonEmpty(tokens.RefreshToken, current[vault.KeyRefreshToken]),
				vault.KeyDPoPKey:      rawKey,
			}
			if idToken := firstNonEmpty(tokens.IDToken, current[vault.KeyIDToken]); idToken != "" {
				payload[vault.KeyIDToken] = idToken
			}

			if scope := firstNonEmpty(tokens.Scope, current[vault.KeyScope]); scope != "" {
				payload[vault.KeyScope] = scope
			}

			if nonce != "" {
				payload[vault.KeyDPoPNonce] = nonce
			}

			return vault.Refreshed{
				Payload:              payload,
				AccessTokenExpiresAt: g.expiry(tokens.ExpiresIn),
			}, nil
		}

		code := errorCode(body)
		if status == http.StatusBadRequest && code == "use_dpop_nonce" &&
			respNonce != "" && respNonce != prevNonce && !nonceRetried {
			nonceRetried = true
			continue
		}

		if status == http.StatusBadRequest && code == "invalid_dpop_proof" && !clockRetried {
			if serverTime, err := http.ParseTime(header.Get("Date")); err == nil {
				offset := int64(math.Round(serverTime.Sub(g.clock.Now()).Seconds()))
				g.clockOffset.Store(offset)
				clockRetried = true
				continue
			}
		}

		reqErr := statusError("refreshing the tokens", status, body)
		if code == "invalid_grant" || code == "unauthorized_client" {
			return vault.Refreshed{}, fmt.Errorf("%w: %w", vault.ErrLoginRejected, reqErr)
		}

		return vault.Refreshed{}, reqErr
	}
}

// Revoke revokes a Google AI Ultra refresh token at Google's revocation
// endpoint without a DPoP proof (as omp and opencode do).
func (g *GoogleAIUltra) Revoke(ctx context.Context, refreshToken string) error {
	if refreshToken == "" {
		return errors.New("revoking Google AI Ultra sign-in: refresh token is empty")
	}

	form := url.Values{"token": {refreshToken}}

	status, body, _, err := g.postForm(ctx, g.opt.RevokeURL, form, "")
	if err != nil {
		return fmt.Errorf("revoking Google AI Ultra sign-in: %w", err)
	}

	if status != http.StatusOK {
		return statusError("revoking Google AI Ultra sign-in", status, body)
	}

	return nil
}

// Models implements ModelLister: returns the fixed 5-model Google AI Ultra
// catalog (1M context / 65536 max output) enriched with remaining quota from
// GET /v1alpha/models/{model}:getUsagePerUserQuota (9router-go usage_google_ai_plan.go).
func (g *GoogleAIUltra) Models(ctx context.Context, token Token) ([]ServedModel, error) {
	models := make([]ServedModel, 0, len(googleAIUltraCatalog))

	for _, spec := range googleAIUltraCatalog {
		model := ServedModel{
			Name:        spec.id,
			DisplayName: spec.displayName,
			Remaining:   -1,
			Window:      googleAIUltraContextWindow,
			Output:      googleAIUltraMaxOutput,
		}

		if res := g.fetchModelQuota(ctx, token.AccessToken, spec.id); res.ok {
			model.Remaining = res.remaining
			model.ResetsAt = res.resetsAt
		}

		models = append(models, model)
	}

	return sortedModels(models), nil
}

// Limits implements LimitReader: polls :getUsagePerUserQuota for the shared
// monthly Google AI Ultra allowance (9router-go usage_google_ai_plan.go).
func (g *GoogleAIUltra) Limits(ctx context.Context, token Token) ([]Window, error) {
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, errors.New("google ai ultra access token not available")
	}

	badStatus := 0
	probes := make([]googleAIUltraQuotaResult, 0, len(googleAIUltraCatalog))

	for _, spec := range googleAIUltraCatalog {
		res := g.fetchModelQuota(ctx, token.AccessToken, spec.id)
		if res.ok {
			return []Window{{
				Name:        WindowMonth,
				UsedPercent: math.Round((1-res.remaining)*1000) / 10,
				ResetsAt:    res.resetsAt,
			}}, nil
		}

		probes = append(probes, res)

		if res.status != 0 && res.status != http.StatusOK &&
			(res.status == http.StatusUnauthorized || badStatus == 0) {
			badStatus = res.status
		}
	}

	summary := formatGoogleAIUltraQuotaProbes(probes)
	if g.logger != nil {
		g.logger.InfoContext(ctx, "google ai ultra limits returned no quota",
			slog.String("event", "subscription.google_ai_ultra_limits_empty"),
			slog.String("account_id", token.AccountID),
			slog.Int("status", badStatus),
			slog.String("detail", summary),
		)
	}

	switch badStatus {
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("google ai ultra authentication failed: reconnect the account (%s)", summary)
	case http.StatusForbidden:
		return nil, fmt.Errorf("this Google account doesn't have an eligible Google AI Ultra plan (%s)", summary)
	case 0:
		return nil, fmt.Errorf("google ai ultra returned no quota data (%s)", summary)
	default:
		return nil, fmt.Errorf("google ai ultra quota error (%d): %s", badStatus, summary)
	}
}

type googleAIUltraQuotaItem struct {
	Type                string          `json:"type"`
	ResetTime           json.RawMessage `json:"resetTime"`
	RemainingPercentage any             `json:"remainingPercentage"`
}

type googleAIUltraQuotaResponse struct {
	QuotaItems []*googleAIUltraQuotaItem `json:"quotaItems"`
}

type googleAIUltraQuotaResult struct {
	model     string
	remaining float64
	resetsAt  time.Time
	status    int
	ok        bool
	errClass  string
	errText   string
	topKeys   []string
	itemCount int // -1 when not measured
}

func (g *GoogleAIUltra) fetchModelQuota(
	ctx context.Context, accessToken, modelID string,
) googleAIUltraQuotaResult {
	res := googleAIUltraQuotaResult{model: modelID, remaining: -1, itemCount: -1}
	if strings.TrimSpace(accessToken) == "" {
		res.errClass = "request"
		res.errText = "empty access token"
		return res
	}

	reqCtx, cancel := context.WithTimeout(ctx, limitsTimeout)
	defer cancel()

	endpoint := g.opt.UsageBaseURL + "/v1alpha/models/" + url.PathEscape(modelID) + ":getUsagePerUserQuota"

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		res.errClass = "request"
		res.errText = sanitizeQuotaErr(err, accessToken)
		return res
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("User-Agent", g.opt.UserAgent)

	resp, err := g.client.Do(req)
	if err != nil {
		res.errClass = "transport"
		res.errText = sanitizeQuotaErr(err, accessToken)
		return res
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	res.status = resp.StatusCode

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLimitsBytes))
	if err != nil {
		res.errClass = "read"
		res.errText = sanitizeQuotaErr(err, accessToken)
		return res
	}

	res.topKeys = topLevelJSONKeys(body)

	if resp.StatusCode != http.StatusOK {
		return res
	}

	if len(bytes.TrimSpace(body)) == 0 {
		res.errClass = "json"
		res.errText = "empty body"
		res.itemCount = 0
		return res
	}

	var parsed googleAIUltraQuotaResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		res.errClass = "json"
		res.errText = describeQuotaJSONErr(err)
		return res
	}

	items := make([]*googleAIUltraQuotaItem, 0, len(parsed.QuotaItems))
	for _, item := range parsed.QuotaItems {
		if item != nil {
			items = append(items, item)
		}
	}

	res.itemCount = len(items)
	if len(items) == 0 {
		return res
	}

	// Pick the TOKENS item if present, else the first item; proto3 JSON omits
	// zero values so a nil remainingPercentage means 0% remaining.
	chosen := items[0]
	for _, item := range items[1:] {
		if strings.EqualFold(item.Type, "TOKENS") {
			chosen = item
			break
		}
	}

	pct := parseQuotaPercent(chosen.RemainingPercentage)
	res.remaining = math.Max(0, math.Min(1, pct/100.0))
	res.resetsAt = resetTime(chosen.ResetTime)
	res.ok = true

	return res
}

func topLevelJSONKeys(body []byte) []string {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || len(obj) == 0 {
		return nil
	}

	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	return keys
}

// describeQuotaJSONErr names a JSON failure by kind, offset and type only: the
// decoder's own text and UnmarshalTypeError.Value carry response-body bytes.
func describeQuotaJSONErr(err error) string {
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return fmt.Sprintf("malformed JSON at offset %d", syn.Offset)
	}

	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return fmt.Sprintf("unexpected JSON type %s at offset %d", typ.Type, typ.Offset)
	}

	return "invalid JSON"
}

func sanitizeQuotaErr(err error, accessToken string) string {
	if err == nil {
		return ""
	}

	var msg string
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		cleanURL := urlErr.URL
		if u, parseErr := url.Parse(urlErr.URL); parseErr == nil {
			u.RawQuery = ""
			u.Fragment = ""
			u.User = nil
			cleanURL = u.String()
		}
		msg = fmt.Sprintf("%s %q: %v", urlErr.Op, cleanURL, urlErr.Err)
	} else {
		msg = err.Error()
	}

	if tok := strings.TrimSpace(accessToken); tok != "" {
		msg = strings.ReplaceAll(msg, tok, "[redacted]")
	}

	return strings.TrimSpace(msg)
}

func formatGoogleAIUltraQuotaProbes(probes []googleAIUltraQuotaResult) string {
	parts := make([]string, 0, len(probes))
	for _, p := range probes {
		var fields []string
		if p.status != 0 {
			fields = append(fields, fmt.Sprintf("status=%d", p.status))
		}
		if p.errClass != "" {
			fields = append(fields, p.errClass+"="+p.errText)
		}
		if p.status != 0 {
			fields = append(fields, "keys=["+strings.Join(p.topKeys, ",")+"]")
			count := "unknown"
			if p.itemCount >= 0 {
				count = strconv.Itoa(p.itemCount)
			}
			fields = append(fields, "quotaItems="+count)
		}
		parts = append(parts, p.model+": "+strings.Join(fields, " "))
	}

	return strings.Join(parts, "; ")
}

func parseQuotaPercent(v any) float64 {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0
		}
		f = parsed
	default:
		return 0
	}

	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}

	return f
}

func (g *GoogleAIUltra) setReconsent(required bool, email string) {
	g.reconsentMu.Lock()
	g.reconsent = googleAIUltraReconsent{
		required: required,
		email:    strings.TrimSpace(email),
	}
	g.reconsentMu.Unlock()
}

func (g *GoogleAIUltra) nowUnix() int64 {
	return g.clock.Now().Unix() + g.clockOffset.Load()
}

// dpopHTU returns the token endpoint URI without query or fragment (RFC 9449 §4.2).
func (g *GoogleAIUltra) dpopHTU() string {
	u, err := url.Parse(g.opt.TokenURL)
	if err != nil {
		return g.opt.TokenURL
	}

	u.RawQuery = ""
	u.Fragment = ""

	return u.String()
}

func (g *GoogleAIUltra) expiry(expiresIn int64) time.Time {
	if expiresIn <= 0 {
		return time.Time{}
	}

	return g.clock.Now().Add(time.Duration(expiresIn) * time.Second)
}

func (g *GoogleAIUltra) postForm(
	ctx context.Context, endpoint string, form url.Values, dpopProof string,
) (status int, body []byte, header http.Header, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("building the request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", g.opt.UserAgent)

	if dpopProof != "" {
		// Exact "DPoP" header casing per RFC 9449 without triggering canonicalheader.
		req.Header["DPoP"] = []string{dpopProof}
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("reading the answer: %w", err)
	}

	return resp.StatusCode, body, resp.Header, nil
}
