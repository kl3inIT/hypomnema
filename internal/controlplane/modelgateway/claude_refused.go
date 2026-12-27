package modelgateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

// A Claude account Anthropic refused for good (issue #1763): the one account is taken out of use until the owner
// turns it on again, with Anthropic's code and short words and when, as sub2api keeps the error of an account refused
// for good instead of a timed rest (backend/internal/service/ratelimit_service.go:433-583). Only the answers Claude
// Code itself reads as an account gone are matched, in its words (2.1.322):
//
//   - a revoked token: a 401 whose message starts "OAuth access token has been revoked" or "OAuth token has been
//     revoked" (its serverAuthDenial `^OAuth (?:access )?token has been revoked\b` for an authentication_error or a
//     permission_error), once the refresh did not bring it back (retryRefused): the fresh token was refused too, or
//     the token can never be renewed (ErrCannotRenew), its refresh token refused as a dead grant (Claude Code's
//     known_dead_refresh_token, subscription.claudeGrantDead) or a setup token, which has none (sub2api errors a
//     setup-token account on its 401, gateway_rotated_token_test.go:82). Claude Code reads such a 401 after a
//     refresh token known dead as refused_credential_revoked. A refresh that works, or fails for another cause (an
//     invalid scope, an account on hold, the endpoint out of reach), keeps the rest it had (sub2api rests an OAuth 401
//     that a refresh may fix, ratelimit_service.go:483-538);
//   - a disabled organization or OAuth disallowed for the organization: a 403 permission_error whose code is
//     organization_disabled or oauth_not_allowed_for_organization (read where Claude Code reads it:
//     error.details.error_code, error.error_code, error.code) or whose words say "organization has been disabled"
//     (Claude Code's isOrganizationDisabled; sub2api ratelimit_service.go:435-439) or "not allowed for this
//     organization" (issue #1915; OpenClaw src/agents/failover/message-patterns.ts:90-97 classifies "not allowed for
//     this organization" as auth_permanent; OmniRoute open-sse/services/usage/claude.ts:404-416 reads
//     oauth_not_allowed_for_organization as refusing every OAuth call for the account; sub2api
//     ratelimit_service.go:571-583,1015-1059 disables Anthropic accounts on 403).
//
// Production got the disabled organization's words on a 400 too (issue #2895), as sub2api reads them
// (ratelimit_service.go:434-438), so they are read on both statuses, whatever the type beside them.
//
// The account is taken off only while the token set refused is still its current one (orchestration.TakeAccountOff):
// a 401 that comes back after the owner signed it in again records nothing.
//
// Everything else rests as before (claudeCool): another 401 or 403, a 429 and any server error. 9router-go reads
// every 401 and 403 as one credential failure that rests (internal/errclass/classify.go classifyType, classifyStatus):
// nothing there tells an account gone, so this stays Claude's.

// claudeRevokedText is how Anthropic's message for a revoked token starts.
var claudeRevokedText = regexp.MustCompile(`^OAuth (?:access )?token has been revoked\b`)

// claudeOrgDisabled* and claudeOAuthNotAllowed* say an organization was disabled or refuses OAuth for this account.
const (
	claudeOrgDisabledText     = "organization has been disabled"
	claudeOrgDisabledCode     = "organization_disabled"
	claudeOAuthNotAllowedText = "not allowed for this organization"
	claudeOAuthNotAllowedCode = "oauth_not_allowed_for_organization"
)

// claudeRefusedForGood reports whether an answer of Anthropic's refuses its account for good, and its code and short
// words to keep; stood says a 401 stood after the refresh (retryRefused).
func claudeRefusedForGood(status int, body []byte, stood bool) (string, string, bool) {
	var answer struct {
		Error struct {
			Type      string `json:"type"`
			Message   string `json:"message"`
			ErrorCode string `json:"error_code"`
			Code      string `json:"code"`
			Details   struct {
				ErrorCode string `json:"error_code"`
			} `json:"details"`
		} `json:"error"`
	}

	if json.Unmarshal(body, &answer) != nil {
		return "", "", false
	}

	e := answer.Error
	message := strings.TrimSpace(e.Message)

	// The code where Claude Code reads it, the first given.
	code := e.Details.ErrorCode
	for _, c := range []string{e.ErrorCode, e.Code} {
		if code == "" {
			code = c
		}
	}

	label := strings.TrimSpace(e.Type + " " + code)

	disabled := code == claudeOrgDisabledCode || strings.Contains(strings.ToLower(message), claudeOrgDisabledText)

	switch status {
	case http.StatusBadRequest:
		return label, message, disabled
	case http.StatusUnauthorized:
		auth := e.Type == "authentication_error" || e.Type == "permission_error"

		return label, message, stood && auth && claudeRevokedText.MatchString(message)
	case http.StatusForbidden:
		refusesOAuth := code == claudeOAuthNotAllowedCode ||
			strings.Contains(strings.ToLower(message), claudeOAuthNotAllowedText)

		return label, message, e.Type == "permission_error" && (disabled || refusesOAuth)
	default:
		return "", "", false
	}
}

// claudeCreditsCode and claudeCreditsText say a plan covers a model only with usage credits (issue #2895).
const (
	claudeCreditsCode = "credits_required"
	claudeCreditsText = "usage credits are required"
)

// claudeNeedsCredits reports whether Anthropic refused one model for want of usage credits, on a 429 that reads as a
// throttle otherwise. sub2api rests that model alone, since resting the account "would unnecessarily stop Sonnet,
// Opus, and Haiku" (backend/internal/service/ratelimit_service.go:1649-1700 persistAnthropicFableCreditsRequired).
func claudeNeedsCredits(failure *claude.Failure) bool {
	return failure.Detail == claudeCreditsCode || (failure.Type == "rate_limit_error" &&
		strings.Contains(strings.ToLower(failure.Message), claudeCreditsText))
}

// claudeModelResting is the answer of an account whose model rests (claudeNeedsCredits): a 429 Anthropic is not asked
// for, so the request goes on to the next account; nil when the model does not rest.
func (s *Server) claudeModelResting(ctx context.Context, token AccountToken, model string) *http.Response {
	now := s.svc.clock.Now()

	rest := s.accountState.modelRest(token.AccountID, model, now)
	if rest.Until.IsZero() {
		return nil
	}

	noteRefusalCode(ctx, rest.Code)

	return openAIError(http.StatusTooManyRequests, "rate_limit_error", codeModelResting,
		"the Claude account rests for model "+model+" after Anthropic refused it", rest.Until.Sub(now))
}

// RefusedAccounts is Subscriptions that can take one account out of use after its vendor refused it for good, until
// the owner turns it on again (issue #1763).
type RefusedAccounts interface {
	// TakeAccountOff takes the account out of use while token (its version) is still the account's current token set;
	// reason is the provider's code and message, which it keeps short and without secrets. An account already off
	// stays as it is. taken says this call took it out of use.
	TakeAccountOff(ctx context.Context, runtime string, token AccountToken, reason string) (taken bool, err error)
}

// takeAccountOff takes an account out of use after its vendor refused it for good (issue #1763); false when the
// accounts cannot, so the account rests as for any refusal. Only the account is logged: the words are the store's to
// keep short and clean of secrets.
func (s *Server) takeAccountOff(ctx context.Context, runtime string, token AccountToken, code, message string) bool {
	refused, ok := s.accounts.(RefusedAccounts)
	if !ok {
		return false
	}

	reason := joinCodeAndText(ctx, code, message)

	taken, err := refused.TakeAccountOff(context.WithoutCancel(ctx), runtime, token, reason)
	if err != nil {
		s.logger.ErrorContext(ctx, "taking an account refused for good out of use",
			slog.String("event", "modelgateway.account_off_failed"), slog.String("account_id", token.AccountID),
			slog.String("error", err.Error()))

		return false
	}

	// Logged only when this refusal took it off: a late one for a token set signed in over, or an account already off,
	// changed nothing (review of PR #1768).
	if taken {
		s.logger.WarnContext(ctx, "an account refused for good is out of use",
			slog.String("event", "modelgateway.account_off"), slog.String("account_id", token.AccountID))
	}

	return true
}
