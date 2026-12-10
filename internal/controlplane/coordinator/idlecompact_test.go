package coordinator

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

// idleCompactPi records every command sent to pi and lets tests inject compact or prompt failures.
type idleCompactPi struct {
	t          *testing.T
	p          *proc
	commands   []string
	steers     int
	prompts    []string
	compactErr string
	promptErr  string
}

func (w *idleCompactPi) Write(line []byte) (int, error) {
	var cmd map[string]any
	if err := json.Unmarshal(line, &cmd); err != nil {
		return 0, err
	}

	kind := fmt.Sprint(cmd["type"])
	w.commands = append(w.commands, kind)

	data, success, errText := json.RawMessage(`{}`), true, ""

	switch kind {
	case "compact":
		if w.compactErr != "" {
			success = false
			errText = w.compactErr
		} else {
			data = json.RawMessage(`{"summary":"compacted","tokensBefore":120000}`)
		}
	case "prompt":
		w.prompts = append(w.prompts, fmt.Sprint(cmd["message"]))
		if cmd["streamingBehavior"] == "steer" {
			w.steers++
		}

		if w.promptErr != "" {
			success = false
			errText = w.promptErr
		} else {
			data = json.RawMessage(`{"disposition":"started"}`)
		}
	}

	reply, err := json.Marshal(map[string]any{
		"type": "response", "id": cmd["id"], "command": kind, "success": success, "error": errText, "data": data,
	})
	if err != nil {
		return 0, err
	}

	w.p.handle(w.t.Context(), reply)

	return len(line), nil
}

func (*idleCompactPi) Close() error { return nil }

func newIdleCompactHarness(t *testing.T) (
	*orchestration.Service, *testClock, *Supervisor, *proc, *idleCompactPi, string,
) {
	t.Helper()

	svc, clock := newStore(t)
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	chat, err := svc.CreateChat(t.Context(), "", "")
	require.NoError(t, err)

	sup := New(svc, Config{Command: []string{"pi"}})
	p := &proc{
		s: sup, chatID: chat.ID, token: "idle-test-pi", done: make(chan struct{}), lastActive: start,
		waiting: map[string]chan response{}, calls: map[string]json.RawMessage{},
	}
	pi := &idleCompactPi{t: t, p: p}
	p.stdin = pi
	sup.procs[chat.ID] = p

	return svc, clock, sup, p, pi, chat.ID
}

// settleTurn records a completed model turn at the clock's current time with the given context token count.
func settleTurn(t *testing.T, svc *orchestration.Service, p *proc, tokens *int64) {
	t.Helper()

	ctx := t.Context()
	p.handle(ctx, []byte(`{"type":"agent_start"}`))
	require.NoError(t, svc.SetChatContextUsage(ctx, p.chatID, orchestration.ContextUsage{
		Window: 400_000, Tokens: tokens,
	}))
	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
}

// Scenario (issue #1928): a Bot chat with > 80k stored context tokens wakes after >= 1h idle (past Anthropic's 1h
// prompt-cache TTL). Even though AddChatMessage advances chats.updated_at before deliver runs, last_turn_at keeps the
// previous turn's finish time, so the supervisor compacts before sending the prompt.
func TestIdleCompactionTriggersAfterOneHourAndLargeContext(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(120_000)
	settleTurn(t, svc, p, &tokens)

	chat, err := svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t0, *chat.LastTurnAt)

	// Wake the chat exactly at the 1h cache-TTL boundary; AddChatMessage advances updated_at to t0+1h before deliver.
	t1 := t0.Add(time.Hour)
	clock.set(t1)
	_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "continue where we left off")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	assert.Zero(t, pi.steers, "prompt after idle compaction must start a fresh turn, not steer")
	assert.Equal(t, []string{"continue where we left off"}, pi.prompts)

	// Settling the new turn advances last_turn_at to t1.
	small := int64(25_000)
	settleTurn(t, svc, p, &small)

	chat, err = svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t1, *chat.LastTurnAt)
}

func TestIdleCompactionSkipsWarmSmallAndUnmeasuredChats(t *testing.T) {
	t.Parallel()

	t.Run("warm chat under 1h idle", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(150_000)
		settleTurn(t, svc, p, &tokens)

		clock.set(t0.Add(time.Hour - time.Second))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "quick follow-up")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("small chat at or below 80k tokens", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(80_000)
		settleTurn(t, svc, p, &tokens)

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "small idle thread")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("no measured tokens after prior compaction", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		settleTurn(t, svc, p, nil)

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "already compacted")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("no recorded last_turn_at", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(150_000)
		require.NoError(t, svc.SetChatContextUsage(ctx, chatID, orchestration.ContextUsage{
			Window: 400_000, Tokens: &tokens,
		}))

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "pre-migration chat")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})
}

// Scenario (issue #1928): idle compaction fails open — a failed compact command never blocks the owner's prompt and
// never injects a failure row into the chat, and a retry on the same stale last_turn_at does not loop on compact.
func TestIdleCompactionFailsOpenAndDoesNotLoop(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(120_000)
	settleTurn(t, svc, p, &tokens)

	clock.set(t0.Add(2 * time.Hour))
	_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "do not block me")
	require.NoError(t, err)

	// First delivery: compact fails and prompt also fails, leaving last_turn_at unchanged.
	pi.compactErr = "Nothing to compact (session too small)"
	pi.promptErr = "temporary send failure"

	require.Error(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)

	// Retry delivery with prompt now succeeding: compact is NOT retried for the same last_turn_at.
	pi.promptErr = ""
	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt", "prompt"}, pi.commands)
	assert.Zero(t, pi.steers)

	msgs, err := svc.ListChatMessages(ctx, chatID, 0, 20)
	require.NoError(t, err)

	for _, m := range msgs {
		assert.NotEqual(t, orchestration.ChatFailed, m.Kind, "idle compaction failure must not add a failed row")
	}
}

// Scenario (issue #1928): stopping an idle pi after DefaultIdleAfter (30m) calls exitedMidTurn -> SettleChatTurn on an
// already-settled chat. Because the turn mark is already clear, last_turn_at must NOT advance, so waking at 1h still
// triggers idle compaction.
func TestIdlePiStopDoesNotAdvanceLastTurnAt(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(110_000)
	settleTurn(t, svc, p, &tokens)

	// Simulate idle pi reaping at t0+30m.
	clock.set(t0.Add(DefaultIdleAfter))
	sup.exitedMidTurn(ctx, p)

	chat, err := svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t0, *chat.LastTurnAt, "exiting an idle pi must not advance last_turn_at")

	// Wake at t0+1h: idle duration is still 1h, so compaction fires.
	clock.set(t0.Add(time.Hour))
	_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake after idle stop")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
}

// attachIdleCompactPi wires a fake pi process onto sup for chatID at start.
func attachIdleCompactPi(t *testing.T, sup *Supervisor, chatID string, start time.Time) (*proc, *idleCompactPi) {
	t.Helper()

	p := &proc{
		s: sup, chatID: chatID, token: "idle-test-pi", done: make(chan struct{}), lastActive: start,
		waiting: map[string]chan response{}, calls: map[string]json.RawMessage{},
	}
	pi := &idleCompactPi{t: t, p: p}
	p.stdin = pi
	sup.procs[chatID] = p

	return p, pi
}

// seedPreMigrationReply writes a real pi assistant reply (with JSON text parts, as keepReply writes) and sets
// context_tokens without setting last_turn_at, modeling a pre-00243 chat.
func seedPreMigrationReply(t *testing.T, svc *orchestration.Service, chatID string, tokens int64) {
	t.Helper()

	ctx := t.Context()
	raw, err := json.Marshal([]Part{{Type: "text", Text: "earlier assistant reply"}})
	require.NoError(t, err)

	_, err = svc.AddChatMessageParts(ctx, chatID, orchestration.ChatCoordinator, "earlier assistant reply", raw)
	require.NoError(t, err)
	require.NoError(t, svc.SetChatContextUsage(ctx, chatID, orchestration.ContextUsage{
		Window: 400_000, Tokens: &tokens,
	}))
}

// Scenario (issue #2550): a pre-00243 chat (or one whose first turn was cleared without settling) has
// last_turn_at = NULL in chats, but has an earlier assistant reply in chat_messages. Waking after >= 1h with > 80k
// context tokens must fall back to the latest assistant message timestamp and compact before sending the prompt.
func TestIdleCompactionFallbackLastTurnAtForPreMigrationChat(t *testing.T) {
	t.Parallel()

	svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	seedPreMigrationReply(t, svc, chatID, 120_000)

	chat, err := svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.Nil(t, chat.LastTurnAt, "pre-migration chat has NULL last_turn_at")

	clock.set(t0.Add(2 * time.Hour))
	_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake pre-migration chat")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
}

// Scenario (issue #2550): non-pi coordinator notices written by TellChat (Routine run cards with type=routine_run, or
// operational alerts with parts=NULL) do not run pi or warm Anthropic's prompt cache, so they must not reset the
// fallback idle clock. Conversely, a pre-00243 chat whose only prior pi output was a tool call (role=tool) still has a
// real model turn timestamp to fall back to.
func TestIdleCompactionFallbackIgnoresTellChatNotices(t *testing.T) {
	t.Parallel()

	t.Run("routine run notice does not reset fallback idle clock", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		seedPreMigrationReply(t, svc, chatID, 120_000)

		clock.set(t0.Add(150 * time.Minute))
		require.NoError(t, svc.TellChat(ctx, chatID, "Routine finished", "rtn_1", "rrn_1"))

		clock.set(t0.Add(180 * time.Minute))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake after routine notice")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("alert notice without parts does not reset fallback idle clock", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		seedPreMigrationReply(t, svc, chatID, 120_000)

		clock.set(t0.Add(150 * time.Minute))
		require.NoError(t, svc.TellChat(ctx, chatID, "Disk space low on node", "", ""))

		clock.set(t0.Add(180 * time.Minute))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake after alert notice")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("tool-call-only pre-migration chat still compacts", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		raw, err := json.Marshal([]Part{{Type: "tool_result", ID: "call_1", Name: "bash", Output: "ok"}})
		require.NoError(t, err)
		_, err = svc.AddChatMessageParts(ctx, chatID, orchestration.ChatTool, "$ echo ok", raw)
		require.NoError(t, err)

		tokens := int64(120_000)
		require.NoError(t, svc.SetChatContextUsage(ctx, chatID, orchestration.ContextUsage{
			Window: 400_000, Tokens: &tokens,
		}))

		clock.set(t0.Add(2 * time.Hour))
		_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake tool-only chat")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})
}

// Scenario (issue #2550): every wake path (web/CLI owner message, Channel/Lark inbound message, Inbox wake-up,
// Routine chat wake-up, control-plane WakeChat, and Run event WakeChats) routes through Supervisor.deliver and runs
// idle compaction when the chat has > 80k tokens and has been idle >= 1h.
func TestIdleCompactionRunsAcrossAllWakePaths(t *testing.T) {
	t.Parallel()

	t.Run("web/cli owner message", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		seedPreMigrationReply(t, svc, chatID, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "hello from web")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("channel/lark message", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		seedPreMigrationReply(t, svc, chatID, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		_, _, err := svc.SendOwnerMessage(ctx, chatID, orchestration.NewChatMessage{
			Role: orchestration.ChatOwner, Text: "[Linh]: status?",
			Sender: &orchestration.ChatSender{ID: "ou_linh", Name: "Linh"}, Via: orchestration.ChatViaChannel,
		}, false)
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("inbox wake-up", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, _, _ := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		todo, err := svc.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Owner}, inboxstore.NewTodo{
			Title:    "Follow up with partner",
			State:    inboxstore.Open,
			Source:   inboxstore.Source{Kind: inboxstore.ByHand},
			Assignee: inboxstore.Assignee{Kind: inboxstore.ABot, Name: orchestration.DefaultBotID},
		})
		require.NoError(t, err)
		require.NotEmpty(t, todo.Chat)

		p, pi := attachIdleCompactPi(t, sup, todo.Chat, t0)
		require.NoError(t, sup.deliver(ctx, todo.Chat))
		p.setWorking(false)
		pi.commands = nil

		seedPreMigrationReply(t, svc, todo.Chat, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		_, err = svc.Inbox().CommentWith(ctx, inboxstore.Actor{Kind: inboxstore.Owner}, todo.ID,
			"any update on this?", inboxstore.Attached{})
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, todo.Chat))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("routine chat wake-up", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, _, _ := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		r, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
			Name:         "daily-check",
			Bot:          orchestration.DefaultBotID,
			Kind:         routinestore.RoutinePrompt,
			Prompt:       "Check service health",
			EveryMinutes: 1440,
			Access:       routinestore.AccessRead,
		}, routinestore.RoutineAuthor{})
		require.NoError(t, err)

		started, err := svc.RunRoutineNow(ctx, r.ID)
		require.NoError(t, err)
		require.NotEmpty(t, started.Run.ChatID)

		p, pi := attachIdleCompactPi(t, sup, started.Run.ChatID, t0)
		require.NoError(t, sup.deliver(ctx, started.Run.ChatID))
		p.setWorking(false)
		pi.commands = nil

		seedPreMigrationReply(t, svc, started.Run.ChatID, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		require.NoError(t, svc.WakeChat(ctx, started.Run.ChatID, "Routine follow-up check"))

		require.NoError(t, sup.deliver(ctx, started.Run.ChatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("control-plane WakeChat", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		seedPreMigrationReply(t, svc, chatID, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		require.NoError(t, svc.WakeChat(ctx, chatID, "Background command exited 0"))

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})

	t.Run("control-plane WakeChats run event", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		run, err := svc.CreateRun(ctx, orchestration.NewRun{
			Objective: "verify nightly job", CreatedBy: "pi", ChatID: chatID,
		})
		require.NoError(t, err)

		seedPreMigrationReply(t, svc, chatID, 120_000)
		clock.set(t0.Add(2 * time.Hour))

		require.NoError(t, svc.FinishRun(ctx, run.ID))
		woken, err := svc.WakeChats(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, woken)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	})
}
