// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package modelgateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/googleinteractions"
)

// The Google AI Ultra subscription adapter (issue #2533): serves Gemini models
// on the user's Google AI Ultra plan over Google's Interactions API
// (POST /v1beta/interactions:createPerUserQuota) with plain Bearer auth (no
// DPoP on model calls), a 60-minute request timeout, thought-signature replay,
// and Google's 3-way 429 / 4-way 403 / 5xx error matrix. Completely separate
// from Antigravity.
//
// Primary references read on 2026-12-10
// (docs/research/2026-12-10-google-ai-ultra-provider.md):
//   - omp (can1357/oh-my-pi, 925afcc839):
//     packages/ai/src/providers/google-interactions.ts,
//     packages/catalog/src/compat/rules/providers/google-ai-ultra.kdl;
//   - opencode (anomalyco/opencode, ed4b4676):
//     packages/core/src/plugin/provider/google-ai-plan.ts;
//   - pi (badlogic/pi-mono, b097416cc):
//     packages/ai/src/api/google-interactions.ts,
//     packages/ai/src/api/google-interactions-errors.ts,
//     packages/ai/catalog/providers/google-ai-ultra.ts.

const (
	googleAIUltraKind    = "google_ai_ultra_subscription"
	googleAIUltraRuntime = "google-ai-ultra"

	// googleAIUltraTimeout is the 60-minute request timeout Google requires
	// clients to allow for Interactions API calls (opencode google-ai-plan.ts:140-141).
	googleAIUltraTimeout   = 60 * time.Minute
	googleAIUltraDefaultUA = "opencode/2.5.1"

	googleAIUltraContextWindow int64 = 1_048_576
	googleAIUltraMaxOutput     int64 = googleinteractions.MaxOutputTokens
)

type googleAIUltraModelSpec struct {
	window  int64
	output  int64
	efforts []string
}

// googleAIUltraCatalog is the fixed 5-model roster for Google AI Ultra
// (9router-go registry_models.go:166-167, caps_tables.go:701-719).
var googleAIUltraCatalog = map[string]googleAIUltraModelSpec{
	"gemini-4-hydrogen": {
		window:  googleAIUltraContextWindow,
		output:  googleAIUltraMaxOutput,
		efforts: []string{"low", "medium", "high", "xhigh"},
	},
	"gemini-4-neon": {
		window:  googleAIUltraContextWindow,
		output:  googleAIUltraMaxOutput,
		efforts: []string{"low", "medium", "high", "xhigh"},
	},
	"gemini-4-carbon": {
		window:  googleAIUltraContextWindow,
		output:  googleAIUltraMaxOutput,
		efforts: []string{"low", "medium", "high"},
	},
	"gemini-3.5-flash-lite": {
		window:  googleAIUltraContextWindow,
		output:  googleAIUltraMaxOutput,
		efforts: []string{"minimal", "low", "medium", "high"},
	},
	"gemini-flash-lite-latest": {
		window:  googleAIUltraContextWindow,
		output:  googleAIUltraMaxOutput,
		efforts: []string{"minimal", "low", "medium", "high"},
	},
}

func googleAIUltraModelSpecOf(upstream string) (googleAIUltraModelSpec, bool) {
	spec, ok := googleAIUltraCatalog[upstream]
	return spec, ok
}

// googleAIUltraState holds in-memory state for Google AI Ultra requests: the
// thought-signature replay cache, User-Agent, and retry delay schedules.
type googleAIUltraState struct {
	userAgent         string
	signatures        *antigravitySignatures
	propagationDelays []time.Duration
	transientDelays   []time.Duration
}

func newGoogleAIUltraState(userAgent string, now func() time.Time) *googleAIUltraState {
	if userAgent == "" {
		userAgent = googleAIUltraDefaultUA
	}

	return &googleAIUltraState{
		userAgent:         userAgent,
		signatures:        newAntigravitySignatures(now),
		propagationDelays: googleinteractions.PermissionPropagationDelays,
		transientDelays:   googleinteractions.TransientRetryDelays,
	}
}

func ultraSignatureKey(model, callID string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || callID == "" {
		return ""
	}

	return m + "\x00" + callID
}

func (u *googleAIUltraState) keepSignature(model, callID, signature string) {
	u.signatures.Keep(ultraSignatureKey(model, callID), signature)
}

func (u *googleAIUltraState) signature(model, callID string) string {
	return u.signatures.Signature(ultraSignatureKey(model, callID))
}

// googleAIUltraSubscription serves chat from Google's Interactions API.
type googleAIUltraSubscription struct{}

func (googleAIUltraSubscription) declared() bool { return false }

func (googleAIUltraSubscription) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: provider %q has no accounts to run under", ErrNoAccount, call.upstream.Provider)
	}

	model := call.upstream.Model
	now := s.svc.clock.Now()
	// Google's usage call is asked per model, so the reading is kept per model; every model's answer is the same
	// account-wide allowance (omp usage/google-ai-ultra.ts:127-130), so a model near it means the account is.
	nearQuota := func(token AccountToken) bool { return s.accountState.nearQuota(token.AccountID, model, now) }

	resp, err := s.underModelAccounts(ctx, googleAIUltraRuntime, forModel{}, "", nearQuota, s.modelReset(model),
		func(token AccountToken) (*http.Response, error) {
			return s.googleAIUltraAttempt(ctx, call, token)
		})
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", call.upstream.Provider, err)
	}

	return resp, nil
}

// googleAIUltraModelResting is the answer of an account whose model rests after a high-demand or transient overload:
// a 429 Google is not asked for, so the request moves on to the next account (codexResting, qoderModelResting);
// nil when the model does not rest.
func (s *Server) googleAIUltraModelResting(token AccountToken, model string) *http.Response {
	now := s.svc.clock.Now()

	until := s.accountState.restsUntil(token.AccountID, model, now)
	if until.IsZero() {
		return nil
	}

	return openAIError(http.StatusTooManyRequests, "rate_limit_error", codeModelResting,
		fmt.Sprintf("the Google AI Ultra account rests for model %s after Google refused it", model), until.Sub(now))
}

func (s *Server) googleAIUltraAttempt(
	ctx context.Context, call chatCall, token AccountToken,
) (*http.Response, error) {
	model := call.upstream.Model
	if resting := s.googleAIUltraModelResting(token, model); resting != nil {
		return resting, nil
	}

	built, err := googleinteractions.BuildRequest(call.req.raw, googleinteractions.Options{
		Model:      model,
		Signatures: s.googleAIUltra.signature,
	})
	if err != nil {
		return openAIError(http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error(), 0), nil
	}

	var (
		propTry      int
		transientTry int
	)

	for {
		resp, err := s.googleAIUltraPost(ctx, call.upstream.Provider, token, built.Body)
		if err == nil && resp.StatusCode == http.StatusUnauthorized {
			resp, err = s.retryRefusedAccount(ctx, resp, &token, forModel{}, true,
				func(fresh AccountToken) (*http.Response, error) {
					return s.googleAIUltraPost(ctx, call.upstream.Provider, fresh, built.Body)
				})
		}

		if err != nil {
			return nil, err
		}

		if resp.StatusCode == http.StatusOK {
			return s.googleAIUltraTranslate(ctx, call, token, built, resp)
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		_ = resp.Body.Close()

		failure := googleinteractions.ClassifyErrorAt(resp.StatusCode, resp.Header, body, model, s.svc.clock.Now())

		// 403 permission propagation: retry in-place [2s, 4s, 8s, 15s] (9router-go google_ai_plan.go:61,86).
		if failure.Class == googleinteractions.ClassPermissionPropagation &&
			propTry < len(s.googleAIUltra.propagationDelays) {
			delay := s.googleAIUltra.propagationDelays[propTry]
			propTry++

			if !waitFor(ctx, delay) {
				return nil, fmt.Errorf("calling Google AI Ultra: %w", ctx.Err())
			}

			continue
		}

		// 503/504 transient: at most 2 retries [2s, 4s] because admitted requests are charged
		// (omp google-interactions.ts:325, opencode google-ai-plan.ts:223-233).
		if failure.Class == googleinteractions.ClassTransient &&
			transientTry < len(s.googleAIUltra.transientDelays) {
			delay := s.googleAIUltra.transientDelays[transientTry]
			transientTry++

			if !waitFor(ctx, delay) {
				return nil, fmt.Errorf("calling Google AI Ultra: %w", ctx.Err())
			}

			continue
		}

		return s.googleAIUltraRefused(ctx, token, model, failure)
	}
}

func (s *Server) googleAIUltraPost(
	ctx context.Context, provider string, token AccountToken, body []byte,
) (*http.Response, error) {
	address := s.googleAIUltraURL + googleinteractions.PerUserQuotaPath

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request to Google AI Ultra: %w", err)
	}

	// Plain Bearer auth (no DPoP on model calls) and plain <harness>/<semver> User-Agent.
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", s.googleAIUltra.userAgent)

	resp, err := s.doAccount(ctx, provider, googleAIUltraRuntime, token, s.googleAIUltraClient, req)
	if err != nil {
		return nil, fmt.Errorf("calling Google AI Ultra: %w", err)
	}

	return resp, nil
}

func (s *Server) googleAIUltraTranslate(
	ctx context.Context, call chatCall, token AccountToken, built googleinteractions.Request, resp *http.Response,
) (*http.Response, error) {
	s.readQuota(ctx, token.AccountID)

	stream := googleinteractions.NewStream(s.svc.newID("chatcmpl"), s.svc.clock.Now().Unix(), call.model, built.Names).
		WithUpstreamModel(call.upstream.Model)
	stream.KeepSignatures(s.googleAIUltra.keepSignature)

	return s.translated(ctx, call, resp, translation{
		event:      stream.Event,
		finished:   stream.Finished,
		completion: stream.Completion,
		failed:     func() bool { return stream.Failed() != nil },
		opened:     func() { s.accountState.served(token.AccountID) },
		refusal: func(rest bool) *http.Response {
			failure := stream.Failed()
			if failure == nil {
				failure = &googleinteractions.Failure{
					Status:  http.StatusBadGateway,
					Code:    "upstream_truncated",
					Message: "Google AI Ultra ended its answer early",
					Class:   googleinteractions.ClassUpstream,
				}
			}

			if !rest {
				return openAIError(failure.Status, typeServer, failure.Code, failure.Message, 0)
			}

			ans, err := s.googleAIUltraRefused(ctx, token, call.upstream.Model, failure)
			if err != nil {
				if stop, ok := errors.AsType[*accountRetryStopError](err); ok {
					return stop.resp
				}

				return openAIError(failure.Status, typeServer, failure.Code, failure.Message, 0)
			}

			return ans
		},
	})
}

// googleAIUltraCoolModel rests one model of a Google AI Ultra account after a high-demand or transient overload,
// keeping sibling models on the same account available (issue #2860; same pattern as codexCool, accounts.go:53,165-172).
func (s *Server) googleAIUltraCoolModel(
	ctx context.Context, token AccountToken, model string, f *googleinteractions.Failure, reset time.Time,
) {
	if model == "" {
		s.cool(ctx, googleAIUltraRuntime, token, f.Status, false, reset, CoolingOverloaded, f.Message)

		return
	}

	until, ok := s.coolingUntil(token, f.Status, false, reset, CoolingOverloaded)
	if !ok {
		return
	}

	if latest := s.svc.clock.Now().Add(maxModelRest); until.After(latest) {
		until = latest
	}

	reason := persistedUpstreamText(ctx, f.Message)
	s.accountState.rest(token.AccountID, model, until, CoolingOverloaded, reason)
	s.logger.WarnContext(ctx, "a model of an account rests",
		slog.String("event", "modelgateway.model_rests"), slog.String("account_id", token.AccountID),
		slog.String("model", model), slog.Time("until", until), slog.String("reason", reason))
}

// googleAIUltraRefused applies Google's partner error matrix for cooldowns and
// returns an OpenAI-formatted error response (or accountRetryStopError for
// terminal non-rotating failures like unavailable quota or client kill switch).
func (s *Server) googleAIUltraRefused(
	ctx context.Context, token AccountToken, model string, f *googleinteractions.Failure,
) (*http.Response, error) {
	now := s.svc.clock.Now()

	switch f.Class {
	case googleinteractions.ClassQuotaUnavailable:
		// Zero quota / not-on-plan: fail fast with 400, do NOT cool the account (9router-go google_ai_plan.go:1136-1138).
		return nil, &accountRetryStopError{
			resp: openAIRequestScopedError(http.StatusBadRequest, "quota_unavailable", f.Message),
		}

	case googleinteractions.ClassQuotaAllowance:
		// Monthly allowance pool exhausted: cool the whole account until reset (>= 300s). The reset is Google's
		// countdown to the month's end and is kept, not capped at maxProviderReset as other providers' resets are:
		// the allowance does not come back sooner, and omp blocks the account until the reset it states
		// (google-interactions.ts:480-494, usage/google-ai-ultra.ts:127-130).
		wait := quotaCooldown
		if f.RetryAfter >= googleinteractions.MinResetCountdown {
			wait = f.RetryAfter
		}

		s.park(ctx, googleAIUltraRuntime, token, now.Add(wait), CoolingUsageLimit, f.Message)

		return openAIError(http.StatusTooManyRequests, "rate_limit_error", "allowance_exhausted", f.Message, wait), nil

	case googleinteractions.ClassQuotaBurst:
		// Per-minute burst limit: short cooldown (15s default). It rests the account, not the model: per-user quota
		// counts every plan model against the one user, so omp reads any plan 429 as account-wide
		// (google-interactions.ts:448-452).
		wait := f.RetryAfter
		if wait <= 0 {
			wait = googleinteractions.DefaultBurstRetryAfter
		}

		s.park(ctx, googleAIUltraRuntime, token, now.Add(wait), CoolingRateLimit, f.Message)

		return openAIError(http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", f.Message, wait), nil

	case googleinteractions.ClassClientKillSwitch:
		// OAuth client disabled / unauthorized: stop immediately, do not refresh or rotate.
		return nil, &accountRetryStopError{
			resp: openAIRequestScopedError(http.StatusForbidden, "client_not_authorized", f.Message),
		}

	case googleinteractions.ClassScopeReconsent:
		s.cool(ctx, googleAIUltraRuntime, token, http.StatusForbidden, false, time.Time{}, CoolingAuth, f.Message)

		return openAIError(http.StatusForbidden, typeInvalidRequest, "scope_reconsent_required", f.Message, 0), nil

	case googleinteractions.ClassPlanIneligible:
		// Every 402 and every 403 no other class names: all three references read it as no eligible plan (pi
		// google-interactions-errors.ts:126-127, omp google-interactions.ts:507-511, opencode google-ai-plan.ts:466-469),
		// which only the owner fixes, so it rests as billing does.
		status := f.Status
		if status != http.StatusPaymentRequired && status != http.StatusForbidden {
			status = http.StatusForbidden
		}

		s.cool(ctx, googleAIUltraRuntime, token, status, false, time.Time{}, CoolingBilling, f.Message)

		return openAIError(status, typeInvalidRequest, "plan_ineligible", f.Message, 0), nil

	case googleinteractions.ClassUnsupportedLocation, googleinteractions.ClassModelUnsupported:
		return openAIRequestScopedError(http.StatusBadRequest, string(f.Class), f.Message), nil

	case googleinteractions.ClassPermissionPropagation:
		// Still provisioning after retries exhausted: transient 503, not an account problem (9router-go google_ai_plan.go:1153-1156).
		return openAIError(http.StatusServiceUnavailable, typeServer, "permission_propagation", f.Message, 0), nil

	case googleinteractions.ClassModelOverloaded:
		var reset time.Time
		if f.RetryAfter > 0 {
			reset = now.Add(f.RetryAfter)
		}

		s.googleAIUltraCoolModel(ctx, token, model, f, reset)

		return openAIError(http.StatusTooManyRequests, "rate_limit_error", "overloaded", f.Message, f.RetryAfter), nil

	case googleinteractions.ClassTransient:
		s.googleAIUltraCoolModel(ctx, token, model, f, time.Time{})

		return openAIError(f.Status, typeServer, f.Code, f.Message, 0), nil

	case googleinteractions.ClassUnauthorized:
		s.cool(ctx, googleAIUltraRuntime, token, http.StatusUnauthorized, false, time.Time{}, CoolingAuth, f.Message)

		return openAIError(http.StatusUnauthorized, typeInvalidRequest, "unauthorized", f.Message, 0), nil

	default:
		if f.Status >= http.StatusInternalServerError {
			code := classifyFailure(f.Status, []string{f.Code, f.Reason}, f.Message)
			s.cool(ctx, googleAIUltraRuntime, token, f.Status, false, time.Time{}, code, f.Message)

			return openAIError(f.Status, typeServer, f.Code, f.Message, 0), nil
		}

		return openAIError(f.Status, typeInvalidRequest, f.Code, f.Message, 0), nil
	}
}
