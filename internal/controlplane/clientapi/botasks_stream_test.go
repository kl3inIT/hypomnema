package clientapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #2250): the owner has the asking chat and the work chat open while the asked Bot answers. Each
// stream sends again the line that shows the ask, without an id since its seq is behind the cursor, with the state
// it has now, so a row that said "pending" says "answered" without a reload.
func TestAChatsStreamSendsABotAsksLineAgainWhenItSettles(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	asker, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)
	asked, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	ask, _, err := w.svc.AskBot(ctx, chat.ID, asked.ID, "What is the revenue?")
	require.NoError(t, err)

	secret := bearerOf(t, w, "stream")

	// follow reads the chat's stream from its end and returns the frames of messages that carry the ask.
	follow := func(chatID string, cursor int64) <-chan openapi.ChatMessage {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/chats/"+chatID+"/stream", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Last-Event-ID", strconv.FormatInt(cursor, 10))

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })

		out := make(chan openapi.ChatMessage, 10)

		go func() {
			defer close(out)

			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				data, ok := strings.CutPrefix(sc.Text(), "data: ")
				if !ok {
					continue
				}

				var m openapi.ChatMessage
				if json.Unmarshal([]byte(data), &m) == nil && m.BotAsk != nil {
					out <- m
				}
			}
		}()

		return out
	}

	last := func(chatID string) int64 {
		msgs, err := w.svc.ListChatMessages(ctx, chatID, 0, 0)
		require.NoError(t, err)

		return msgs[len(msgs)-1].Seq
	}

	asking := follow(chat.ID, last(chat.ID))
	working := follow(ask.WorkChat, last(ask.WorkChat))

	frame := func(c <-chan openapi.ChatMessage) openapi.ChatMessage {
		t.Helper()

		select {
		case m, ok := <-c:
			require.True(t, ok, "the stream ended")

			return m
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in time")

			return openapi.ChatMessage{}
		}
	}

	state := func(c <-chan openapi.ChatMessage) openapi.ChatBotAskState {
		t.Helper()

		select {
		case m, ok := <-c:
			require.True(t, ok, "the stream ended")

			return m.BotAsk.State
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in time")

			return ""
		}
	}

	assert.Equal(t, openapi.ChatBotAskState("pending"), state(asking), "a resumed stream sends it as it is")
	assert.Equal(t, openapi.ChatBotAskState("pending"), state(working))

	_, settled, err := w.svc.SettleBotAsk(ctx, ask.ID, orchestration.AskAnswered, "42")
	require.NoError(t, err)
	require.True(t, settled)

	assert.Equal(t, openapi.ChatBotAskState("answered"), state(asking), "the asking chat's row")

	// The line sent again is the line a list of the chat gives: the owner is never sent the Bot's prompt.
	resent := frame(working)
	require.NotNil(t, resent.BotAsk)
	assert.Equal(t, openapi.ChatBotAskState("answered"), resent.BotAsk.State)

	display, err := w.svc.ChatToolDisplay(ctx, ask.WorkChat)
	require.NoError(t, err)

	listed, err := w.svc.ListChatMessages(ctx, ask.WorkChat, 0, 0)
	require.NoError(t, err)

	shown, ok := shownChatMessage(display, listed[0])
	require.True(t, ok)

	want, err := json.Marshal(toChatMessage(shown))
	require.NoError(t, err)

	got, err := json.Marshal(resent)
	require.NoError(t, err)

	assert.JSONEq(t, string(want), string(got))
	assert.NotContains(t, string(got), "<bot_question")

	close(w.stop)
}

// Scenario (issue #2250): the work chat is deleted while the asking chat is open. The ask goes with it, and the
// asking chat's row is sent again as failed.
func TestAChatsStreamSendsABotAsksLineAgainWhenItsWorkChatIsDeleted(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	asker, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)
	asked, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	ask, _, err := w.svc.AskBot(ctx, chat.ID, asked.ID, "What is the revenue?")
	require.NoError(t, err)

	msgs, err := w.svc.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/chats/"+chat.ID+"/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bearerOf(t, w, "stream"))
	req.Header.Set("Last-Event-ID", strconv.FormatInt(msgs[len(msgs)-1].Seq, 10))

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	rows := make(chan openapi.ChatBotAsk, 10)

	go func() {
		defer close(rows)

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}

			var m openapi.ChatMessage
			if json.Unmarshal([]byte(data), &m) == nil && m.BotAsk != nil {
				rows <- *m.BotAsk
			}
		}
	}()

	next := func() openapi.ChatBotAsk {
		t.Helper()

		select {
		case a, ok := <-rows:
			require.True(t, ok, "the stream ended")

			return a
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in time")

			return openapi.ChatBotAsk{}
		}
	}

	assert.Equal(t, openapi.ChatBotAskState("pending"), next().State)

	_, err = w.svc.DeleteChat(ctx, ask.WorkChat)
	require.NoError(t, err)

	assert.Equal(t, openapi.ChatBotAskState("failed"), next().State)

	close(w.stop)
}

// Scenario (issue #2250): the work chat of an ask that was answered is deleted while the asking chat is open. The row
// is sent again with no work chat, so its link goes.
func TestAChatsStreamSendsAnAnsweredAsksLineAgainWhenItsWorkChatIsDeleted(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	asker, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)
	asked, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	ask, _, err := w.svc.AskBot(ctx, chat.ID, asked.ID, "What is the revenue?")
	require.NoError(t, err)
	_, _, err = w.svc.SettleBotAsk(ctx, ask.ID, orchestration.AskAnswered, "42")
	require.NoError(t, err)

	msgs, err := w.svc.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/chats/"+chat.ID+"/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bearerOf(t, w, "stream"))
	req.Header.Set("Last-Event-ID", strconv.FormatInt(msgs[len(msgs)-1].Seq, 10))

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	rows := make(chan openapi.ChatBotAsk, 10)

	go func() {
		defer close(rows)

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}

			var m openapi.ChatMessage
			if json.Unmarshal([]byte(data), &m) == nil && m.BotAsk != nil {
				rows <- *m.BotAsk
			}
		}
	}()

	next := func() openapi.ChatBotAsk {
		t.Helper()

		select {
		case a, ok := <-rows:
			require.True(t, ok, "the stream ended")

			return a
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in time")

			return openapi.ChatBotAsk{}
		}
	}

	first := next()
	assert.Equal(t, ask.WorkChat, first.WorkChat)

	_, err = w.svc.DeleteChat(ctx, ask.WorkChat)
	require.NoError(t, err)

	gone := next()
	assert.Equal(t, openapi.ChatBotAskState("answered"), gone.State)
	assert.Empty(t, gone.WorkChat)

	close(w.stop)
}
