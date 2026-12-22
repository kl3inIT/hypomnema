// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package googleinteractions

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrorClass identifies the actionable category of a Google Interactions API failure,
// following Google's partner error matrix as implemented in omp
// (packages/ai/src/providers/google-interactions.ts:317-529), pi
// (packages/ai/src/api/google-interactions-errors.ts:27-130), and opencode
// (packages/core/src/plugin/provider/google-ai-plan.ts:206-254,435-491).
type ErrorClass string

const (
	// 429 three-way classes:
	// ClassQuotaUnavailable: zero quota for the model or feature; never resets, do not cool account.
	ClassQuotaUnavailable ErrorClass = "unavailable"
	// ClassQuotaAllowance: account-wide monthly pool exhausted; cool whole account until reset (>= 300s).
	ClassQuotaAllowance ErrorClass = "allowance"
	// ClassQuotaBurst: per-minute burst limit; short retry/cooldown (15s default).
	ClassQuotaBurst ErrorClass = "burst"
	// ClassModelOverloaded: 429 reporting model-specific high demand / overload; cools that model only.
	ClassModelOverloaded ErrorClass = "model_overloaded"

	// 403 four-way classes:
	// ClassPermissionPropagation: newly provisioned project permission propagation; retry in-place.
	ClassPermissionPropagation ErrorClass = "permission_propagation"
	// ClassScopeReconsent: token lacks per-user quota scope; user must re-consent.
	ClassScopeReconsent ErrorClass = "scope_reconsent"
	// ClassClientKillSwitch: OAuth client disabled or unauthorized; do not refresh or rotate.
	ClassClientKillSwitch ErrorClass = "client_kill_switch"
	// ClassPlanIneligible: Google account lacks an active Google AI Ultra plan.
	ClassPlanIneligible ErrorClass = "plan_ineligible"

	// Other status classes:
	// ClassUnauthorized: 401; refresh access token once and replay.
	ClassUnauthorized ErrorClass = "unauthorized"
	// ClassUnsupportedLocation: 400 region not supported.
	ClassUnsupportedLocation ErrorClass = "unsupported_location"
	// ClassModelUnsupported: 400 model or feature not supported on per-user quota.
	ClassModelUnsupported ErrorClass = "model_unsupported"
	// ClassTransient: 503/504; at most 2 retries (2s, 4s).
	ClassTransient ErrorClass = "transient"
	// ClassUpstream: uncategorized upstream error.
	ClassUpstream ErrorClass = "upstream"
)

const (
	// MinResetCountdown is the minimum retry wait treated as an allowance reset countdown.
	// Shorter default Retry-After values (e.g. 30s) must not be treated as the monthly reset
	// (omp google-interactions.ts:343, pi google-interactions-errors.ts:38, opencode google-ai-plan.ts:453).
	MinResetCountdown = 300 * time.Second
	// DefaultBurstRetryAfter is Google's recommended wait for a per-minute 429 without Retry-After
	// (opencode google-ai-plan.ts:218).
	DefaultBurstRetryAfter = 15 * time.Second
)

// Retry schedules from 9router-go (google_ai_plan.go:61,86) and partner docs:
//   - PermissionPropagationDelays: 403 propagation retries (4 attempts).
//   - TransientRetryDelays: 503/504 retries, max 2 because admitted requests are charged.
var (
	PermissionPropagationDelays = []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		15 * time.Second,
	}
	TransientRetryDelays = []time.Duration{
		2 * time.Second,
		4 * time.Second,
	}
)

const planDisplayName = "Google AI Ultra plan"

// googleRPCStatus maps google.rpc status names carried in Interactions error
// events to HTTP status codes (9router-go google_ai_plan.go:112-122).
var googleRPCStatus = map[string]int{
	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"NOT_FOUND":           http.StatusNotFound,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"INTERNAL":            http.StatusInternalServerError,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
}

// Failure is a classified error from a refused HTTP request or an in-stream SSE error frame.
type Failure struct {
	Status      int
	Code        string
	Message     string
	Reason      string
	Class       ErrorClass
	Retryable   bool
	CoolAccount bool
	RetryAfter  time.Duration
}

var (
	permissionPropagationPattern = regexp.MustCompile(`(?i)\bpropagation of the new permission may take a few minutes\b`)
	allowanceTextPattern         = regexp.MustCompile(
		`(?i)\bb?reached (?:your monthly|today's)\b[^\n]*?\b(?:allowance|limit)\b`,
	)
	sanitizedQuotaPattern = regexp.MustCompile(
		`(?i)\brate limit exceeded(?: for model \S+)? \((?:limit: (\d+) )?(?:tokens|requests|usage|allowance) per (?:month|day)\)`,
	)
	allowanceQuotaIDPattern    = regexp.MustCompile(`Month|Per30Days|Week|PerDay`)
	upgradeTierPattern         = regexp.MustCompile(`(?i)\bupgrade your tier\b`)
	retryInWordPattern         = regexp.MustCompile(`(?i)\bretry in\b`)
	retryDurationWholePattern  = regexp.MustCompile(`(?i)^((?:\d+(?:\.\d+)?[hms])+)$`)
	retryDurationInTextPattern = regexp.MustCompile(`(?i)\bretry in ((?:\d+(?:\.\d+)?[hms])+)`)
	retryDurationPartPattern   = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)([hms])`)
	insufficientScopesPattern  = regexp.MustCompile(`(?i)\binsufficient authentication scopes\b`)
	clientNotAuthorizedPattern = regexp.MustCompile(`(?i)\bOAuth client is not authorized\b`)
	unsupportedLocationPattern = regexp.MustCompile(
		`(?i)\blocation is not supported\b|\bnot available in your current location\b`,
	)
	notSupportedQuotaPattern = regexp.MustCompile(
		`(?i)not supported for per-user quota|(?:isn't|aren't) supported for this request`,
	)
	modelOverloadedPattern = regexp.MustCompile(
		`(?i)\b(?:experiencing high demand|high demand|overloaded|model_capacity_exhausted)\b`,
	)
)

type parsedError struct {
	message      string
	code         string
	numericCode  int
	reason       string
	hasQuota     bool
	quotaAllow   bool
	hasQuotaVal  bool
	quotaVal     int64
	retryDelay   time.Duration
	hasRetryInfo bool
}

// ClassifyError parses and classifies a non-2xx Interactions API response.
// For HTTP-date Retry-After headers, pass a non-zero clock to ClassifyErrorAt.
func ClassifyError(status int, headers http.Header, body []byte, modelID string) *Failure {
	return ClassifyErrorAt(status, headers, body, modelID, time.Time{})
}

// ClassifyErrorAt parses and classifies a non-2xx Interactions API response using now
// to interpret HTTP-date Retry-After headers.
func ClassifyErrorAt(status int, headers http.Header, body []byte, modelID string, now time.Time) *Failure {
	parsed := parseErrorBody(string(body))

	detail := strings.TrimSpace(parsed.message)
	if detail == "" {
		detail = strings.TrimSpace(string(body))
	}

	if detail == "" {
		detail = http.StatusText(status)
	}

	if detail == "" {
		detail = "unknown error"
	}

	f := &Failure{
		Status:  status,
		Code:    parsed.code,
		Message: detail,
		Reason:  parsed.reason,
		Class:   ClassUpstream,
	}

	switch status {
	case http.StatusTooManyRequests:
		classify429(f, parsed, detail, headers, now)
	case http.StatusForbidden:
		classify403(f, parsed, detail)
	case http.StatusPaymentRequired:
		f.Class = ClassPlanIneligible
	case http.StatusUnauthorized:
		f.Class = ClassUnauthorized
		f.Retryable = true
	case http.StatusBadRequest:
		switch {
		case unsupportedLocationPattern.MatchString(detail):
			f.Class = ClassUnsupportedLocation
			f.Message = "Gemini API access isn't available in your region (" + detail + ")"
		case notSupportedQuotaPattern.MatchString(detail):
			f.Class = ClassModelUnsupported
			f.Message = "This model or feature isn't available on the " + planDisplayName + ". Switch to another Gemini model."
		}
	case http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		f.Class = ClassTransient
		f.Retryable = true
		f.RetryAfter = TransientRetryDelays[0]
	}

	// Preserve modelID context when message has no detail.
	if f.Message == "" && modelID != "" {
		f.Message = fmt.Sprintf("model %s error (%d)", modelID, status)
	}

	return f
}

func classify429(f *Failure, parsed parsedError, detail string, headers http.Header, now time.Time) {
	wait, hasWait := statedWait(parsed, detail, headers, now)

	allowanceText := allowanceTextPattern.MatchString(detail)
	sanitized := sanitizedQuotaPattern.FindStringSubmatch(detail)
	upgradeOnly := upgradeTierPattern.MatchString(detail) && !retryInWordPattern.MatchString(detail) && !hasWait

	// 1. Zero-quota / not-on-plan: fail fast with 400, do not cool account (9router-go google_ai_plan.go:1136-1138).
	if (len(sanitized) > 1 && sanitized[1] == "0") ||
		(!allowanceText && ((parsed.hasQuotaVal && parsed.quotaVal == 0) || upgradeOnly)) {
		f.Class = ClassQuotaUnavailable
		f.Status = http.StatusBadRequest
		f.Message = "This model or feature isn't available on the " + planDisplayName + ". Switch to another Gemini model."
		f.Retryable = false
		f.CoolAccount = false
		f.RetryAfter = 0

		return
	}

	overloaded := strings.EqualFold(parsed.reason, "MODEL_CAPACITY_EXHAUSTED") ||
		modelOverloadedPattern.MatchString(detail)

	// 2. Monthly allowance exhausted: cool whole account until reset (>= 300s). A long wait alone does not say so
	// when Google names the model as out of capacity (issue #2863).
	if allowanceText || len(sanitized) > 0 || (parsed.hasQuota && parsed.quotaAllow) ||
		(!overloaded && hasWait && wait >= MinResetCountdown) {
		f.Class = ClassQuotaAllowance
		f.Retryable = false
		f.CoolAccount = true
		f.Message = "You've reached your monthly " + planDisplayName +
			" allowance in third-party apps. Every plan model shares it."

		// Ignore short default Retry-After (< 300s) for allowance exhaustion.
		if hasWait && wait >= MinResetCountdown {
			f.RetryAfter = wait
			f.Message += " It resets in about " + wait.String() + "."
		}

		return
	}

	// 3. Model-specific high demand / overload: cool that model only, not the account (issue #2860).
	if overloaded {
		f.Class = ClassModelOverloaded
		f.Retryable = true
		f.CoolAccount = false

		if hasWait && wait > 0 {
			f.RetryAfter = wait
		}

		return
	}

	// 4. Per-minute burst limit: short retry/cooldown.
	f.Class = ClassQuotaBurst
	f.Retryable = true
	f.CoolAccount = false
	f.Message = "Google is limiting requests right now: " + detail

	if hasWait && wait > 0 {
		f.RetryAfter = wait
	} else {
		f.RetryAfter = DefaultBurstRetryAfter
	}
}

func classify403(f *Failure, parsed parsedError, detail string) {
	switch {
	case permissionPropagationPattern.MatchString(detail):
		f.Class = ClassPermissionPropagation
		f.Status = http.StatusServiceUnavailable
		f.Message = "Google is still enabling the " + planDisplayName + " for this account. Try again in a minute."
		f.Retryable = true
		f.RetryAfter = PermissionPropagationDelays[0]
	case parsed.reason == "SERVICE_DISABLED" || clientNotAuthorizedPattern.MatchString(detail):
		f.Class = ClassClientKillSwitch
	case parsed.reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" || insufficientScopesPattern.MatchString(detail):
		f.Class = ClassScopeReconsent
		f.Message = "The " + planDisplayName +
			" access was not granted for this Google account. Reconnect and approve access."
	default:
		f.Class = ClassPlanIneligible
		f.Message = "This Google account doesn't have an eligible " + planDisplayName + " (https://ai.dev/ultra)."
	}
}

func statedWait(parsed parsedError, detail string, headers http.Header, now time.Time) (time.Duration, bool) {
	if parsed.hasRetryInfo {
		return parsed.retryDelay, true
	}

	if d, ok := parseRetryAfterHeader(headers, now); ok {
		return d, true
	}

	if d, ok := parseRetryInText(detail); ok {
		return d, true
	}

	return 0, false
}

func parseRetryAfterHeader(headers http.Header, now time.Time) (time.Duration, bool) {
	if headers == nil {
		return 0, false
	}

	raw := strings.TrimSpace(headers.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}

	if secs, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs >= 0 {
		return time.Duration(math.Round(secs * float64(time.Second))), true
	}

	if !now.IsZero() {
		if t, err := http.ParseTime(raw); err == nil {
			diff := t.Sub(now)
			if diff < 0 {
				diff = 0
			}

			return diff, true
		}
	}

	return 0, false
}

func parseRetryDuration(text string) (time.Duration, bool) {
	match := retryDurationWholePattern.FindStringSubmatch(strings.TrimSpace(text))
	if len(match) < 2 {
		return 0, false
	}

	return sumDurationParts(match[1])
}

func parseRetryInText(text string) (time.Duration, bool) {
	match := retryDurationInTextPattern.FindStringSubmatch(text)
	if len(match) < 2 {
		return 0, false
	}

	return sumDurationParts(match[1])
}

func sumDurationParts(expr string) (time.Duration, bool) {
	parts := retryDurationPartPattern.FindAllStringSubmatch(expr, -1)
	if len(parts) == 0 {
		return 0, false
	}

	var totalSeconds float64

	for _, part := range parts {
		val, err := strconv.ParseFloat(part[1], 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
			return 0, false
		}

		switch strings.ToLower(part[2]) {
		case "h":
			totalSeconds += val * 3600
		case "m":
			totalSeconds += val * 60
		case "s":
			totalSeconds += val
		}
	}

	return time.Duration(math.Round(totalSeconds * float64(time.Second))), true
}

// parseErrorBody reads Google's error payload from any of its three wire shapes:
//  1. A plain JSON object `{"error": {...}}`
//  2. A 1-element JSON array `[{"error": {...}}]` (401 and gateway 403s)
//  3. An SSE `event: error` / `data: {...}` frame
//
// Follows omp (google-interactions.ts:364-412) and pi (google-interactions-errors.ts:148-184).
func parseErrorBody(bodyText string) parsedError {
	candidates := []string{bodyText}
	for _, line := range strings.Split(bodyText, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			candidates = append(candidates, strings.TrimSpace(rest))
		}
	}

	for _, candidate := range candidates {
		trimmed := strings.TrimSpace(candidate)
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			continue
		}

		var raw any
		if json.Unmarshal([]byte(trimmed), &raw) != nil {
			continue
		}

		if arr, ok := raw.([]any); ok && len(arr) > 0 {
			raw = arr[0]
		}

		top, ok := raw.(map[string]any)
		if !ok {
			continue
		}

		errObj, ok := top["error"].(map[string]any)
		if !ok {
			continue
		}

		return extractParsedError(errObj)
	}

	return parsedError{}
}

func extractParsedError(errObj map[string]any) parsedError {
	var out parsedError

	if msg, ok := errObj["message"].(string); ok {
		out.message = msg
	}

	switch code := errObj["code"].(type) {
	case string:
		out.code = code
	case float64:
		out.numericCode = int(code)
		out.code = strconv.Itoa(out.numericCode)
	}

	if status, ok := errObj["status"].(string); ok && out.code == "" {
		out.code = status
	}

	details, _ := errObj["details"].([]any)
	for _, item := range details {
		detail, ok := item.(map[string]any)
		if !ok {
			continue
		}

		typeName, _ := detail["@type"].(string)

		if strings.HasSuffix(typeName, "google.rpc.ErrorInfo") {
			if reason, ok := detail["reason"].(string); ok && reason != "" {
				out.reason = reason
			}
		} else if out.reason == "" {
			if reason, ok := detail["reason"].(string); ok && reason != "" {
				out.reason = reason
			}
		}

		if strings.HasSuffix(typeName, "google.rpc.QuotaFailure") {
			if violations, ok := detail["violations"].([]any); ok {
				applyQuotaViolations(&out, violations)
			}
		}

		if strings.HasSuffix(typeName, "google.rpc.RetryInfo") {
			if delayStr, ok := detail["retryDelay"].(string); ok {
				if d, valid := parseRetryDuration(delayStr); valid {
					out.retryDelay = d
					out.hasRetryInfo = true
				}
			}
		}
	}

	return out
}

func applyQuotaViolations(out *parsedError, violations []any) {
	var chosen map[string]any

	for _, item := range violations {
		v, ok := item.(map[string]any)
		if !ok {
			continue
		}

		if chosen == nil {
			chosen = v
		}

		if qid, ok := v["quotaId"].(string); ok && allowanceQuotaIDPattern.MatchString(qid) {
			chosen = v

			break
		}
	}

	if chosen == nil {
		return
	}

	out.hasQuota = true
	if qid, ok := chosen["quotaId"].(string); ok && allowanceQuotaIDPattern.MatchString(qid) {
		out.quotaAllow = true
	}

	switch val := chosen["quotaValue"].(type) {
	case float64:
		out.quotaVal = int64(val)
		out.hasQuotaVal = true
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			out.quotaVal = n
			out.hasQuotaVal = true
		}
	}
}

func parseStreamError(raw json.RawMessage) *Failure {
	if len(raw) == 0 || string(raw) == "null" {
		return &Failure{
			Status:  http.StatusBadGateway,
			Code:    "upstream_error",
			Message: "google interactions stream error",
			Class:   ClassUpstream,
		}
	}

	var errObj map[string]any
	if json.Unmarshal(raw, &errObj) != nil {
		return &Failure{
			Status:  http.StatusBadGateway,
			Code:    "upstream_error",
			Message: strings.TrimSpace(string(raw)),
			Class:   ClassUpstream,
		}
	}

	parsed := extractParsedError(errObj)
	status := http.StatusBadGateway
	if parsed.numericCode >= 400 && parsed.numericCode <= 599 {
		status = parsed.numericCode
	} else if mapped, ok := googleRPCStatus[parsed.code]; ok {
		status = mapped
	}

	msg := strings.TrimSpace(parsed.message)
	if msg == "" {
		msg = "google interactions stream error"
	}

	code := parsed.code
	if code == "" {
		code = "upstream_error"
	}

	f := &Failure{
		Status:  status,
		Code:    code,
		Message: msg,
		Reason:  parsed.reason,
		Class:   ClassUpstream,
	}

	switch status {
	case http.StatusTooManyRequests:
		classify429(f, parsed, msg, nil, time.Time{})
	case http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		f.Class = ClassTransient
		f.Retryable = true
		f.RetryAfter = TransientRetryDelays[0]
	}

	return f
}
