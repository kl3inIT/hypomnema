package clientapi

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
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

// Scenario (issue #2399): an open chat stream skips ListChatBotAskLines when the chat has no ask, both from the
// start (0 queries across passes) and when resumed (at most 1 query on connect, then 0 across passes). An ask
// created while the stream is open still appears live and updates when it settles.
func TestAChatsStreamSkipsAskQueryWhenChatHasNoAskAndShowsLiveAsk(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := sqlitetest.Migrated(t, orchestration.Migrate)

	var askQueries atomic.Int64

	db, err := sqlitetest.OpenObserved(ctx, sqlite.Config{Path: path}, func(query string) {
		if sqlitetest.IsQuery(query, "ListChatBotAskLines") {
			askQueries.Add(1)
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	_, secret, err := svc.AddToken(ctx, "stream", bearertoken.Owner)
	require.NoError(t, err)

	stop := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
	})

	srv := New(svc, slog.New(slog.DiscardHandler), stop)
	srv.heartbeat = 50 * time.Millisecond

	mux := http.NewServeMux()
	require.NoError(t, srv.Register(mux))

	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)

	asker, err := svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)
	asked, err := svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)

	openStream := func(chatID string, lastID int64) <-chan openapi.ChatMessage {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+BasePath+"/chats/"+chatID+"/stream", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+secret)

		if lastID > 0 {
			req.Header.Set("Last-Event-ID", strconv.FormatInt(lastID, 10))
		}

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })

		out := make(chan openapi.ChatMessage, 32)

		go func() {
			defer close(out)

			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				data, ok := strings.CutPrefix(sc.Text(), "data: ")
				if !ok {
					continue
				}

				var m openapi.ChatMessage
				if json.Unmarshal([]byte(data), &m) == nil && m.Seq > 0 {
					out <- m
				}
			}
		}()

		return out
	}

	waitText := func(ch <-chan openapi.ChatMessage, want string) {
		t.Helper()

		deadline := time.After(5 * time.Second)
		for {
			select {
			case m, ok := <-ch:
				require.True(t, ok, "stream ended before %q", want)

				if m.Text == want {
					return
				}
			case <-deadline:
				t.Fatalf("did not receive message %q in time", want)
			}
		}
	}

	waitAskState := func(ch <-chan openapi.ChatMessage, want openapi.ChatBotAskState) {
		t.Helper()

		deadline := time.After(5 * time.Second)
		for {
			select {
			case m, ok := <-ch:
				require.True(t, ok, "stream ended before ask state %q", want)

				if m.BotAsk != nil && m.BotAsk.State == want {
					return
				}
			case <-deadline:
				t.Fatalf("did not receive ask state %q in time", want)
			}
		}
	}

	// Part 1: fresh stream (after == 0) on a chat with no ask runs 0 ask queries across passes.
	chat1, err := svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)
	_, _, err = svc.SendOwnerMessage(ctx, chat1.ID,
		orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: "hello 1"}, false)
	require.NoError(t, err)

	askQueries.Store(0)
	stream1 := openStream(chat1.ID, 0)
	waitText(stream1, "hello 1")

	for _, text := range []string{"hello 2", "hello 3", "hello 4"} {
		_, _, err = svc.SendOwnerMessage(ctx, chat1.ID,
			orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: text}, false)
		require.NoError(t, err)
		waitText(stream1, text)
	}

	assert.Zero(t, askQueries.Load(), "fresh stream on a chat with no ask should not query bot_asks")

	// Creating an ask while the stream is open still delivers it live and updates when it settles.
	ask, _, err := svc.AskBot(ctx, chat1.ID, asked.ID, "What is the total?")
	require.NoError(t, err)
	waitAskState(stream1, openapi.ChatBotAskState("pending"))

	_, settled, err := svc.SettleBotAsk(ctx, ask.ID, orchestration.AskAnswered, "99")
	require.NoError(t, err)
	require.True(t, settled)
	waitAskState(stream1, openapi.ChatBotAskState("answered"))

	// Part 2: resumed stream (after > 0) on a chat with no ask checks once on connect, then skips subsequent passes.
	chat2, err := svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)
	first, _, err := svc.SendOwnerMessage(ctx, chat2.ID,
		orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: "m1"}, false)
	require.NoError(t, err)
	require.NotNil(t, first)

	// Wait until stream1 is no longer active before counting stream2's queries.
	close(stop)

	stop2 := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-stop2:
		default:
			close(stop2)
		}
	})

	srv2 := New(svc, slog.New(slog.DiscardHandler), stop2)
	srv2.heartbeat = 50 * time.Millisecond

	mux2 := http.NewServeMux()
	require.NoError(t, srv2.Register(mux2))

	hs2 := httptest.NewServer(mux2)
	t.Cleanup(hs2.Close)

	askQueries.Store(0)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hs2.URL+BasePath+"/chats/"+chat2.ID+"/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(first.Seq, 10))

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	stream2 := make(chan openapi.ChatMessage, 32)

	go func() {
		defer close(stream2)

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}

			var m openapi.ChatMessage
			if json.Unmarshal([]byte(data), &m) == nil && m.Seq > 0 {
				stream2 <- m
			}
		}
	}()

	for _, text := range []string{"m2", "m3", "m4"} {
		_, _, err = svc.SendOwnerMessage(ctx, chat2.ID,
			orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: text}, false)
		require.NoError(t, err)
		waitText(stream2, text)
	}

	assert.Equal(t, int64(1), askQueries.Load(), "resumed stream on a chat with no ask should check bot_asks only once")
	close(stop2)
}
