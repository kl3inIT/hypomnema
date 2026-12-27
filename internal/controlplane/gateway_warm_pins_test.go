package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// fakeClaudeAccounts stands in for Anthropic behind two subscription accounts. Each account keeps its own prompt
// cache: the part of a conversation it served is read from it while it is at most 20 messages behind the request,
// Anthropic's lookback of 20 blocks; the rest is written, as the usage of a real answer says. An account told to
// refuse answers 429.
type fakeClaudeAccounts struct {
	mu      sync.Mutex
	cached  map[string]int // account and conversation → the messages of it the account holds
	refuses map[string]bool
	served  []string
}

// fakeLookback is Anthropic's lookback, a message taken as one block.
const fakeLookback = 20

// fakePrompt is the tokens of a prompt of n messages.
func fakePrompt(n int) int64 { return 100000 + 1500*int64(n) }

func newFakeClaudeAccounts(t *testing.T) (*fakeClaudeAccounts, *httptest.Server) {
	t.Helper()

	f := &fakeClaudeAccounts{cached: map[string]int{}, refuses: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)

	return f, srv
}

func (f *fakeClaudeAccounts) serve(w http.ResponseWriter, r *http.Request) {
	account := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer access-")
	body, _ := io.ReadAll(r.Body)

	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.refuses[account] {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Rate limited"}}`)

		return
	}

	f.served = append(f.served, account)

	// The conversation is the chat its turns name (the request opens with the gateway's own disguise).
	conversation := chatNamed.FindString(string(body))
	key, n := account+"\x00"+conversation, len(req.Messages)

	var read int64
	if held, ok := f.cached[key]; ok && held <= n && n-held <= fakeLookback {
		read = fakePrompt(held)
	}

	f.cached[key] = n
	write := fakePrompt(n) - read - 10

	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: x\ndata: %s\n\n", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1",`+
		`"usage":{"input_tokens":10,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,`+
		`"cache_creation":{"ephemeral_1h_input_tokens":%d}}}}`, read, write, write))
	_, _ = io.WriteString(w, warmAnswerTail)
}

var chatNamed = regexp.MustCompile(`chat_[0-9]+`)

// warmAnswerTail is an answer's stream after its message_start.
const warmAnswerTail = "event: x\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}` +
	"\n\n" + "event: x\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` +
	"\n\n" + "event: x\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` +
	"\n\n" + "event: x\ndata: " + `{"type":"message_stop"}` + "\n\n"

func (f *fakeClaudeAccounts) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.served) == 0 {
		return ""
	}

	return f.served[len(f.served)-1]
}

func (f *fakeClaudeAccounts) refuse(account string, refuses bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.refuses[account] = refuses
}

// warmWorld is one control plane process over a SQLite file with two Claude accounts, "a" and "b".
type warmWorld struct {
	// newChat makes a Bot's chat, as the coordinator does before it gives the chat a key.
	newChat func(chatID, botID string)
	subs    *subscription.Service
	gateway *modelgateway.Service
	mux     *http.ServeMux
	stop    func()
}

// startWarmWorld builds a control plane process over path as initGateway does: the subscription service with its
// stored limits and pins, the gateway and its chat handler.
func startWarmWorld(
	t *testing.T, clock *restartClock, path, keyring, backendURL string, logs io.Writer, seed bool,
) *warmWorld {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)

	var nextID atomic.Int64

	prefix := fmt.Sprintf("p%d", time.Now().UnixNano())
	newID := func(kind string) string { return fmt.Sprintf("%s_%s_%03d", kind, prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	entry, err := vault.ParseKeyring(keyring, "test")
	require.NoError(t, err)

	secrets := vault.New(db, clock, newID, entry, nil)
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	subs := subscription.New(orch, secrets, clock, logger, subscription.NewClaude(subscription.ClaudeOptions{}, clock))
	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })

	if seed {
		for _, name := range []string{"a", "b"} {
			_, err := orch.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
				Runtime: "claude", ExternalID: "ext-" + name, Label: name,
			}, func(string) string { return vault.Ref("claude-" + name) })
			require.NoError(t, err)

			_, err = secrets.Create(t.Context(), vault.NewSecret{
				Name: "claude-" + name, Kind: vault.KindOAuthTokenSet,
				Payload: vault.Payload{vault.KeyAccessToken: "access-" + name, vault.KeyRefreshToken: "renewal"},
			})
			require.NoError(t, err)
		}

		_, err = gateway.ApplyModel(t.Context(),
			"name: opus\ntargets:\n  - {provider: claude-subscription, model: claude-opus-5-5}\n")
		require.NoError(t, err)
	}

	mux := http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs}, ClaudeBaseURL: backendURL,
	}).Register(mux)

	ctx, cancel := context.WithCancel(t.Context())
	history := subs.StartLimitHistory(ctx, gateway.RecordLimitReading)
	subs.LoadLimitHistory(ctx, gatewayLimitReadings(gateway))
	pins := subs.StartPins(ctx, gatewayPins{gateway: gateway})

	stop := sync.OnceFunc(func() {
		cancel()
		<-history
		<-pins
		_ = db.Close()
	})
	t.Cleanup(stop)

	newChat := func(chatID, botID string) { chatFor(t, db.ExecContext, chatID, botID) }

	return &warmWorld{newChat: newChat, subs: subs, gateway: gateway, mux: mux, stop: stop}
}

// accountID is the id of account "a" or "b".
func (w *warmWorld) accountID(t *testing.T, name string) string {
	t.Helper()

	accounts, err := w.subs.List(t.Context())
	require.NoError(t, err)

	for _, a := range accounts {
		if a.Label == name {
			return a.ID
		}
	}

	t.Fatalf("no account %q", name)

	return ""
}

// rankFirst makes account name rank first for a new conversation: its week resets in a day, the other's in six.
func (w *warmWorld) rankFirst(t *testing.T, clock *restartClock, name string) {
	t.Helper()

	now := clock.Now()
	for _, n := range []string{"a", "b"} {
		reset := 6 * 24 * time.Hour
		if n == name {
			reset = 24 * time.Hour
		}

		h := http.Header{}
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.1")
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", fmt.Sprint(now.Add(3*time.Hour).Unix()))
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.2")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", fmt.Sprint(now.Add(reset).Unix()))
		w.subs.NoteAnswer(t.Context(), "claude", w.accountID(t, n), h)
	}
}

// other is the account of the two that is not name.
func other(name string) string {
	if name == "a" {
		return "b"
	}

	return "a"
}

// inReserve puts account name in reserve as an answer of it does: its five hours 95 % used.
func (w *warmWorld) inReserve(t *testing.T, clock *restartClock, name string) {
	t.Helper()

	h := http.Header{}
	h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.95")
	h.Set("Anthropic-Ratelimit-Unified-5h-Reset", fmt.Sprint(clock.Now().Add(3*time.Hour).Unix()))
	h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.2")
	h.Set("Anthropic-Ratelimit-Unified-7d-Reset", fmt.Sprint(clock.Now().Add(6*24*time.Hour).Unix()))
	w.subs.NoteAnswer(t.Context(), "claude", w.accountID(t, name), h)
	w.subs.NoteQuota(w.accountID(t, name), 0.05)
}

// chat sends a Bot chat's conversation as pi does: the system prompt and every turn so far, each naming the chat.
func (w *warmWorld) chat(t *testing.T, key, chat string, turns int) int {
	t.Helper()

	messages := []map[string]string{{"role": "system", "content": "You are the Bot."}}
	say := func(role, format string, a ...any) {
		messages = append(messages, map[string]string{"role": role, "content": chat + ": " + fmt.Sprintf(format, a...)})
	}

	// A turn is a question and a loop of five tool steps; the last turn's loop is still to come.
	for i := 1; i <= turns; i++ {
		say("user", "question %d", i)

		if i < turns {
			for step := 1; step <= 5; step++ {
				say("assistant", "step %d of question %d", step, i)
				say("user", "result %d of question %d", step, i)
			}

			say("assistant", "answer %d", i)
		}
	}

	body, err := json.Marshal(map[string]any{"model": "opus", "stream": true, "messages": messages})
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)

	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)

	return rec.Code
}

// lastReason is the reason of the last account choice logged for a key's session.
func lastReason(t *testing.T, logs *lockedBuffer, keyID string) string {
	t.Helper()

	reason := ""

	for line := range strings.Lines(logs.String()) {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["event"] == "subscription.account_chosen" &&
			e["session"] == "claude:"+keyID {
			reason, _ = e["reason"].(string)
		}
	}

	return reason
}

// Scenario (issue #2547): a Bot's chat is replayed through the gateway's chat handler over two fake Claude
// accounts. Before each step the account the conversation is not on is made to rank higher, or the conversation's own account is put
// in reserve or made to refuse. The conversation stays on its account across a restart and a new pi process with a
// new key, and while its account is in reserve; it moves only when its account refuses. A new conversation still
// goes to the ranked account. Each choice logs its reason.
func TestAReplayedBotChatStaysOnItsAccount(t *testing.T) {
	t.Parallel()

	fake, backend := newFakeClaudeAccounts(t)
	clock := &restartClock{now: time.Now().UTC().Truncate(time.Second)}
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	keyring := keygen(t, "test")
	logs := &lockedBuffer{}

	first := startWarmWorld(t, clock, path, keyring, backend.URL, logs, true)
	first.newChat("chat_1", "bot_1")
	first.newChat("chat_2", "bot_1")
	k1, key1, err := first.gateway.AddChatKey(t.Context(), "chat_1", "bot_1", "opus")
	require.NoError(t, err)

	first.rankFirst(t, clock, "a")
	require.Equal(t, http.StatusOK, first.chat(t, key1, "chat_1", 1))
	require.Equal(t, "a", fake.last())
	t.Logf("turn 1, key 1: account %s, %s", fake.last(), lastReason(t, logs, k1.ID))
	assert.Equal(t, "new", lastReason(t, logs, k1.ID))

	clock.advance(2 * time.Minute)
	home := fake.last()
	first.rankFirst(t, clock, other(home))
	require.Equal(t, http.StatusOK, first.chat(t, key1, "chat_1", 2))
	t.Logf("turn 2, key 1: account %s, %s", fake.last(), lastReason(t, logs, k1.ID))
	assert.Equal(t, home, fake.last(), "a warm conversation keeps its account")

	// A restart, with the other account ranked higher.
	first.stop()
	clock.advance(2 * time.Minute)

	second := startWarmWorld(t, clock, path, keyring, backend.URL, logs, false)
	home = fake.last()
	second.rankFirst(t, clock, other(home))
	require.Equal(t, http.StatusOK, second.chat(t, key1, "chat_1", 3))
	t.Logf("turn 3, key 1, after a restart: account %s, %s", fake.last(), lastReason(t, logs, k1.ID))
	assert.Equal(t, home, fake.last(), "after a restart the stored pin keeps the conversation")
	assert.Equal(t, "pinned", lastReason(t, logs, k1.ID))

	// A new pi process of the same chat: a new key, the same conversation and more.
	clock.advance(2 * time.Minute)
	k2, key2, err := second.gateway.AddChatKey(t.Context(), "chat_1", "bot_1", "opus")
	require.NoError(t, err)
	home = fake.last()
	second.rankFirst(t, clock, other(home))
	require.Equal(t, http.StatusOK, second.chat(t, key2, "chat_1", 4))
	t.Logf("turn 4, key 2: account %s, %s", fake.last(), lastReason(t, logs, k2.ID))
	assert.Equal(t, home, fake.last(), "the new key's request finds its account by its prefix")
	assert.Equal(t, "prefix_match", lastReason(t, logs, k2.ID))

	// The conversation's account goes into reserve.
	clock.advance(2 * time.Minute)
	home = fake.last()
	second.inReserve(t, clock, home)
	require.Equal(t, http.StatusOK, second.chat(t, key2, "chat_1", 5))
	t.Logf("turn 5, key 2, its account in reserve: account %s, %s", fake.last(), lastReason(t, logs, k2.ID))
	assert.Equal(t, home, fake.last(), "an account in reserve keeps its warm conversation")
	onTurn5 := fake.last()

	k3, key3, err := second.gateway.AddChatKey(t.Context(), "chat_2", "bot_1", "opus")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, second.chat(t, key3, "chat_2", 1))
	t.Logf("another chat, key 3: account %s, %s", fake.last(), lastReason(t, logs, k3.ID))
	assert.NotEqual(t, home, fake.last(), "a new conversation goes to the account outside the reserve")

	// The conversation's account refuses.
	clock.advance(2 * time.Minute)
	fake.refuse(onTurn5, true)
	require.Equal(t, http.StatusOK, second.chat(t, key2, "chat_1", 6))
	t.Logf("turn 6, key 2, its account refuses: account %s, %s", fake.last(), lastReason(t, logs, k2.ID))
	assert.NotEqual(t, onTurn5, fake.last(), "a refusal moves the conversation")
	assert.Equal(t, "moved_on_refusal", lastReason(t, logs, k2.ID))

	// Why it refused is logged by its status and code, without the provider's words (issue #3018).
	var refused []map[string]any

	for line := range strings.Lines(logs.String()) {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["event"] == "modelgateway.account_refused" {
			refused = append(refused, e)
			assert.NotContains(t, line, "Rate limited")
		}
	}

	require.Len(t, refused, 1)
	assert.Equal(t, second.accountID(t, onTurn5), refused[0]["account_id"])
	assert.InDelta(t, http.StatusTooManyRequests, refused[0]["status"], 0)
	assert.Equal(t, "rate_limit", refused[0]["code"])
}
