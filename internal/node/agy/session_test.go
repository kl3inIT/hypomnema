package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// prompts are the prompts the fake agy was sent, by session, in order.
func prompts(t *testing.T, log string) map[string][]string {
	t.Helper()

	out := map[string][]string{}
	re := regexp.MustCompile(`(?m)^prompt (\S+) (".*")$`)

	for _, m := range re.FindAllStringSubmatch(readLog(t, log), -1) {
		text, err := strconv.Unquote(m[2])
		require.NoError(t, err)
		out[m[1]] = append(out[m[1]], text)
	}

	return out
}

func sessionTurn(t *testing.T, session string, messages ...map[string]any) nodeproto.AgyRequest {
	t.Helper()

	req := turnRequest(chatBody(t, messages...))
	req.Session = session

	return req
}

func user(text string) map[string]any { return map[string]any{"role": "user", "content": text} }
func assistant(text string) map[string]any {
	return map[string]any{"role": "assistant", "content": text}
}

var system = map[string]any{"role": "system", "content": "You are a helpful bot."}

// A conversation's second turn goes to the agy session of its first and carries only what came after it.
func TestServeSendsOnlyTheNewMessagesOnAConversationsSecondTurn(t *testing.T) {
	s, log := newTestService(t, "pool")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", system, user("first question"))))
	require.Equal(t, "OK:s-1", first)

	second := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		system, user("first question"), assistant(first), user("second question"))))

	assert.Equal(t, "OK:s-1", second, "the second turn runs on the first turn's session")

	sent := prompts(t, log)["s-1"]
	require.Len(t, sent, 2)
	assert.Contains(t, sent[0], "first question")
	assert.Contains(t, sent[1], "second question")
	assert.NotContains(t, sent[1], "first question", "the session already holds the first turn")
	assert.NotContains(t, sent[1], "helpful bot", "the session already holds the system prompt")
	assert.NotContains(t, sent[1], "OK:s-1", "the session holds its own answer")
}

// A tool round goes on in the session that made the call: the next turn sends the tool's result alone.
func TestServeSendsOnlyTheToolResultAfterAToolCall(t *testing.T) {
	s, log := newTestService(t, "tool")

	req := turnRequest(toolBody(t))
	req.Session = "chat-a"
	events := serve(t, s, t.Context(), req)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind, "%+v", events)
	call := events[0].ToolCall

	body, err := json.Marshal(map[string]any{
		"model": "gemini-3.8-flash-high",
		"messages": []map[string]any{
			{"role": "user", "content": "weather?"},
			{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{
				"id": call.ID, "type": "function",
				"function": map[string]any{"name": call.Name, "arguments": call.Arguments},
			}}},
			{"role": "tool", "tool_call_id": call.ID, "content": "sunny, 31C"},
		},
		"tools": json.RawMessage(mustTools(t)),
	})
	require.NoError(t, err)

	req = turnRequest(body)
	req.Session = "chat-a"
	serve(t, s, t.Context(), req)

	sent := prompts(t, log)["s-1"]
	require.Len(t, sent, 2, "both turns ran on the first session: %v", prompts(t, log))
	assert.Contains(t, sent[1], "sunny, 31C")
	assert.NotContains(t, sent[1], "weather?")
	assert.NotContains(t, sent[1], "<tool_call", "the session made the call itself")
}

func mustTools(t *testing.T) []byte {
	t.Helper()

	var body struct {
		Tools json.RawMessage `json:"tools"`
	}

	require.NoError(t, json.Unmarshal(toolBody(t), &body))

	return body.Tools
}

// A history the session did not see, such as one the client compacted, starts a new session with the whole fold.
func TestServeStartsANewSessionWhenTheHistoryWasRewritten(t *testing.T) {
	s, log := newTestService(t, "pool")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", system, user("first question"))))
	require.Equal(t, "OK:s-1", first)

	second := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		system, user("summary of the earlier conversation"), assistant(first), user("second question"))))

	assert.NotEqual(t, "OK:s-1", second, "a rewritten history does not go on in the old session")

	all := prompts(t, log)
	sid := strings.TrimPrefix(second, "OK:")
	require.Len(t, all[sid], 1)
	assert.Contains(t, all[sid][0], "helpful bot", "a new session gets the whole conversation")
	assert.Contains(t, all[sid][0], "summary of the earlier conversation")
	assert.Contains(t, all[sid][0], "second question")
	assert.Len(t, all["s-1"], 1, "the old session got nothing more")
}

// Two conversations of one account keep a session each, and a turn never runs on another conversation's session,
// even when its messages extend that session's.
func TestServeKeepsEachConversationOnItsOwnSession(t *testing.T) {
	s, log := newTestService(t, "pool")

	a1 := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", system, user("question A"))))
	b1 := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-b", system, user("question B"))))
	require.NotEqual(t, a1, b1)

	a2 := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		system, user("question A"), assistant(a1), user("follow-up A"))))
	b2 := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-b",
		system, user("question B"), assistant(b1), user("follow-up B"))))

	assert.Equal(t, a1, a2)
	assert.Equal(t, b1, b2)

	all := prompts(t, log)
	a := all[strings.TrimPrefix(a1, "OK:")]
	b := all[strings.TrimPrefix(b1, "OK:")]

	require.Len(t, a, 2)
	require.Len(t, b, 2)
	assert.Contains(t, a[1], "follow-up A")
	assert.NotContains(t, a[1], "question A")
	assert.Contains(t, b[1], "follow-up B")
	assert.NotContains(t, b[1], "question B")

	// chat-c's messages extend chat-a's session's, but chat-c is another conversation.
	c := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-c",
		system, user("question A"), assistant(a1), user("follow-up A"), assistant(a2), user("from C"))))
	assert.NotEqual(t, a1, c)
	assert.Len(t, prompts(t, log)[strings.TrimPrefix(a1, "OK:")], 2, "chat-a's session got nothing of chat-c")
}

// A conversation whose whole fold is over agy's cap goes on in its session as long as each new part fits.
func TestServeGrowsASessionPastTheCapOfOnePrompt(t *testing.T) {
	s, log := newTestService(t, "pool")

	big := strings.Repeat("a", 150_000)

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", user(big))))
	require.Equal(t, "OK:s-1", first)

	second := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		user(big), assistant(first), user(big+"b"))))
	assert.Equal(t, "OK:s-1", second, "the second 150,000 bytes go on in the session")

	// Without a session the whole fold is over the cap: it is sent in parts on a new session (issue #2574).
	third := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-b", user(big), assistant(first), user(big+"b"))))
	assert.Equal(t, "OK:s-2", third)
	assert.Len(t, prompts(t, log)["s-1"], 2)
	assert.GreaterOrEqual(t, len(prompts(t, log)["s-2"]), 2)
}

// A worker keeps a bounded number of sessions: past it, the least recently used is closed in agy and forgotten, and
// its conversation's next turn is a full send on a new session.
func TestServeClosesTheLeastRecentlyUsedSessionPastTheBound(t *testing.T) {
	s, log := newTestService(t, "pool")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-0", user("question 0"))))

	for i := 1; i <= maxHeldSessions; i++ {
		serve(t, s, t.Context(), sessionTurn(t, fmt.Sprintf("chat-%d", i), user(fmt.Sprintf("question %d", i))))
	}

	assert.Contains(t, readLog(t, log), "close "+strings.TrimPrefix(first, "OK:"))

	again := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-0", user("question 0"), assistant(first),
		user("follow-up 0"))))
	assert.NotEqual(t, first, again, "the closed session is not gone on with")
}

// Scenario (issue #2329): a turn that fails with a worker-dirtying error skips session/close because release kills
// the worker immediately; a client cancellation keeps the worker alive and still closes the half-finished session.
func TestServeDirtyWorkerSkipsSessionClose(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	require.NoError(t, os.WriteFile(gate, []byte("go"), 0o600))
	t.Setenv("FAKE_AGY_GATE", gate)

	s, log := newTestService(t, "gate")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", user("first"))))
	require.Equal(t, "working", first)

	failed := serve(t, s, t.Context(), sessionTurn(t, "chat-a", user("first"), assistant(first), user("QUOTA")))
	require.NotEmpty(t, failed)
	require.Equal(t, nodeproto.AgyFailed, failed[len(failed)-1].Kind)

	assert.NotContains(t, readLog(t, log), "close s-1", "a dirty worker is killed directly without session/close")
}

func TestServeCanceledTurnStillClosesHeldSession(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "gate")
	require.NoError(t, os.WriteFile(gate, []byte("go"), 0o600))
	t.Setenv("FAKE_AGY_GATE", gate)

	s, log := newTestService(t, "gate")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", user("first"))))
	require.Equal(t, "working", first)

	require.NoError(t, os.Remove(gate))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := s.Serve(ctx, sessionTurn(t, "chat-a", user("first"), assistant(first), user("second")),
		func(ev nodeproto.AgyEvent) error {
			if ev.Kind == nodeproto.AgyText {
				cancel()
			}

			return nil
		})
	require.ErrorIs(t, err, context.Canceled)

	assert.Contains(t, readLog(t, log), "close s-1", "a canceled turn keeps the worker and closes the session")
}

// A turn arriving while the worker's background refill is mid-session/new waits for that refill and uses its
// prepared session, rather than racing ahead, leaking the refilled session, and opening another.
func TestServeWaitsForInFlightRefill(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "session-gate")
	t.Setenv("FAKE_AGY_SESSION_GATE", gate)

	s, log := newTestService(t, "pool")

	first := texts(serve(t, s, t.Context(), sessionTurn(t, "chat-a", user("first"))))
	require.Equal(t, "OK:s-1", first)

	require.Eventually(t, func() bool {
		return strings.Contains(readLog(t, log), "session/new s-2")
	}, 3*time.Second, 5*time.Millisecond, "background refill started session/new")

	inAcquire := make(chan struct{})
	var markAcquire sync.Once

	s.pool.mu.Lock()
	origNow := s.pool.now
	s.pool.now = func() time.Time {
		markAcquire.Do(func() { close(inAcquire) })

		return origNow()
	}
	s.pool.mu.Unlock()

	req := sessionTurn(t, "chat-b", user("second"))
	done := make(chan []nodeproto.AgyEvent, 1)
	errCh := make(chan error, 1)

	go func() {
		var events []nodeproto.AgyEvent

		errCh <- s.Serve(t.Context(), req, func(ev nodeproto.AgyEvent) error {
			events = append(events, ev)

			return nil
		})
		done <- events
	}()

	select {
	case <-inAcquire:
	case <-time.After(3 * time.Second):
		t.Fatal("second turn did not reach Pool.acquire")
	}

	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	second := texts(waitTurn(t, done))
	require.NoError(t, <-errCh)
	assert.Equal(t, "OK:s-2", second)
	// Turn two's own release refills s-3 in the background, so s-3 may appear after its prompt; only s-3 opened
	// before the prompt of s-2 means the turn skipped the in-flight refill.
	got := readLog(t, log)
	prompt := strings.Index(got, "prompt s-2")
	require.GreaterOrEqual(t, prompt, 0, "turn two prompted s-2")
	assert.NotContains(t, got[:prompt], "session/new s-3",
		"the next turn must wait for the in-flight refill instead of opening a third session")
}
