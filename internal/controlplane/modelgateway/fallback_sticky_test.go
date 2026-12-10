package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type stickyClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stickyClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *stickyClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newStickyChatGateway(
	t *testing.T, clock *stickyClock, cfg modelgateway.Config, providers ...*httptest.Server,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)
	for i, p := range providers {
		n := i + 1
		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up-%d]\n",
			n, p.URL, n, n))
		require.NoError(t, err)
	}

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux}
}

// failingPrimary is a provider that answers status and body while fails holds, and the answer otherwise.
func failingPrimary(t *testing.T, fails *atomic.Bool, status int, body string) (*httptest.Server, *seen) {
	t.Helper()

	return provider(t, func(w http.ResponseWriter, r *http.Request) {
		if fails.Load() {
			plain(status, body)(w, r)

			return
		}
		plain(http.StatusOK, answer)(w, r)
	})
}

// pinnedChat is a Bot chat whose model `primary` falls back to `backup1`, then `backup2`.
type pinnedChat struct {
	g     chatGateway
	clock *stickyClock
	key   string
}

func newPinnedChat(t *testing.T, cfg modelgateway.Config, primary string, providers ...*httptest.Server) pinnedChat {
	t.Helper()

	clock := &stickyClock{now: time.Date(2026, 12, 7, 5, 54, 0, 0, time.UTC)}
	cfg.ChatFallbacks = func(context.Context, string, string) ([]string, error) {
		return []string{"backup1", "backup2"}, nil
	}
	g := newStickyChatGateway(t, clock, cfg, providers...)
	for _, source := range []string{
		primary,
		"name: backup1\ntargets: [{provider: p2, model: up-2}]\n",
		"name: backup2\ntargets: [{provider: p3, model: up-3}]\n",
	} {
		_, err := g.svc.ApplyModel(t.Context(), source)
		require.NoError(t, err)
	}

	g.chat(t, "chat_a", "")
	_, key, err := g.svc.AddChatKey(t.Context(), "chat_a", "", "primary")
	require.NoError(t, err)

	return pinnedChat{g: g, clock: clock, key: key}
}

// ask sends one request of the chat and returns the model whose answer was kept.
func (c pinnedChat) ask(t *testing.T) modelgateway.Usage {
	t.Helper()

	status, _, body := c.g.call(t, c.key, askPrimary)
	require.Equal(t, http.StatusOK, status, body)

	return c.g.lastUsage(t)
}

const (
	primaryOnP1   = "name: primary\ntargets: [{provider: p1, model: up-1}]\n"
	rateLimitBody = `{"error":{"type":"rate_limit_error","message":"slow down"}}`
)

// Scenario (issue #2282, OpenClaw HARD_CAP_MS): the primary's rate limit pins the chat to the fallback that
// answered. A success on the pin every minute does not move when it was made: 30 minutes on, the primary, which
// recovered meanwhile, is tried first again.
func TestAFallbackPinEndsThirtyMinutesAfterItWasMadeDespiteUse(t *testing.T) {
	t.Parallel()

	var fails atomic.Bool
	fails.Store(true)
	primary, primaryCalls := failingPrimary(t, &fails, http.StatusTooManyRequests, rateLimitBody)
	backup1, backup1Calls := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	c := newPinnedChat(t, modelgateway.Config{}, primaryOnP1, primary, backup1, backup2)

	assert.Equal(t, "backup1", c.ask(t).Model)
	fails.Store(false)

	for minute := 1; minute <= 30; minute++ {
		c.clock.advance(time.Minute)
		assert.Equal(t, "backup1", c.ask(t).Model, "minute %d is within the pin", minute)
	}
	assert.Equal(t, 1, primaryCalls.calls(), "a rate limit pins the fallback")
	assert.Equal(t, 31, backup1Calls.calls())

	c.clock.advance(time.Minute)
	assert.Equal(t, "primary", c.ask(t).Model, "31 minutes after it was made, the pin has ended")
	assert.Equal(t, 2, primaryCalls.calls())
}

// Scenario (issue #2282, OpenClaw IDLE_WINDOW_MS): a pin not used for 10 minutes ends.
func TestAFallbackPinEndsAfterTenIdleMinutes(t *testing.T) {
	t.Parallel()

	var fails atomic.Bool
	fails.Store(true)
	primary, primaryCalls := failingPrimary(t, &fails, http.StatusTooManyRequests, rateLimitBody)
	backup1, _ := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	c := newPinnedChat(t, modelgateway.Config{}, primaryOnP1, primary, backup1, backup2)

	assert.Equal(t, "backup1", c.ask(t).Model)
	fails.Store(false)

	c.clock.advance(10*time.Minute + time.Second)
	assert.Equal(t, "primary", c.ask(t).Model)
	assert.Equal(t, 2, primaryCalls.calls())
}

// Scenario (issue #2282): a primary's server error moves that request to the fallback without a pin, and the
// request keeps the primary's status and error text; the next request tries the primary first.
func TestAServerErrorMovesOnWithoutAPinAndKeepsItsText(t *testing.T) {
	t.Parallel()

	var fails atomic.Bool
	fails.Store(true)
	primary, primaryCalls := failingPrimary(t, &fails, http.StatusServiceUnavailable,
		`{"error":{"message":"primary overloaded"}}`)
	backup1, _ := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	c := newPinnedChat(t, modelgateway.Config{}, primaryOnP1, primary, backup1, backup2)

	moved := c.ask(t)
	assert.Equal(t, "backup1", moved.Model)
	assert.Equal(t, modelgateway.CoolingOverloaded, moved.CoolingCode)
	assert.Contains(t, moved.MovedOnReason, `provider of model "primary"`)
	assert.Contains(t, moved.MovedOnReason, "503")
	assert.Contains(t, moved.MovedOnReason, "primary overloaded")

	fails.Store(false)
	c.clock.advance(time.Minute)
	assert.Equal(t, "primary", c.ask(t).Model, "a server error makes no pin")
	assert.Equal(t, 2, primaryCalls.calls())
}

// Scenario (issue #2282, zm 2026-12-07 05:54): every account of the primary rests for a reason that reads
// `unknown`, such as its node unreachable. The request moves on without a pin and keeps why; once the rest ends
// the primary serves again.
func TestAnUnknownRestMovesOnWithoutAPinAndKeepsItsReason(t *testing.T) {
	t.Parallel()

	claudeOK, claudeCalls := claudeBackend(t, stream(claudeHello...))
	backup1, _ := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{}
	c := newPinnedChat(t, modelgateway.Config{Subscriptions: subs, ClaudeBaseURL: claudeOK.URL},
		"name: primary\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n",
		claudeOK, backup1, backup2)
	subs.clock = c.clock.Now
	require.NoError(t, subs.CoolDown(t.Context(), "claude", "acc_1", c.clock.Now().Add(time.Minute),
		modelgateway.CoolingUnknown, "egress node unreachable"))

	moved := c.ask(t)
	assert.Equal(t, "backup1", moved.Model)
	assert.Equal(t, modelgateway.CoolingUnknown, moved.CoolingCode)
	assert.Contains(t, moved.MovedOnReason, "egress node unreachable")
	assert.Zero(t, claudeCalls.calls())

	c.clock.advance(time.Minute)
	assert.Equal(t, "primary", c.ask(t).Model, "an unknown failure makes no pin")
	assert.Equal(t, 1, claudeCalls.calls())
}

// Scenario (issue #2282; omp fallbackRevertPolicy cooldown-expiry, Hermes restore_primary_runtime): the primary's
// Claude account uses up its window, which resets in an hour. The pin made then ends within 30 minutes; after
// that the resting primary is skipped without a new pin, and at the reset it serves again, not later.
func TestAPrimaryRestingUntilItsResetServesAtTheReset(t *testing.T) {
	t.Parallel()

	var (
		clock   *stickyClock
		usedUp  atomic.Bool
		resetAt time.Time
	)
	usedUp.Store(true)
	claude, claudeCalls := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if usedUp.Load() {
			reset := strconv.FormatInt(resetAt.Unix(), 10)
			w.Header().Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			w.Header().Set("Anthropic-Ratelimit-Unified-Reset", reset)
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			plain(http.StatusTooManyRequests, claudeUsedUp)(w, r)

			return
		}
		stream(claudeHello...)(w, r)
	})
	backup1, backup1Calls := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{}
	c := newPinnedChat(t, modelgateway.Config{Subscriptions: subs, ClaudeBaseURL: claude.URL},
		"name: primary\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n",
		claude, backup1, backup2)
	clock = c.clock
	subs.clock = clock.Now
	resetAt = clock.Now().Add(time.Hour)

	moved := c.ask(t)
	assert.Equal(t, "backup1", moved.Model)
	assert.Equal(t, modelgateway.CoolingUsageLimit, moved.CoolingCode)
	assert.Contains(t, moved.MovedOnReason, "HTTP 429 (usage_limit)", "the primary's status and classified code are kept")
	assert.Contains(t, moved.MovedOnReason, "exceed your account's rate limit")
	assert.Equal(t, 1, claudeCalls.calls())
	usedUp.Store(false)
	require.True(t, resetAt.Equal(subs.cooledUntil()), "the account rests until the window's reset")

	for range 11 {
		clock.advance(5 * time.Minute)
		assert.Equal(t, "backup1", c.ask(t).Model)
	}
	assert.Equal(t, 1, claudeCalls.calls(), "the resting account is not sent to before its reset")
	assert.Equal(t, 12, backup1Calls.calls())

	clock.advance(5 * time.Minute)
	require.True(t, resetAt.Equal(clock.Now()))
	assert.Equal(t, "primary", c.ask(t).Model, "the primary serves at its reset")
	assert.Equal(t, 2, claudeCalls.calls())
}

// Scenario (issue #1930): a pinned fallback that fails drops the pin; the request goes on to the primary, which
// serves it and the next one. Another chat of the same Bot model is never pinned by the first.
func TestAFailingPinnedFallbackDropsThePin(t *testing.T) {
	t.Parallel()

	var (
		primaryFails atomic.Bool
		backup1Fails atomic.Bool
	)
	primaryFails.Store(true)
	primary, primaryCalls := failingPrimary(t, &primaryFails, http.StatusTooManyRequests, rateLimitBody)
	backup1, backup1Calls := failingPrimary(t, &backup1Fails, http.StatusServiceUnavailable,
		`{"error":{"message":"backup1 overloaded"}}`)
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	c := newPinnedChat(t, modelgateway.Config{}, primaryOnP1, primary, backup1, backup2)

	c.g.chat(t, "chat_b", "")
	_, keyB, err := c.g.svc.AddChatKey(t.Context(), "chat_b", "", "primary")
	require.NoError(t, err)

	assert.Equal(t, "backup1", c.ask(t).Model)
	primaryFails.Store(false)

	c.clock.advance(time.Minute)
	assert.Equal(t, "backup1", c.ask(t).Model)
	assert.Equal(t, 1, primaryCalls.calls(), "the pinned chat does not try the primary")

	status, _, body := c.g.call(t, keyB, askPrimary)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "primary", c.g.lastUsage(t).Model, "another chat is not pinned")
	assert.Equal(t, 2, primaryCalls.calls())

	backup1Fails.Store(true)
	c.clock.advance(time.Minute)
	assert.Equal(t, "primary", c.ask(t).Model)
	assert.Equal(t, 3, backup1Calls.calls())

	c.clock.advance(time.Minute)
	assert.Equal(t, "primary", c.ask(t).Model)
	assert.Equal(t, 3, backup1Calls.calls(), "the pin was dropped when backup1 failed")
}

// Scenario (review of PR #2286): of two Claude accounts, acc_1 rests for a second more on a rate limit from before and acc_2 answers
// this request 503. The request moves on, but on the 503, this request's failure, not on acc_1's older limit: no pin
// is made, and once acc_1's rest ends the primary serves.
func TestAnOlderRestDoesNotPinALiveServerError(t *testing.T) {
	t.Parallel()

	claude, claudeCalls := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer acc_2-access-0" {
			plain(http.StatusServiceUnavailable, `{"type":"error","error":{"type":"api_error","message":"busy"}}`)(w, r)

			return
		}
		stream(claudeHello...)(w, r)
	})
	backup1, _ := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{ids: []string{"acc_1", "acc_2"}}
	c := newPinnedChat(t, modelgateway.Config{Subscriptions: subs, ClaudeBaseURL: claude.URL},
		"name: primary\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n",
		claude, backup1, backup2)
	subs.clock = c.clock.Now
	require.NoError(t, subs.CoolDown(t.Context(), "claude", "acc_1", c.clock.Now().Add(time.Second),
		modelgateway.CoolingRateLimit, "slow down"))

	moved := c.ask(t)
	assert.Equal(t, "backup1", moved.Model)
	assert.Equal(t, modelgateway.CoolingOverloaded, moved.CoolingCode,
		"cooling_code matches this request's 503, not acc_1's older 429")
	assert.Contains(t, moved.MovedOnReason, "HTTP 503 (overloaded)")
	assert.Contains(t, moved.MovedOnReason, "busy")
	assert.Equal(t, 1, claudeCalls.calls())

	c.clock.advance(time.Second)
	assert.Equal(t, "primary", c.ask(t).Model, "a live 503 makes no pin, whatever rested before")
	assert.Equal(t, 2, claudeCalls.calls())
}

// Scenario (issue #2307): of two Claude accounts, acc_1 rests on an earlier 503 (ending sooner) and acc_2 hits its
// unified 5-hour usage limit on this request (429 with Anthropic-Ratelimit-Unified-Status: rejected). Both
// cooling_code and moved_on_reason name acc_2's usage_limit refusal, not acc_1's earlier overload or a generic
// rate_limit.
func TestTwoAccountUsedUpRefusalKeepsUsageLimitInBothFields(t *testing.T) {
	t.Parallel()

	var resetAt time.Time
	claude, claudeCalls := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer acc_2-access-0" {
			reset := strconv.FormatInt(resetAt.Unix(), 10)
			w.Header().Set("Anthropic-Ratelimit-Unified-Status", "rejected")
			w.Header().Set("Anthropic-Ratelimit-Unified-Reset", reset)
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
			w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", reset)
			plain(http.StatusTooManyRequests, claudeUsedUp)(w, r)

			return
		}
		stream(claudeHello...)(w, r)
	})
	backup1, _ := provider(t, plain(http.StatusOK, answer))
	backup2, _ := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{ids: []string{"acc_1", "acc_2"}}
	c := newPinnedChat(t, modelgateway.Config{Subscriptions: subs, ClaudeBaseURL: claude.URL},
		"name: primary\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n",
		claude, backup1, backup2)
	subs.clock = c.clock.Now
	resetAt = c.clock.Now().Add(time.Hour)
	require.NoError(t, subs.CoolDown(t.Context(), "claude", "acc_1", c.clock.Now().Add(time.Second),
		modelgateway.CoolingOverloaded, "busy earlier"))

	moved := c.ask(t)
	assert.Equal(t, "backup1", moved.Model)
	assert.Equal(t, modelgateway.CoolingUsageLimit, moved.CoolingCode)
	assert.Contains(t, moved.MovedOnReason, "HTTP 429 (usage_limit)")
	assert.Contains(t, moved.MovedOnReason, "exceed your account's rate limit")
	assert.Equal(t, 1, claudeCalls.calls())
}
