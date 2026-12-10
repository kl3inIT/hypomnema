package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Issue #2574: a prompt longer than agy keeps whole is sent in parts on one session, and a conversation's session
// survives its worker.

// numbered is n bytes or a little more of lines, each carrying tag and its own number, so a test can find every line.
func numbered(tag string, n int) string {
	var b strings.Builder

	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%s line %06d of the message\n", tag, i)
	}

	return b.String()
}

func textMessage(role, text string) ChatMessage {
	return ChatMessage{Role: role, Content: json.RawMessage(strconv.Quote(text))}
}

func blocksText(blocks []PromptBlock) string {
	var b strings.Builder

	for _, blk := range blocks {
		b.WriteString(blk.Text)
	}

	return b.String()
}

func TestPlanPromptKeepsAFittingPromptWhole(t *testing.T) {
	t.Parallel()

	parts, err := planPrompt([]ChatMessage{textMessage("user", "hi")}, 0, false)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	assert.Equal(t, foldMessages([]ChatMessage{textMessage("user", "hi")}, 0, false), parts[0])
}

// The parts cut on message boundaries: every message is whole in one part, in order, the context parts ask for an ACK
// and the last is the turn.
func TestPlanPromptCutsOnMessageBoundaries(t *testing.T) {
	t.Parallel()

	var msgs []ChatMessage

	for i := range 6 {
		msgs = append(msgs, textMessage("user", fmt.Sprintf("<<MSG%d>>\n%s<<END%d>>", i, numbered("m", 70_000), i)))
	}

	parts, err := planPrompt(msgs, 0, false)
	require.NoError(t, err)
	require.Greater(t, len(parts), 2)

	for i, p := range parts {
		text := blocksText(p)
		assert.LessOrEqual(t, len(text), agyPromptLimit, "part %d", i+1)
		assert.NotContains(t, text, "continued: piece", "no message needed a split")

		if i < len(parts)-1 {
			assert.Contains(t, text, fmt.Sprintf("[CONTEXT PART %d/%d]", i+1, len(parts)))
			assert.Contains(t, text, "Reply with exactly: ACK")
			assert.NotContains(t, text, continuationInstruction)
		} else {
			assert.Contains(t, text, fmt.Sprintf("[CONTEXT PART %d/%d, FINAL]", len(parts), len(parts)))
			assert.True(t, strings.HasSuffix(text, continuationInstruction), "the turn ends with the instruction")
		}
	}

	whole := ""
	for _, p := range parts {
		whole += blocksText(p)
	}

	last := -1

	for i := range msgs {
		start := strings.Index(whole, fmt.Sprintf("<<MSG%d>>", i))
		end := strings.Index(whole, fmt.Sprintf("<<END%d>>", i))

		require.GreaterOrEqual(t, start, 0, "message %d is sent", i)
		require.Greater(t, end, start)
		require.Greater(t, start, last, "in order")

		last = end

		// Whole in one part: no part boundary lies between its first and last line.
		held := 0

		for _, p := range parts {
			text := blocksText(p)
			if strings.Contains(text, fmt.Sprintf("<<MSG%d>>", i)) && strings.Contains(text, fmt.Sprintf("<<END%d>>", i)) {
				held++
			}
		}

		assert.Equal(t, 1, held, "message %d is whole in one part", i)
	}
}

// A tool call and its result are never cut apart when each fits a part.
func TestPlanPromptKeepsAToolFrameWhole(t *testing.T) {
	t.Parallel()

	msgs := []ChatMessage{textMessage("user", numbered("u", 100_000))}

	for i := range 3 {
		id := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			ChatMessage{Role: "assistant", ToolCalls: json.RawMessage(
				`[{"id":"` + id + `","type":"function","function":{"name":"read","arguments":"{}"}}]`)},
			ChatMessage{Role: "tool", ToolCallID: id, Name: "read", Content: json.RawMessage(
				strconv.Quote(numbered("r"+id, 90_000)))})
	}

	parts, err := planPrompt(msgs, 0, false)
	require.NoError(t, err)
	require.Greater(t, len(parts), 2)

	for i := range 3 {
		open := fmt.Sprintf(`<message role="tool" tool_call_id="call_%d" name="read">`, i)

		var held int

		for _, p := range parts {
			text := blocksText(p)
			if strings.Contains(text, open) {
				held++

				assert.Contains(t, text[strings.Index(text, open):], "</message>", "the result %d is closed in its part", i)
			}
		}

		assert.Equal(t, 1, held)
	}
}

// One message longer than a part is split at line boundaries with markers; no line is lost, repeated or cut.
func TestPlanPromptSplitsAGiantMessageAtLines(t *testing.T) {
	t.Parallel()

	giant := numbered("g", 500_000)

	parts, err := planPrompt([]ChatMessage{textMessage("user", giant)}, 0, false)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(parts), 3)

	var got strings.Builder

	for i, p := range parts {
		text := blocksText(p)
		assert.LessOrEqual(t, len(text), agyPromptLimit, "part %d", i+1)

		if i > 0 {
			assert.Contains(t, text, "continued: piece")
		}

		if i < len(parts)-1 {
			assert.Contains(t, text, "this message continues in piece")
		}

		for line := range strings.SplitSeq(text, "\n") {
			if strings.HasPrefix(line, "g line ") {
				got.WriteString(line + "\n")
			}
		}
	}

	assert.Equal(t, giant, got.String(), "every line, once, in order, whole")
}

// A single line longer than a part is cut by characters, never in the middle of one.
func TestPlanPromptSplitsAGiantLineByCharacters(t *testing.T) {
	t.Parallel()

	line := strings.Repeat("\u0111", 250_000) // 500,000 bytes of two-byte characters, no newline

	parts, err := planPrompt([]ChatMessage{textMessage("user", line)}, 0, false)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(parts), 3)

	total := 0

	for i, p := range parts {
		text := blocksText(p)
		assert.LessOrEqual(t, len(text), agyPromptLimit, "part %d", i+1)
		assert.True(t, utf8Valid(text), "part %d holds whole characters", i+1)

		total += strings.Count(text, "\u0111")
	}

	assert.Equal(t, 250_000, total)
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "\uFFFD") == s }

func TestPlanPromptRefusesMoreThanTheParts(t *testing.T) {
	t.Parallel()

	_, err := planPrompt([]ChatMessage{textMessage("user", strings.Repeat("a\n", agyPromptLimit*maxSegments))}, 0, false)
	require.ErrorIs(t, err, ErrContextOverflow)
}

// The whole history goes to agy as parts on one session, the ACKs are dropped, and only the last answer is the turn's.
func TestServeSendsALongFullSendInPartsAndKeepsOnlyTheLastAnswer(t *testing.T) {
	s, log := newTestService(t, "pool")

	var msgs []map[string]any

	for i := range 4 {
		msgs = append(msgs, user(fmt.Sprintf("<<MSG%d>> %s", i, numbered("q", 100_000))))
	}

	events := serve(t, s, t.Context(), sessionTurn(t, "chat-a", msgs...))
	require.Equal(t, "OK:s-1", texts(events), "the answers to the context parts are not the client's")
	require.Equal(t, nodeproto.AgyDone, events[len(events)-1].Kind)

	sent := prompts(t, log)["s-1"]
	require.GreaterOrEqual(t, len(sent), 3, "the history is sent in parts on one session")

	for i, p := range sent {
		assert.LessOrEqual(t, len(p), agyPromptLimit, "part %d", i+1)
	}

	assert.Contains(t, sent[0], "CONTEXT PART 1/")
	assert.Contains(t, sent[len(sent)-1], "FINAL")
	assert.Contains(t, sent[len(sent)-1], continuationInstruction)
	assert.Equal(t, 1, strings.Count(strings.Join(sent, ""), "<<MSG3>>"))

	// The session holds it all: the next turn sends only what came after.
	next := serve(t, s, t.Context(), sessionTurn(t, "chat-a", append(msgs, assistant("OK:s-1"), user("and then?"))...))
	require.Equal(t, "OK:s-1", texts(next))

	sent = prompts(t, log)["s-1"]
	assert.Contains(t, sent[len(sent)-1], "and then?")
	assert.NotContains(t, sent[len(sent)-1], "<<MSG0>>")
}

// The usage of a turn in parts is the last call's alone.
func TestServeReportsTheUsageOfTheLastPartAlone(t *testing.T) {
	t.Setenv("FAKE_AGY_TURN_USAGES", `[{"inputTokens":1000,"outputTokens":1},{"inputTokens":2000,"outputTokens":2},`+
		`{"inputTokens":3000,"outputTokens":3}]`)

	s, log := newTestService(t, "pool")

	events := serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		user(numbered("a", 120_000)), user(numbered("b", 120_000)), user("last")))

	require.Len(t, prompts(t, log)["s-1"], 2)

	done := events[len(events)-1]
	require.Equal(t, nodeproto.AgyDone, done.Kind)
	require.NotNil(t, done.Tokens)
	assert.EqualValues(t, 2000, done.Tokens.Input, "the second prompt's usage, not the sum")
}

// A part that agy answers with a banner fails the turn as that banner does.
func TestServeFailsALongTurnWhoseContextPartMeetsAQuota(t *testing.T) {
	s, _ := newTestService(t, "banner")
	t.Setenv("FAKE_AGY_BANNER", "\u26a0 quota exhausted for this account")

	events := serve(t, s, t.Context(), sessionTurn(t, "chat-a",
		user(numbered("a", 120_000)), user(numbered("b", 120_000))))

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrQuota, events[0].Error.Kind)
}

// restartedService is a node that started again over the same home: a new Service and so new agy processes.
func restartedService(t *testing.T, home string) *Service {
	t.Helper()

	bin := fakeAgy(t)
	s := NewService(home, func() (string, error) { return bin, nil }, nil)
	t.Cleanup(s.Close)

	return s
}

func storedConversations(t *testing.T, home string) []storedSession {
	t.Helper()

	var found []storedSession

	require.NoError(t, filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != storedSessionsFile {
			return err
		}

		raw, err := os.ReadFile(path) //nolint:gosec // The test's own file.
		require.NoError(t, err)

		var file storedSessions

		require.NoError(t, json.Unmarshal(raw, &file))

		found = append(found, file.Sessions...)

		return nil
	}))

	return found
}

// A conversation goes on after its worker ended: the next worker resumes the session in agy and sends only the
// messages after those it holds, by session/resume where agy declares it and by session/load where it declares only
// loadSession.
func TestServeResumesTheSessionAfterTheWorkerEnded(t *testing.T) {
	for _, tc := range []struct{ name, capResume, method string }{
		{"session/resume", "1", "session/resume s-1"},
		{"session/load", "", "session/load s-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "fake.log")
			t.Setenv("FAKE_AGY_MODE", "pool")
			t.Setenv("FAKE_AGY_LOG", log)
			t.Setenv("FAKE_AGY_CAP_RESUME", tc.capResume)

			home := t.TempDir()
			first := restartedService(t, home)

			a := texts(serve(t, first, t.Context(), sessionTurn(t, "chat-a", system, user("first question"))))
			require.Equal(t, "OK:s-1", a)
			require.NotEmpty(t, storedConversations(t, home), "the session is written to the account's home")

			first.Close() // The worker ends: its session was only in its memory.

			second := restartedService(t, home)
			b := texts(serve(t, second, t.Context(), sessionTurn(t, "chat-a",
				system, user("first question"), assistant(a), user("second question"))))

			assert.Equal(t, "OK:s-1", b, "the turn went on in the resumed session")
			assert.Contains(t, readLog(t, log), tc.method)

			sent := prompts(t, log)["s-1"]
			require.Len(t, sent, 2)
			assert.Contains(t, sent[1], "second question")
			assert.NotContains(t, sent[1], "first question", "the session holds the first turn")
			assert.NotContains(t, sent[1], "helpful bot", "the session holds the system prompt")
		})
	}
}

// A conversation whose history was rewritten is not resumed: a full send on a new session.
func TestServeDoesNotResumeARewrittenHistory(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("FAKE_AGY_MODE", "pool")
	t.Setenv("FAKE_AGY_LOG", log)

	home := t.TempDir()
	first := restartedService(t, home)

	a := texts(serve(t, first, t.Context(), sessionTurn(t, "chat-a", system, user("first question"))))
	first.Close()

	second := restartedService(t, home)
	serve(t, second, t.Context(), sessionTurn(t, "chat-a", system, user("a summary instead"), assistant(a), user("next")))

	assert.NotContains(t, readLog(t, log), "session/load")
	assert.NotContains(t, readLog(t, log), "session/resume")
}

// A session agy no longer has is dropped and the turn is a full send on a new session, as many parts as it takes.
func TestServeFallsBackToAFullSendInPartsWhenTheResumeFails(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("FAKE_AGY_MODE", "pool")
	t.Setenv("FAKE_AGY_LOG", log)

	home := t.TempDir()
	first := restartedService(t, home)

	long := []map[string]any{user("<<FIRST>> " + numbered("a", 110_000)), user("<<SECOND>> " + numbered("b", 110_000))}

	a := texts(serve(t, first, t.Context(), sessionTurn(t, "chat-a", long...)))
	first.Close()

	t.Setenv("FAKE_AGY_RESUME_ERROR", "Session not found")

	second := restartedService(t, home)
	events := serve(t, second, t.Context(), sessionTurn(t, "chat-a",
		append(long, assistant(a), user("<<THIRD>> and now?"))...))

	require.Equal(t, nodeproto.AgyDone, events[len(events)-1].Kind, "the turn is served: %+v", events)
	assert.Contains(t, readLog(t, log), "session/load s-1", "the resume was tried")

	// The new session was sent the whole history, in parts.
	var whole []string

	for _, p := range prompts(t, log) {
		if len(p) > 0 && strings.Contains(p[len(p)-1], "<<THIRD>>") {
			whole = p
		}
	}

	require.GreaterOrEqual(t, len(whole), 2)
	assert.Contains(t, strings.Join(whole, ""), "<<FIRST>>")
	assert.Contains(t, whole[len(whole)-1], "<<THIRD>>")

	// The record holds the new session's history alone: the dropped one is gone.
	var chat []storedSession

	for _, s := range storedConversations(t, home) {
		if s.Conversation == "chat-a" {
			chat = append(chat, s)
		}
	}

	require.Len(t, chat, 1)
	assert.Len(t, chat[0].Seen, 4)
}

// A session opened with other tools than this worker's is not resumed: agy fixes a process's tools at its start.
func TestRestoreSkipsASessionOfAnotherToolSet(t *testing.T) {
	t.Parallel()

	e := &poolEntry{
		dir: &AccountDir{Root: t.TempDir()}, resume: methodResume, toolsKey: "tools-b", now: time.Now,
		stored: []storedSession{{
			ID: "s-9", Conversation: "chat-a", Model: "m", Tools: "tools-a",
			Seen: digests([]ChatMessage{textMessage("user", "q")}), LastUsed: time.Now(),
		}},
		storedLoaded: true,
	}

	l := &lease{entry: e}

	got, from, err := l.restore(t.Context(), "chat-a", "m",
		[]ChatMessage{textMessage("user", "q"), textMessage("user", "next")})
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Zero(t, from)
}

// The record is bounded: by time, per conversation and in all, the newest kept.
func TestStoredSessionsAreBounded(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	e := &poolEntry{dir: &AccountDir{Root: t.TempDir()}, now: func() time.Time { return now }}

	e.stored = []storedSession{
		{ID: "old", Conversation: "c-old", LastUsed: now.Add(-storedSessionTTL - time.Minute)},
		{ID: "a1", Conversation: "c-a", LastUsed: now.Add(-4 * time.Minute)},
		{ID: "a2", Conversation: "c-a", LastUsed: now.Add(-3 * time.Minute)},
		{ID: "a3", Conversation: "c-a", LastUsed: now.Add(-2 * time.Minute)},
		{ID: "a4", Conversation: "c-a", LastUsed: now.Add(-1 * time.Minute)},
	}

	for i := range maxStoredSessions + 5 {
		e.stored = append(e.stored, storedSession{
			ID: fmt.Sprintf("x%d", i), Conversation: fmt.Sprintf("c-%d", i), LastUsed: now.Add(-time.Duration(i) * time.Second),
		})
	}

	e.storedLoaded = true
	e.saveStored()

	raw, err := os.ReadFile(e.storedPath())
	require.NoError(t, err)

	var file storedSessions

	require.NoError(t, json.Unmarshal(raw, &file))
	assert.Len(t, file.Sessions, maxStoredSessions)

	ids := map[string]bool{}
	for _, s := range file.Sessions {
		ids[s.ID] = true
	}

	assert.False(t, ids["old"], "past its time")
	assert.False(t, ids["a1"], "a conversation keeps its newest %d", maxStoredPerConversation)
	assert.True(t, ids["a4"])
	assert.False(t, ids[fmt.Sprintf("x%d", maxStoredSessions+4)], "the oldest past the bound goes")

	// A file of another version, or a damaged one, reads as an empty record.
	other := []byte(`{"version":99,"sessions":[{"id":"z","conversation":"c"}]}`)
	require.NoError(t, os.WriteFile(e.storedPath(), other, 0o600))

	fresh := &poolEntry{dir: e.dir, now: e.now}
	fresh.loadStored()
	assert.Empty(t, fresh.stored)
}
