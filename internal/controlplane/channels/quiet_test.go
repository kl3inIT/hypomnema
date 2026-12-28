package channels_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

const (
	quietPi = "quiet-pi"
	// quietWait bounds a wait for a turn of a pi that runs as a process of its own, slow to start on a loaded machine.
	quietWait = time.Minute
)

// TestMain lets the test binary play pi for the tests that run the real supervisor under the Channels.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == quietPi {
		playQuietPi()

		return
	}

	os.Exit(m.Run())
}

// playQuietPi answers a prompt with what its [pi:a|b] says: each piece a text delta, "tool" a tool call before the
// rest. An approval's answer, which says nothing of the kind, ends quiet.
func playQuietPi() {
	in := bufio.NewReader(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	emit := func(v map[string]any) {
		if err := out.Encode(v); err != nil {
			os.Exit(4)
		}
	}

	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}

		var cmd map[string]any
		if json.Unmarshal(line, &cmd) != nil {
			continue // the token
		}

		reply := map[string]any{"type": "response", "id": cmd["id"], "command": cmd["type"], "success": true}
		if cmd["type"] != "prompt" {
			emit(reply)

			continue
		}

		reply["data"] = map[string]any{"disposition": "started"}
		emit(reply)

		text, _ := cmd["message"].(string)
		script := "echo"

		switch _, after, found := strings.Cut(text, "[pi:"); {
		case found:
			script, _, _ = strings.Cut(after, "]")
		case strings.Contains(text, "Denied:") || strings.Contains(text, "Approved:"):
			script = "NO_REPLY"
		}

		pieces := strings.Split(script, "|")

		emit(map[string]any{"type": "agent_start"})

		if pieces[0] == "tool" {
			pieces = pieces[1:]

			emit(map[string]any{"type": "tool_execution_start", "toolCallId": "c1", "toolName": "bash",
				"args": map[string]any{"command": "true"}})
			emit(map[string]any{"type": "tool_execution_end", "toolCallId": "c1", "toolName": "bash",
				"result": map[string]any{"content": []map[string]any{}}})
		}

		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})

		for _, p := range pieces {
			emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{
				"type": "text_delta", "contentIndex": 0, "delta": strings.ReplaceAll(p, `\n`, "\n"),
			}})
		}

		emit(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "stop",
			"content": []map[string]any{{
				"type": "text", "text": strings.ReplaceAll(strings.Join(pieces, ""), `\n`, "\n"),
			}},
		}})
		emit(map[string]any{"type": "agent_settled", "aborted": false})
	}
}

// quietWorld is the Channel of the owner's direct chat with the real supervisor, its pi scripted.
type quietWorld struct {
	*world

	sup  *coordinator.Supervisor
	chat string
}

func newQuietWorld(t *testing.T) *quietWorld {
	t.Helper()

	w := newWorld(t)
	w.stop()

	sup := coordinator.New(w.orch, coordinator.Config{Command: []string{os.Args[0], quietPi}})
	w.coord = sup

	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = sup.Run(t.Context())
	}()

	t.Cleanup(func() { <-done })

	w.start()
	w.setUp(channelstore.ChannelOwner)

	return &quietWorld{world: w, sup: sup}
}

// turnEnds waits until pi was given everything and its turn is kept, one more reply of the Bot than before.
func (q *quietWorld) turnEnds(replies int) {
	q.t.Helper()

	require.Eventually(q.t, func() bool {
		left, err := q.orch.Undelivered(q.t.Context(), q.chat)
		require.NoError(q.t, err)

		return len(left) == 0 && !q.sup.Working(q.chat) && len(q.botRows()) == replies
	}, quietWait, tick)
}

func (q *quietWorld) botRows() []orchestration.ChatMessage {
	msgs, err := q.orch.ListChatMessages(q.t.Context(), q.chat, 0, 0)
	require.NoError(q.t, err)

	var out []orchestration.ChatMessage

	for _, m := range msgs {
		if m.Role == orchestration.ChatCoordinator {
			out = append(out, m)
		}
	}

	return out
}

// says is the owner writing to the Bot; the turn's kept reply is waited for.
func (q *quietWorld) says(id, text string, replies int) {
	q.t.Helper()

	q.lark.say(direct(id, ownerDM, ownerID, text))

	if q.chat == "" {
		require.Eventually(q.t, func() bool {
			for _, c := range q.larkChats() {
				q.chat = c.ChatID
			}

			return q.chat != ""
		}, quietWait, tick)
	}

	q.turnEnds(replies)
}

// wakes is a line of the control plane, which no person asked for.
func (q *quietWorld) wakes(text string, replies int) {
	q.t.Helper()

	require.NoError(q.t, q.orch.WakeChat(q.t.Context(), q.chat, text))
	q.turnEnds(replies)
}

// cards waits until the Channel was sent exactly these, and every mark on the messages is off.
func (q *quietWorld) cards(marked []string, want ...string) {
	q.t.Helper()

	require.Eventually(q.t, func() bool {
		var got []string
		for n := range q.lark.sent() {
			if c := q.lark.cardAt(n); c.closed {
				got = append(got, c.text)
			}
		}

		for _, m := range marked {
			if len(q.lark.marked(m)) != 0 {
				return false
			}
		}

		return assert.ObjectsAreEqual(want, got) && len(q.lark.sent()) == len(want)
	}, quietWait, tick, "sent: %v", q.lark.sent())
}

// Scenario (issue #2675): a turn a wake-up began ends with the marker alone, written in pieces after a tool call:
// the group hears nothing of it, not even the tool's status line, and no card is left open. The next person is
// answered as ever, and a marker among words is taken out of them.
func TestAQuietWakeUpSendsNothing(t *testing.T) {
	t.Parallel()

	q := newQuietWorld(t)

	q.says("om_1", "hello [pi:Hi |there.]", 1)
	q.wakes("Task t1 of run r1 is succeeded. [pi:tool|NO_|REP|LY]", 2)
	q.says("om_2", "and now? [pi:NO_|REPLY\\n\\n|Done. |NO_REPLY]", 3)
	q.wakes("Run r1 ended. [pi:tool|All |merged.]", 4)

	q.cards([]string{"om_1", "om_2"}, "Hi there.", "Done.", "All merged.")

	quiet := q.botRows()[1]
	assert.Empty(t, quiet.Text, "the marker is not kept as the Bot's message")
	assert.NotContains(t, strings.Join(q.texts(q.chat), "\n"), "coordinator: NO_REPLY")
}

// Scenario (issue #2675): an answer about the marker arrives whole, and a marker dressed in Markdown before a
// wake-up's words is taken out.
func TestALeadingMarkerIsStrippedOnlyWhenItStandsApart(t *testing.T) {
	t.Parallel()

	q := newQuietWorld(t)

	q.says("om_1", "what is it? [pi:NO_|REPLY |tells the Bot to stay quiet.]", 1)
	q.wakes("Run r1 ended. [pi:**NO_|REPLY** |All merged.]", 2)

	q.cards([]string{"om_1"}, "NO_REPLY tells the Bot to stay quiet.", "All merged.")
}

// Scenario (issue #2675): the owner answers an approval's card after the Bot replied; the Bot has nothing to add.
func TestAnApprovalAnsweredQuietSendsNothing(t *testing.T) {
	t.Parallel()

	q := newQuietWorld(t)
	q.says("om_1", "list the models [pi:Here they are.]", 1)

	for i, approve := range []bool{true, false} {
		a, _, err := q.orch.AskApproval(t.Context(), orchestration.NewApproval{
			Integration: "github", Label: "work", Action: "list", ActionName: "list models", ChatID: q.chat,
			MatchHash: "h" + string(rune('0'+i)), Title: "List the models",
		})
		require.NoError(t, err)

		scope := orchestration.ApprovalScope("")
		if approve {
			scope = orchestration.ScopeOnce
		}

		decided, err := q.orch.DecideApproval(t.Context(), a.ID, approve, scope)
		require.NoError(t, err)
		told, err := q.orch.TellAgentOfApproval(t.Context(), decided)
		require.NoError(t, err)
		require.True(t, told)

		q.turnEnds(2 + i)
	}

	q.says("om_2", "thanks [pi:Sure.]", 4)
	q.cards([]string{"om_1", "om_2"}, "Here they are.", "Sure.")
}

// Scenario (issue #2675): a person's message the Bot ends quiet all the same sends nothing, and its mark comes off.
func TestAQuietReplyToAPersonTakesTheMarkOff(t *testing.T) {
	t.Parallel()

	q := newQuietWorld(t)
	q.says("om_1", "ok [pi:NO_REPLY]", 1)
	q.cards([]string{"om_1"})

	// A restart sends nothing again.
	q.stop()
	q.start()
	q.run(main)
	q.says("om_2", "again [pi:Yes.]", 2)
	q.cards([]string{"om_1", "om_2"}, "Yes.")
}

// Scenario (issue #2675): the quiet row of one turn is read while the next turn's reply is being written: the
// person's message keeps its mark until that reply is there.
func TestAQuietRowLeavesTheMarkToTheReplyBeingWritten(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.start()
	w.setUp(channelstore.ChannelOwner)

	w.lark.say(direct("om_1", ownerDM, ownerID, "status?"))
	chat := w.chatOf(ownerDM)
	require.Eventually(t, func() bool { return len(w.lark.marked("om_1")) == 1 }, eventual, tick)

	w.pi.works(chat, true)

	// The next reply's first words arrive before the relay reads the row.
	release := w.holdReading(t)

	quiet, err := w.orch.AddChatMessages(t.Context(), chat, quietRow)
	require.NoError(t, err)
	w.pi.frame(chat, coordinator.FrameDelta, map[string]any{"kind": "text", "index": 0, "delta": "Looking"})
	release()

	// The relay handles the frame after the one that records the row as sent is done with it.
	require.Eventually(t, func() bool {
		chats := w.larkChats()

		return len(chats) == 1 && chats[0].SentSeq >= quiet[0].Seq && len(w.lark.sent()) == 1
	}, eventual, tick)
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
	require.Eventually(t, func() bool { return strings.Contains(w.lark.cardAt(0).text, "bash") }, eventual, tick)
	assert.Len(t, w.lark.marked("om_1"), 1, "the message still waits for the reply being written")
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})

	_, err = w.orch.AddChatMessage(t.Context(), chat, orchestration.ChatCoordinator, "Looking good.")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(w.lark.marked("om_1")) == 0 }, eventual, tick)
	last := w.lark.cardAt(0)
	assert.Equal(t, "Looking good.", last.text)
	assert.Equal(t, "om_1", last.replyTo)
	assert.True(t, last.closed)
}

// queuedBehind is om_1, which pi was given, and om_2, written while pi works on it and so queued.
func queuedBehind(t *testing.T) (*world, string) {
	t.Helper()

	w := newWorld(t)
	w.start()
	w.setUp(channelstore.ChannelOwner)

	w.lark.say(direct("om_1", ownerDM, ownerID, "status?"))
	chat := w.chatOf(ownerDM)
	require.Eventually(t, func() bool { return len(w.lark.marked("om_1")) == 1 }, eventual, tick)

	rows, err := w.orch.Undelivered(t.Context(), chat)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NoError(t, w.orch.MarkDelivered(t.Context(), chat, rows[0].Seq))

	w.pi.works(chat, true)
	w.lark.say(direct("om_2", ownerDM, ownerID, "and then?"))
	require.Eventually(t, func() bool { return len(w.lark.marked("om_2")) == 1 }, eventual, tick)

	return w, chat
}

var quietRow = orchestration.NewChatMessage{
	Role: orchestration.ChatCoordinator, Parts: json.RawMessage(`[{"type":"text","text":""}]`),
}

// answersTheQueued is the turn of the queued message: pi is given it and replies, and the reply quotes quoted.
func (w *world) answersTheQueued(t *testing.T, chat, quoted string) {
	t.Helper()

	n, err := w.orch.TakeChatQueue(t.Context(), chat)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	_, err = w.orch.AddChatMessage(t.Context(), chat, orchestration.ChatCoordinator, "Then this.")
	require.NoError(t, err)

	var last card

	ok := assert.Eventually(t, func() bool {
		sent := len(w.lark.sent())
		if sent == 0 {
			return false
		}

		last = w.lark.cardAt(sent - 1)

		return last.closed && last.text == "Then this." && last.replyTo == quoted && len(w.lark.marked("om_2")) == 0
	}, eventual, tick)
	require.True(t, ok, "sent: %v, the last answers %q (want %q), marks on om_2: %v",
		w.lark.sent(), last.replyTo, quoted, w.lark.marked("om_2"))
}

// Scenario (issue #2951): a quiet turn ends while a person's message is queued behind it: only the mark of the
// message the turn held comes off, and the queued one is still quoted by its own reply.
func TestAQuietTurnLeavesTheQueuedMessageWaiting(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)

	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(w.lark.marked("om_1")) == 0 }, eventual, tick)
	assert.Len(t, w.lark.marked("om_2"), 1, "the queued message still waits")

	w.answersTheQueued(t, chat, "om_2")
}

// Scenario (issue #2951): the quiet row is read once a tool of a later turn has just ended: that turn's card stays
// open for its own reply.
func TestAQuietRowLeavesALaterTurnsCardOpen(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)
	before := len(w.lark.sent())

	release := w.holdReading(t)

	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow, orchestration.NewChatMessage{
		Role: orchestration.ChatTool, Text: "bash", Parts: json.RawMessage(`[{"type":"tool_result","id":"t1"}]`),
	})
	require.NoError(t, err)
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})
	release()

	require.Eventually(t, func() bool {
		return len(w.lark.sent()) == before+1 && len(w.lark.marked("om_1")) == 0
	}, eventual, tick)
	assert.False(t, w.lark.cardAt(before).closed, "the later turn's card: %q", w.lark.cardAt(before).text)

	w.answersTheQueued(t, chat, "om_1")
}

// Scenario (issue #2951): a turn opens a card with a tool and ends quiet, and the relay reads that once the next
// turn's reply is kept too: the card is the quiet turn's, and the next reply is a card of its own.
func TestALaterReplyDoesNotTakeAQuietTurnsCard(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)
	before := len(w.lark.sent())

	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
	require.Eventually(t, func() bool { return len(w.lark.sent()) == before+1 }, eventual, tick)
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})

	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow, orchestration.NewChatMessage{
		Role: orchestration.ChatCoordinator, Text: "Then this.",
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return len(w.lark.sent()) == before+2 && w.lark.cardAt(before+1).closed
	}, eventual, tick, "sent: %v", w.lark.sent())
	assert.Equal(t, "(no answer)", w.lark.cardAt(before).text)
	assert.Equal(t, "Then this.", w.lark.cardAt(before+1).text)
}

// holdReading stops the chat's relay before it lists the chat's messages, until release is called. It wakes the
// relay and returns once it is stopped there: a listing already past the hook would otherwise read rows kept after
// this returns, ahead of the frames the test sends for them, an order pi's supervisor never produces.
func (w *world) holdReading(t *testing.T) (release func()) {
	t.Helper()

	entered := make(chan struct{}, 1)
	gate := make(chan struct{})

	w.asks.mu.Lock()
	w.asks.reading = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	w.asks.mu.Unlock()

	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)

	w.asks.changed()

	select {
	case <-entered:
	case <-time.After(eventual):
		require.FailNow(t, "the relay did not list the chat's messages")
	}

	return release
}

// Scenario (issue #2951): a quiet turn's card closes without wiping the text the next turn already streamed, so the
// next turn's reply shows from its first word.
func TestAQuietTurnClosesItsCardWithoutWipingTheNextTurnsText(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)
	before := len(w.lark.sent())

	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
	require.Eventually(t, func() bool { return len(w.lark.sent()) == before+1 }, eventual, tick)
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})

	release := w.holdReading(t)

	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow)
	require.NoError(t, err)

	w.pi.frame(chat, coordinator.FrameReset, nil)
	w.pi.frame(chat, coordinator.FrameDelta, map[string]any{"kind": "text", "index": 0, "delta": "First "})
	release()

	require.Eventually(t, func() bool { return w.lark.cardAt(before).closed }, eventual, tick)
	w.pi.frame(chat, coordinator.FrameDelta, map[string]any{"kind": "text", "index": 0, "delta": "second"})
	require.Eventually(t, func() bool { return len(w.lark.sent()) == before+2 }, eventual, tick, "sent: %v", w.lark.sent())
	assert.Contains(t, w.lark.cardAt(before+1).text, "First second")
	assert.Equal(t, "om_2", w.lark.cardAt(before+1).replyTo)
}

// Scenario (issue #2951): the quiet turn's tool frames stayed buffered while its quiet row and the next turn's reply
// were kept: the quiet turn's card closes with no answer and the next reply is a card of its own.
func TestBufferedQuietToolFramesCloseTheQuietTurnsCard(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)
	before := len(w.lark.sent())

	release := w.holdReading(t)

	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow, orchestration.NewChatMessage{
		Role: orchestration.ChatCoordinator, Text: "Then this.",
	})
	require.NoError(t, err)

	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
	w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})
	release()

	require.Eventually(t, func() bool {
		return len(w.lark.sent()) == before+2 && w.lark.cardAt(before+1).closed
	}, eventual, tick, "sent: %v", w.lark.sent())
	assert.Equal(t, "(no answer)", w.lark.cardAt(before).text)
	assert.Equal(t, "om_1", w.lark.cardAt(before).replyTo)
	assert.Equal(t, "Then this.", w.lark.cardAt(before+1).text)
	assert.Equal(t, "om_2", w.lark.cardAt(before+1).replyTo)
	require.Eventually(t, func() bool {
		return len(w.lark.marked("om_1")) == 0 && len(w.lark.marked("om_2")) == 0
	}, eventual, tick)
}

// Scenario (issue #2951): a slow Channel reads a quiet row only once the next turn streamed its reply, kept it, ran
// a tool and began another reply: each reply reaches the chat once, in order.
func TestAReplyKeptBehindAQuietRowIsSentOnce(t *testing.T) {
	t.Parallel()

	for name, card := range map[string]bool{"the quiet turn opened a card": true, "the quiet turn opened none": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, chat := queuedBehind(t)
			before := len(w.lark.sent())

			var want []string

			if card {
				w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t1", "name": "bash"})
				require.Eventually(t, func() bool { return len(w.lark.sent()) == before+1 }, eventual, tick)
				w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t1"})

				want = []string{"(no answer)"}
			}

			release := w.holdReading(t)

			_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow)
			require.NoError(t, err)

			says := func(text string) {
				w.pi.frame(chat, coordinator.FrameReset, nil)
				w.pi.frame(chat, coordinator.FrameDelta, map[string]any{"kind": "text", "index": 0, "delta": text})

				_, err := w.orch.AddChatMessage(t.Context(), chat, orchestration.ChatCoordinator, text)
				require.NoError(t, err)
			}

			says("Later answer.")
			w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "start", "id": "t2", "name": "bash"})
			w.pi.frame(chat, coordinator.FrameTool, map[string]any{"phase": "end", "id": "t2"})
			_, err = w.orch.AddChatMessages(t.Context(), chat, orchestration.NewChatMessage{
				Role: orchestration.ChatTool, Text: "bash", Parts: json.RawMessage(`[{"type":"tool_result","id":"t2"}]`),
			})
			require.NoError(t, err)
			says("Third answer.")
			release()

			want = append(want, "Later answer.", "Third answer.")

			var got []string

			ok := assert.Eventually(t, func() bool {
				got = nil

				for n := before; n < len(w.lark.sent()); n++ {
					if c := w.lark.cardAt(n); c.closed {
						got = append(got, c.text)
					}
				}

				return len(w.lark.sent()) == before+len(want) && assert.ObjectsAreEqual(want, got)
			}, eventual, tick)
			require.True(t, ok, "closed: %q", got)
		})
	}
}

// gives has pi given the chat's message with the text, and no other.
func (w *world) gives(t *testing.T, chat, text string) {
	t.Helper()

	rows, err := w.orch.Undelivered(t.Context(), chat)
	require.NoError(t, err)

	for _, m := range rows {
		if m.Text == text {
			require.NoError(t, w.orch.MarkDeliveredSeqs(t.Context(), chat, []int64{m.Seq}))

			return
		}
	}

	require.Failf(t, "no such message waits for pi", "%q", text)
}

// quietEnds keeps the quiet row of a turn, a moment after what pi was given.
func (w *world) quietEnds(t *testing.T, chat string) {
	t.Helper()

	w.clock.pass(time.Second)
	_, err := w.orch.AddChatMessages(t.Context(), chat, quietRow)
	require.NoError(t, err)
}

// waits says which of the messages still have the working mark, once the given ones lost theirs.
func (w *world) waits(t *testing.T, done, waiting []string) {
	t.Helper()

	require.Eventually(t, func() bool {
		for _, id := range done {
			if len(w.lark.marked(id)) != 0 {
				return false
			}
		}

		return true
	}, eventual, tick)

	for _, id := range waiting {
		assert.Len(t, w.lark.marked(id), 1, "%s still waits", id)
	}
}

// Scenario (issue #2951): the next turn takes the queued message while the quiet turn before it is being settled.
func TestAQueueThatMovesWhileAQuietTurnSettles(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)

	w.asks.mu.Lock()
	w.asks.givenRead = func() {
		_, err := w.orch.TakeChatQueue(context.Background(), chat)
		require.NoError(t, err)
		w.gives(t, chat, "and then?")
	}
	w.asks.mu.Unlock()

	w.quietEnds(t, chat)
	w.waits(t, []string{"om_1"}, []string{"om_2"})
}

// Scenario (issue #2951): a quiet turn ends once a newer message is queued and before the Channel has noted that
// the chat has it.
func TestAQuietTurnEndsWhileAMessageIsBeingWritten(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)

	release := w.asks.hold(&w.asks.wrote)
	t.Cleanup(release)

	w.lark.say(direct("om_3", ownerDM, ownerID, "also?"))
	require.Eventually(t, func() bool {
		queue, err := w.orch.ChatQueue(t.Context(), chat)
		require.NoError(t, err)

		return len(queue) == 2
	}, eventual, tick)

	w.quietEnds(t, chat)
	w.waits(t, []string{"om_1"}, []string{"om_2"})
	release()
	require.Eventually(t, func() bool { return len(w.lark.marked("om_3")) == 1 }, eventual, tick)
}

// Scenario (issue #2951): the owner sends the newer of two queued messages now: the quiet turn held it, and the
// older one still waits.
func TestAQuietTurnThatHeldAMessageSentNow(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)

	w.lark.say(direct("om_3", ownerDM, ownerID, "this first"))
	require.Eventually(t, func() bool { return len(w.lark.marked("om_3")) == 1 }, eventual, tick)

	queue, err := w.orch.ChatQueue(t.Context(), chat)
	require.NoError(t, err)
	require.Len(t, queue, 2)
	_, err = w.orch.SendQueuedNow(t.Context(), chat, queue[1].ID)
	require.NoError(t, err)
	w.gives(t, chat, "this first")

	w.quietEnds(t, chat)
	w.waits(t, []string{"om_1", "om_3"}, []string{"om_2"})
}

// Scenario (issue #2951): of two messages handled at once, pi is given the one the Channel noted second.
func TestAQuietTurnThatHeldTheLaterOfTwoMessages(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.start()
	w.setUp(channelstore.ChannelOwner)

	w.lark.say(direct("om_1", ownerDM, ownerID, "one"))
	chat := w.chatOf(ownerDM)
	require.Eventually(t, func() bool { return len(w.lark.marked("om_1")) == 1 }, eventual, tick)
	w.lark.say(direct("om_2", ownerDM, ownerID, "two"))
	require.Eventually(t, func() bool { return len(w.lark.marked("om_2")) == 1 }, eventual, tick)
	w.gives(t, chat, "two")

	w.quietEnds(t, chat)
	w.waits(t, []string{"om_2"}, []string{"om_1"})
}

// Scenario (issue #2951): the turn of the queued message starts at once after the turn before it: the fallback for
// a turn that kept no reply does not take the mark off the message now being worked on.
func TestTheNextTurnKeepsItsMarkPastTheFallback(t *testing.T) {
	t.Parallel()

	w, chat := queuedBehind(t)

	w.pi.frame(chat, coordinator.FrameState, map[string]any{"working": false})
	w.pi.frame(chat, coordinator.FrameState, map[string]any{"working": true})
	// The relay's fallback is five seconds (closeAfter).
	time.Sleep(6 * time.Second)
	assert.Len(t, w.lark.marked("om_2"), 1, "the queued message is being worked on")
}
