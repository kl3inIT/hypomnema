package botasks_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/botasks"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The follower against the real store, with pi stood in for by the writes the supervisor makes: it reads the question
// (MarkDelivered), starts a turn (MarkChatTurn), keeps its replies and settles the turn (SettleChatTurn). Time is the
// test's clock.

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

type pi struct {
	mu      sync.Mutex
	working map[string]bool
	aborted []string
	off     bool
}

func (p *pi) Enabled() bool { return !p.off }

func (p *pi) Working(chat string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.working[chat]
}

func (p *pi) Idle(chat string) bool { return !p.Working(chat) }

func (p *pi) Abort(_ context.Context, chat string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.aborted = append(p.aborted, chat)

	return nil
}

type world struct {
	t        *testing.T
	svc      *orchestration.Service
	clock    *clock
	pi       *pi
	follower *botasks.Follower
	asker    orchestration.Bot
	asked    orchestration.Bot
	chat     orchestration.Chat
}

func newWorld(t *testing.T) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	n := 0
	w := &world{
		t: t, clock: &clock{now: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}, pi: &pi{working: map[string]bool{}},
	}
	w.svc = orchestration.New(db, w.clock, func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	})
	w.follower = botasks.New(w.svc, botasks.Config{
		Coordinator: w.pi, Now: w.clock.Now, Logger: slog.New(slog.DiscardHandler),
	})

	ctx := t.Context()

	w.asker, err = w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)

	w.asked, err = w.svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)

	w.chat, err = w.svc.CreateChat(ctx, w.asker.ID, "")
	require.NoError(t, err)

	return w
}

func (w *world) ask(question string) orchestration.BotAsk {
	w.t.Helper()

	ask, _, err := w.svc.AskBot(w.t.Context(), w.chat.ID, w.asked.ID, question)
	require.NoError(w.t, err)

	return ask
}

// read is pi taking the question, one second on.
func (w *world) read(ask orchestration.BotAsk) {
	w.t.Helper()
	w.clock.add(time.Second)
	require.NoError(w.t, w.svc.MarkDelivered(w.t.Context(), ask.WorkChat, ask.AskedSeq))
}

func (w *world) start(ask orchestration.BotAsk) {
	w.t.Helper()
	w.clock.add(time.Second)
	require.NoError(w.t, w.svc.MarkChatTurn(w.t.Context(), ask.WorkChat, "pi-1"))
}

func (w *world) say(ask orchestration.BotAsk, m orchestration.NewChatMessage) {
	w.t.Helper()
	_, err := w.svc.AddChatMessages(w.t.Context(), ask.WorkChat, m)
	require.NoError(w.t, err)
}

func (w *world) reply(ask orchestration.BotAsk, text string) {
	w.t.Helper()
	w.say(ask, orchestration.NewChatMessage{Role: orchestration.ChatCoordinator, Text: text})
}

func (w *world) settle(ask orchestration.BotAsk) {
	w.t.Helper()
	w.clock.add(time.Second)
	require.NoError(w.t, w.svc.SettleChatTurn(w.t.Context(), ask.WorkChat, "pi-1"))
}

func (w *world) follow() {
	w.t.Helper()
	w.follower.Follow(w.t.Context())
}

func (w *world) state(ask orchestration.BotAsk) orchestration.BotAsk {
	w.t.Helper()

	asks, err := w.svc.PendingBotAsks(w.t.Context())
	require.NoError(w.t, err)

	for _, a := range asks {
		if a.ID == ask.ID {
			return a
		}
	}

	row, _, err := w.svc.SettleBotAsk(w.t.Context(), ask.ID, orchestration.AskFailed, "probe")
	require.NoError(w.t, err)

	return row
}

// answers counts the lines that wake the asking chat with an answer.
func (w *world) answers() []orchestration.ChatMessage {
	w.t.Helper()

	msgs, err := w.svc.ListChatMessages(w.t.Context(), w.chat.ID, 0, 0)
	require.NoError(w.t, err)

	var out []orchestration.ChatMessage

	for _, m := range msgs {
		if strings.HasPrefix(m.Text, "<bot_answer") {
			out = append(out, m)
		}
	}

	return out
}

func system(kind orchestration.ChatKind, text string) orchestration.NewChatMessage {
	return orchestration.NewChatMessage{Role: orchestration.ChatSystem, Kind: kind, Text: text}
}

// Scenario: a normal end. The ask waits while the question is unread and while the turn runs, and settles as answered
// with the Bot's last reply once the turn settled; the asking chat is woken once.
func TestAnAnswerSettlesTheAskOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("What is the revenue?")

	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "the question is not read yet")

	w.read(ask)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "read, and no turn settled since")

	w.start(ask)
	w.reply(ask, "Let me look.")
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "the turn is open")

	w.reply(ask, "12 million")
	w.settle(ask)
	w.follow()
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "12 million", got.Answer)
	require.Len(t, w.answers(), 1, "the asking chat is woken once, with no owner mark")

	owner, err := w.svc.OwnerTurn(t.Context(), w.chat.ID)
	require.NoError(t, err)
	assert.False(t, owner)
}

// Scenario: a model call that failed and a stop each end the ask without an answer, whatever the Bot
// said before.
func TestAnEndWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		line  orchestration.NewChatMessage
		state orchestration.BotAskState
		text  string
	}{
		"failed":  {system(orchestration.ChatFailed, "Model call failed: overloaded"), orchestration.AskFailed, "overloaded"},
		"stopped": {system(orchestration.ChatStopped, "Stopped."), orchestration.AskStopped, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ask := w.ask("Q?")
			w.read(ask)
			w.start(ask)
			w.reply(ask, "A first reply, interim")
			w.say(ask, tc.line)
			w.settle(ask)
			w.follow()

			got := w.state(ask)
			assert.Equal(t, tc.state, got.State)
			assert.Contains(t, got.Answer, tc.text)
			assert.Len(t, w.answers(), 1)
		})
	}
}

// Scenario: pi exits during a turn. The supervisor writes a failed line and settles the turn (exitedMidTurn); the interim
// reply it kept is not the answer.
func TestACrashDuringTheTurnIsNotAnAnswer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.reply(ask, "Looking at the dashboard now")
	w.say(ask, system(orchestration.ChatFailed, "pi stopped before it finished its answer."))
	w.settle(ask)
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskFailed, got.State)
	assert.NotContains(t, got.Answer, "dashboard")
}

// Scenario: a turn settled with no reply at all is a failed ask, "no answer".
func TestATurnWithNoReplyIsNoAnswer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.settle(ask)
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskFailed, got.State)
	assert.Contains(t, got.Answer, "no answer")
}

// Scenario: pi dies after it read the question and before its turn began: nothing settles, so the ask waits for its
// 60 minutes, then fails; pi is stopped only when it still works.
func TestACrashBeforeTheTurnStartedTimesOut(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)

	w.clock.add(59 * time.Minute)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State)

	w.clock.add(2 * time.Minute)
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskFailed, got.State)
	assert.Contains(t, got.Answer, "60 minutes")
	assert.Empty(t, w.pi.aborted, "no pi works in it")
	assert.Len(t, w.answers(), 1)
}

// Scenario: the Bot still works at 60 minutes: its turn is stopped, and the ask fails.
func TestTheLimitStopsAWorkingPi(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.pi.working[ask.WorkChat] = true

	w.clock.add(61 * time.Minute)
	w.follow()

	assert.Equal(t, orchestration.AskFailed, w.state(ask).State)
	assert.Equal(t, []string{ask.WorkChat}, w.pi.aborted)
}

// Scenario: a restart cuts the turn and wakes the chat to continue it. A reply kept before the restart is not the
// answer: the mark is open and a continued line waits for pi. The turn that continues it gives the answer.
func TestAContinuedTurnWaitsForItsEnd(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.reply(ask, "Half of an answ")

	ctx := t.Context()
	require.NoError(t, w.svc.CutMarkedTurns(ctx))
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "a half reply kept before a restart is never taken")

	require.NoError(t, w.svc.ContinueCutTurn(ctx, ask.WorkChat))
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "the continued line waits for pi")

	waiting, err := w.svc.Undelivered(ctx, ask.WorkChat)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	require.NoError(t, w.svc.MarkDelivered(ctx, ask.WorkChat, waiting[0].Seq))

	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "the turn is marked until it settles")

	w.start(ask)
	w.reply(ask, "The whole answer")
	w.settle(ask)
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "The whole answer", got.Answer)
}

// Scenario: a cut turn that is not continued ends with a cut line: the ask fails, without taking the half reply.
func TestAnEndedCutTurnFailsTheAsk(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.reply(ask, "Half of an answ")

	require.NoError(t, w.svc.CutMarkedTurns(t.Context()))
	require.NoError(t, w.svc.EndCutTurn(t.Context(), ask.WorkChat))
	w.follow()

	got := w.state(ask)
	assert.Equal(t, orchestration.AskFailed, got.State)
	assert.NotContains(t, got.Answer, "Half")

	msgs, err := w.svc.ListChatMessages(t.Context(), ask.WorkChat, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, "A restart cut this answer; Asker was told.", msgs[len(msgs)-1].Text)
}

// Scenario: restarts in a loop hold the cut turns: the mark stays and nothing wakes, so the ask waits for its 60
// minutes.
func TestHeldCutTurnsTimeOut(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.reply(ask, "Half")

	require.NoError(t, w.svc.CutMarkedTurns(t.Context()))
	require.NoError(t, w.svc.HoldCutTurns(t.Context()))
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(ask).State)

	w.clock.add(61 * time.Minute)
	w.follow()
	assert.Equal(t, orchestration.AskFailed, w.state(ask).State)
}

// Scenario: the work chat answers a second question. The earlier turn's settle is no end of it: the question is not
// read yet, and once read the ask waits for a turn that settles at or after it (the gap between reading and the start).
func TestALaterQuestionWaitsForItsOwnTurn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := w.ask("First?")
	w.read(first)
	w.start(first)
	w.reply(first, "One")
	w.settle(first)
	w.follow()
	require.Equal(t, orchestration.AskAnswered, w.state(first).State)

	second := w.ask("Second?")
	require.Equal(t, first.WorkChat, second.WorkChat)

	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(second).State, "not read: an earlier turn's end is not its end")

	w.read(second)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(second).State, "between reading it and the turn's start")

	w.start(second)
	w.reply(second, "Two")
	w.settle(second)
	w.follow()

	got := w.state(second)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "Two", got.Answer, "only the lines after its own question")
}

// Scenario: a control plane with nothing that answers chats fails the ask at once.
func TestNothingToAnswerFailsTheAsk(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.pi.off = true

	ask := w.ask("Q?")
	w.follow()

	assert.Equal(t, orchestration.AskFailed, w.state(ask).State)
}

// Scenario (issue #2250, review of PR #2252): the owner wrote in the work chat after an ask settled, and the next
// question reached the running turn as a steer. He pressed Stop: the turn's stopped line comes after the question's
// line, the question is dropped and read again. The stop belongs to the earlier turn: the ask waits for the turn that
// reads its question, and is answered by it.
func TestAStopOfAnEarlierTurnIsNotTheEndOfARedeliveredQuestion(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := w.ask("First?")
	w.read(first)
	w.start(first)
	w.reply(first, "One")
	w.settle(first)
	w.follow()
	require.Equal(t, orchestration.AskAnswered, w.state(first).State)

	// The owner's own turn runs in the work chat; the next question arrives while it works.
	w.clock.add(time.Second)
	require.NoError(t, w.svc.MarkChatTurn(t.Context(), first.WorkChat, "pi-owner"))

	second := w.ask("Second?")

	w.clock.add(time.Second)
	w.say(second, system(orchestration.ChatStopped, "Stopped."))
	require.NoError(t, w.svc.SettleChatTurn(t.Context(), first.WorkChat, "pi-owner"))
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(second).State, "the question is not read yet")

	// The question is sent again; between its reading and its turn's start the earlier stop is no end.
	w.read(second)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(second).State, "a stop before the question was read")

	w.start(second)
	w.reply(second, "Two")
	w.settle(second)
	w.follow()

	got := w.state(second)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "Two", got.Answer)
}

// Scenario (issue #2250, review of PR #2252): a half reply kept before a restart, while turn_started_at is still set
// and no pi runs, must not settle the follower (condition c). Even when last_turn_at is already at or after delivered_at
// (so condition d alone would hold), an open turn keeps the ask pending until it settles.
func TestAHalfReplyBeforeRestartWithOpenTurnDoesNotSettle(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ask := w.ask("Q?")
	w.read(ask)
	w.start(ask)
	w.reply(ask, "Half of an answ")

	// Restart: pi is gone (Working == false), a fresh follower starts, and turn_started_at is still set.
	w.pi.working[ask.WorkChat] = false
	restarted := botasks.New(w.svc, botasks.Config{
		Coordinator: w.pi, Now: w.clock.Now, Logger: slog.New(slog.DiscardHandler),
	})
	restarted.Follow(t.Context())
	assert.Equal(t, orchestration.AskPending, w.state(ask).State, "half reply before restart must not settle")

	// Pin condition (c) directly: even if last_turn_at >= delivered_at (condition d holds), an open turn
	// (turn_started_at set) with a half reply must still not settle.
	w.settle(ask)
	w.start(ask)
	w.reply(ask, "Half of the continued answ")

	progress, err := w.svc.BotAskProgress(t.Context(), ask)
	require.NoError(t, err)
	require.NotNil(t, progress.Delivered)
	require.NotNil(t, progress.LastTurnAt)
	require.False(t, progress.LastTurnAt.Before(*progress.Delivered), "condition d holds")
	require.True(t, progress.TurnOpen, "turn_started_at is set")

	restarted.Follow(t.Context())
	assert.Equal(t, orchestration.AskPending, w.state(ask).State,
		"open turn blocks settling even when last_turn_at >= delivered_at")

	w.reply(ask, "The complete answer")
	w.settle(ask)
	restarted.Follow(t.Context())

	got := w.state(ask)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "The complete answer", got.Answer)
}

// Scenario (issue #2250, review of PR #2252): in the window between markRead (MarkDeliveredSeqs) and agent_start
// (MarkChatTurn), the question is delivered, nothing is undelivered, and turn_started_at is still clear. The follower
// must not settle the ask in that window, on either a fresh work chat or one with an earlier settled turn.
func TestTheMarkReadAgentStartWindowDoesNotSettle(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	// Fresh work chat: markRead has run, agent_start has not.
	first := w.ask("First?")
	w.clock.add(time.Second)
	require.NoError(t, w.svc.MarkDeliveredSeqs(ctx, first.WorkChat, []int64{first.AskedSeq}))

	progress, err := w.svc.BotAskProgress(ctx, first)
	require.NoError(t, err)
	require.NotNil(t, progress.Delivered)
	require.False(t, progress.TurnOpen)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(first).State, "fresh chat in markRead/agent_start window")

	w.start(first)
	w.reply(first, "One")
	w.settle(first)
	w.follow()
	require.Equal(t, orchestration.AskAnswered, w.state(first).State)

	// Reused work chat with an earlier last_turn_at: markRead has run, agent_start has not.
	second := w.ask("Second?")
	w.clock.add(time.Second)
	require.NoError(t, w.svc.MarkDeliveredSeqs(ctx, second.WorkChat, []int64{second.AskedSeq}))

	progress, err = w.svc.BotAskProgress(ctx, second)
	require.NoError(t, err)
	require.NotNil(t, progress.Delivered)
	require.NotNil(t, progress.LastTurnAt)
	require.False(t, progress.TurnOpen)
	w.follow()
	assert.Equal(t, orchestration.AskPending, w.state(second).State, "reused chat in markRead/agent_start window")

	w.start(second)
	w.reply(second, "Two")
	w.settle(second)
	w.follow()

	got := w.state(second)
	assert.Equal(t, orchestration.AskAnswered, got.State)
	assert.Equal(t, "Two", got.Answer)
}
