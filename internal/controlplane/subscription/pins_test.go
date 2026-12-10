package subscription_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// memoryPins is a store of pins that outlives the services built over it, as the control plane's database does.
type memoryPins struct {
	mu   sync.Mutex
	rows map[[3]string]subscription.StoredPin
}

func newMemoryPins() *memoryPins { return &memoryPins{rows: map[[3]string]subscription.StoredPin{}} }

func (m *memoryPins) LoadPins(context.Context) ([]subscription.StoredPin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]subscription.StoredPin, 0, len(m.rows))
	for _, p := range m.rows {
		out = append(out, p)
	}

	return out, nil
}

func (m *memoryPins) SavePin(_ context.Context, p subscription.StoredPin) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.rows[[3]string{p.Runtime, p.Kind, p.Key}] = p

	return nil
}

func (m *memoryPins) ForgetPins(_ context.Context, kind string, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for k, p := range m.rows {
		if p.Kind == kind && p.UsedAt.Before(before) {
			delete(m.rows, k)
		}
	}

	return nil
}

func (m *memoryPins) saved(kind string) []subscription.StoredPin {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []subscription.StoredPin

	for _, p := range m.rows {
		if p.Kind == kind {
			out = append(out, p)
		}
	}

	return out
}

// pinned is a running service with its pins kept in a store; stop ends it as a control plane stopping does.
type pinned struct {
	subs *subscription.Service
	stop func()
}

// startPins builds a service over the world's accounts that keeps its pins in store, as a control plane that starts
// does; the world's own service is left unused.
func (w *claudeWorld) startPins(store subscription.PinStore) pinned {
	w.t.Helper()

	vendor := subscription.NewClaude(subscription.ClaudeOptions{
		AuthBase: w.oauth.srv.URL, TokenBase: w.oauth.srv.URL, ProfileBase: w.oauth.srv.URL,
	}, w.clock)
	subs := subscription.New(w.orch, w.vault, w.clock, slog.New(slog.NewJSONHandler(w.logs, nil)), vendor)

	ctx, cancel := context.WithCancel(w.t.Context())
	done := subs.StartPins(ctx, store)
	stop := sync.OnceFunc(func() { cancel(); <-done })
	w.t.Cleanup(stop)

	return pinned{subs: subs, stop: stop}
}

func (p pinned) account(t *testing.T, ctx context.Context, session string, skip ...string) string {
	t.Helper()

	token, err := p.subs.Token(ctx, "claude", session, skip...)
	require.NoError(t, err)

	return token.AccountID
}

// lastChoice is the reason of the last account choice the world's services logged for session.
func (w *claudeWorld) lastChoice(session string) map[string]any {
	w.t.Helper()

	var last map[string]any

	for _, e := range w.logs.events("subscription.account_chosen") {
		if e["session"] == session {
			last = e
		}
	}

	require.NotNil(w.t, last, "a choice is logged for %q", session)

	return last
}

// otherOf is the account of two that is not id.
func otherOf(ids []string, id string) string {
	if ids[0] == id {
		return ids[1]
	}

	return ids[0]
}

// Scenario (issue #2547): a conversation is on an account when the control plane restarts, and the other account
// now ranks higher. The new process, built over the same store, keeps the conversation on its account; on main the
// pin lived in memory only and the conversation moved, a cold rewrite of its whole prompt.
func TestARestartKeepsAWarmConversationOnItsAccount(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)
	store := newMemoryPins()

	first := w.startPins(store)
	home := first.account(t, t.Context(), "claude:key-1")
	assert.Equal(t, "new", w.lastChoice("claude:key-1")["reason"])

	now := w.clock.Now()
	other := otherOf(ids, home)
	first.subs.NoteAnswer(t.Context(), "claude", home, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 5*24*time.Hour))
	first.subs.NoteAnswer(t.Context(), "claude", other, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 2*time.Hour))
	first.stop()

	w.clock.advance(10 * time.Minute)

	second := w.startPins(store)
	second.subs.NoteAnswer(t.Context(), "claude", home, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 5*24*time.Hour))
	second.subs.NoteAnswer(t.Context(), "claude", other, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 2*time.Hour))

	assert.Equal(t, other, second.account(t, t.Context(), "claude:key-2"), "a new conversation goes where ranked")
	assert.Equal(t, home, second.account(t, t.Context(), "claude:key-1"), "the warm one stays on its account")
	assert.Equal(t, "pinned", w.lastChoice("claude:key-1")["reason"])
}

// Scenario (issue #2547): a Bot's chat is resumed by a new pi process, which gets a new gateway key and so a new
// session. Its request carries the conversation the old key sent, and more: it lands on the account that served
// that conversation, across a restart, though the other account ranks higher. A new conversation does not.
func TestASharedPrefixKeepsAResumedChatOnItsAccount(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)
	store := newMemoryPins()

	first := w.startPins(store)
	opening := subscription.WithPrefix(t.Context(), []string{"d-system", "d-user-1"})
	home := first.account(t, opening, "claude:key-1")
	other := otherOf(ids, home)
	first.stop()

	second := w.startPins(store)
	now := w.clock.Now()
	second.subs.NoteAnswer(t.Context(), "claude", home, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 5*24*time.Hour))
	second.subs.NoteAnswer(t.Context(), "claude", other, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 2*time.Hour))

	stranger := subscription.WithPrefix(t.Context(), []string{"d-system-b", "d-user-b"})
	assert.Equal(t, other, second.account(t, stranger, "claude:key-3"), "another conversation goes where ranked")

	resumed := subscription.WithPrefix(t.Context(), []string{"d-system", "d-user-1", "d-assistant-1", "d-user-2"})
	assert.Equal(t, home, second.account(t, resumed, "claude:key-2"), "the resumed chat finds its account")
	assert.Equal(t, "prefix_match", w.lastChoice("claude:key-2")["reason"])

	given := []string{"d-user-1", "d-user-b", "d-user-2"}
	for _, p := range store.saved(subscription.PinPrefix) {
		assert.Contains(t, given, p.Key, "only the newest digest given is kept, never a prompt")
	}
}

// Scenario (issue #2547): a conversation's account goes into reserve, 95 % used. The warm conversation stays there,
// since moving it would write its whole prompt again elsewhere; a new conversation goes to the other account, so the
// reserve still protects new work. On main the warm conversation moved too.
func TestAnAccountInReserveKeepsItsWarmConversation(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)

	home := w.account("conversation-1")
	other := otherOf(ids, home)

	w.subs.NoteQuota(home, 0.05)

	assert.Equal(t, home, w.account("conversation-1"), "the warm conversation stays")
	assert.Equal(t, other, w.account("conversation-2"), "a new conversation goes to the account with quota left")
	assert.Equal(t, other, w.account(""), "so does a request with no session")
	assert.Equal(t, "pinned", w.lastChoice("conversation-1")["reason"])
}

// Scenario (issue #2547): a conversation moves off its account when that account refuses it in this request, and
// when its window is used up. The reason is logged with each choice.
func TestARefusalOrAUsedUpWindowMovesTheConversation(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)

	home := w.account("conversation-1")
	other := otherOf(ids, home)

	assert.Equal(t, other, w.account("conversation-1", home), "refused in this request: the other account serves")
	choice := w.lastChoice("conversation-1")
	assert.Equal(t, "moved_on_refusal", choice["reason"])
	assert.Equal(t, home, choice["from_account_id"])

	assert.Equal(t, other, w.account("conversation-1"), "it is now on the other account")
	assert.Equal(t, "pinned", w.lastChoice("conversation-1")["reason"])

	require.NoError(t, w.subs.CoolDown(t.Context(), "claude", other, w.clock.Now().Add(2*time.Hour), "usage_limit",
		"5-hour limit reached"))
	assert.Equal(t, home, w.account("conversation-1"), "its window used up, it moves back")
	assert.Equal(t, "window_used_up", w.lastChoice("conversation-1")["reason"])
}

// Scenario (issue #2547): a pin is forgotten past its time. A session or prefix last used more than an hour ago is
// cold on Anthropic and goes where ranked, across a restart too; a stored row older than 30 days is removed from
// the store (omp affinity.ts SESSION_STICKY_TTL_SEC).
func TestAPinOlderThanItsTimeIsForgotten(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)
	store := newMemoryPins()
	ancient := w.clock.Now().Add(-31 * 24 * time.Hour)
	require.NoError(t, store.SavePin(t.Context(), subscription.StoredPin{
		Runtime: "claude", Kind: subscription.PinSession, Key: "claude:key-old", AccountID: ids[0], UsedAt: ancient,
	}))

	first := w.startPins(store)
	opening := subscription.WithPrefix(t.Context(), []string{"d-system", "d-user-1"})
	home := first.account(t, opening, "claude:key-1")
	other := otherOf(ids, home)
	first.stop()

	assert.False(t, slices.ContainsFunc(store.saved(subscription.PinSession), func(p subscription.StoredPin) bool {
		return p.Key == "claude:key-old"
	}), "a row older than 30 days is removed")

	w.clock.advance(61 * time.Minute)

	second := w.startPins(store)
	now := w.clock.Now()
	second.subs.NoteAnswer(t.Context(), "claude", home, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 5*24*time.Hour))
	second.subs.NoteAnswer(t.Context(), "claude", other, claudeWindows(now, 0.1, 3*time.Hour, 0.2, 2*time.Hour))

	assert.Equal(t, other, second.account(t, t.Context(), "claude:key-1"), "an hour idle, the session is cold")
	assert.Equal(t, "new", w.lastChoice("claude:key-1")["reason"])

	resumed := subscription.WithPrefix(t.Context(), []string{"d-system", "d-user-1", "d-assistant-1", "d-user-2"})
	assert.Equal(t, other, second.account(t, resumed, "claude:key-2"), "an hour idle, the prefix is cold")
	assert.Equal(t, "new", w.lastChoice("claude:key-2")["reason"])
}

// Scenario (issue #2547, scope): Antigravity's conversations still leave an account in reserve for one that is
// not, as omp evicts a pin (select.ts:910-956); only Claude keeps its warm conversations.
func TestAnAntigravityConversationStillLeavesAnAccountInReserve(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t)
	pro, ultra := twoAccounts(t, w)
	model := "gemini-4-hydrogen-sonar"

	token, err := w.subs.TokenFor(t.Context(), "antigravity", model, "conversation-1")
	require.NoError(t, err)

	home := token.AccountID
	other := pro.ID
	if home == pro.ID {
		other = ultra.ID
	}

	w.subs.NoteQuota(home, 0.05)

	token, err = w.subs.TokenFor(t.Context(), "antigravity", model, "conversation-1")
	require.NoError(t, err)
	assert.Equal(t, other, token.AccountID)
}
