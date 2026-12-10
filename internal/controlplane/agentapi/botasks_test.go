package agentapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// askWorld is a world with every engine a Bot's pi may have wired, so that the tools a work chat is not given are
// there to be left out.
func askWorld(t *testing.T) *world {
	t.Helper()

	return newWorldWith(t, 0, func(s *agentapi.Server) {
		s.WithAudio(&fakeAudio{}).WithWeb(&fakeWeb{}).WithImages(&fakeImages{}).WithMuse(&fakeMuse{on: true}).
			WithListening(newFakeListening()).WithMeetings(recordedMeetings{}).WithDevice(&sharedPhone{}).
			WithBrowserTakes(&filmingBrowser{}).
			WithRuntimes(func(context.Context, string) (string, error) { return "claude", nil })
	})
}

// piIn is a pi's token for a chat.
func (w *world) piIn(chat, bot string) string {
	w.t.Helper()

	_, _, err := w.svc.AddToken(w.t.Context(), "pi-"+chat, bearertoken.Coordinator)
	require.NoError(w.t, err)

	pi, err := w.svc.AddBotToken(w.t.Context(), "pi-"+chat, chat, bot)
	require.NoError(w.t, err)

	return pi
}

// Scenario (issue #2250): ask_bot is listed to a Bot's pi only when the owner gave it a list with a Bot on it, with the
// Bots by name and department; a call asks, returns at once, and says to end the turn; the same question returns the
// open ask and a different one is refused; a Bot off the list, a Bot that is none and the Bot itself are refused; the
// "bots" switch turns it off.
func TestAskBotIsListedWithAListAndReturnsAtOnce(t *testing.T) {
	t.Parallel()

	w := askWorld(t)
	ctx := t.Context()

	asker, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker"})
	require.NoError(t, err)

	asked, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Finance"})
	require.NoError(t, err)

	hidden, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Secretive"})
	require.NoError(t, err)

	chat, err := w.svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	pi := w.piIn(chat.ID, asker.ID)
	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolAskBot, "no Bot is reached until the owner sets a list")

	_, text, isError := w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asked.ID+`","question":"Revenue?"}`)
	assert.True(t, isError, "a call with no list is refused: %s", text)

	asker.Peers = orchestration.PeerList{Names: []string{asked.ID}}
	_, err = w.svc.PutBot(ctx, asker)
	require.NoError(t, err)

	var tool agenttool.BrowserTool

	for _, listed := range w.tools(pi) {
		if listed.Name == agenttool.ToolAskBot {
			tool = listed
		}
	}

	require.NotEmpty(t, tool.Name, "listed with a Bot on the list")
	assert.Contains(t, tool.Description, asked.ID+" is Finance")
	assert.NotContains(t, tool.Description, "Secretive")
	assert.Contains(t, tool.Description, "only asks")
	assert.Contains(t, tool.Description, "tell the owner")
	assert.Contains(t, string(tool.InputSchema), asked.ID)
	assert.NotContains(t, string(tool.InputSchema), hidden.ID)

	_, text, isError = w.use(pi, agenttool.ToolAskBot, `{"bot":"`+hidden.ID+`","question":"Revenue?"}`)
	assert.True(t, isError, text)
	assert.Contains(t, text, "you may not ask")

	_, text, isError = w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asker.ID+`","question":"Me?"}`)
	assert.True(t, isError, "never itself: %s", text)

	_, text, isError = w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asked.ID+`","question":"Revenue?"}`)
	assert.False(t, isError, text)
	assert.Equal(t,
		"Asked Finance; its answer comes to this chat and wakes you; end your turn; do not call again or poll.", text)

	_, text, isError = w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asked.ID+`","question":"Revenue?"}`)
	assert.False(t, isError, "the same question returns the open ask: %s", text)

	_, text, isError = w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asked.ID+`","question":"Cost?"}`)
	assert.True(t, isError, "a different one is refused while one is open")
	assert.Contains(t, text, "has not answered")

	asks, err := w.svc.PendingBotAsks(ctx)
	require.NoError(t, err)
	require.Len(t, asks, 1)

	// The Bot that answers is not offered the tool, and a call is refused as a read.
	work := w.piIn(asks[0].WorkChat, asked.ID)
	assert.NotContains(t, toolNames(w.tools(work)), agenttool.ToolAskBot)

	_, text, isError = w.use(work, agenttool.ToolAskBot, `{"bot":"`+asker.ID+`","question":"Pass it on"}`)
	assert.True(t, isError)
	assert.Equal(t, agenttool.ConsultRefusal, text, "one hop")

	asker.ToolsOff = []string{"bots"}
	_, err = w.svc.PutBot(ctx, asker)
	require.NoError(t, err)

	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolAskBot, "switched off")

	status, _, _ := w.use(pi, agenttool.ToolAskBot, `{"bot":"`+asked.ID+`","question":"Revenue?"}`)
	assert.Equal(t, http.StatusNotFound, status)
}

// Scenario (issue #2250): the asked Bot's work chat lists exactly the reads, when its tools are listed and when one is
// called: memory with view only, the Inbox's list and get, the meetings', chat_search and the web's two; not a secret, the
// gateway's images, audio, Muse and listening, the Inbox's writes, the browser, the nodes, the phone, a remote
// server's tool or ask_bot. A refused call gets the refusal and runs nothing.
func TestAWorkChatListsAndRunsOnlyTheReads(t *testing.T) {
	t.Parallel()

	w := askWorld(t)
	ctx := t.Context()

	asker, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)

	asked, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "Finance"})
	require.NoError(t, err)

	chat, err := w.svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	ask, _, err := w.svc.AskBot(ctx, chat.ID, asked.ID, "Revenue?")
	require.NoError(t, err)

	pi := w.piIn(ask.WorkChat, asked.ID)

	assert.ElementsMatch(t, []string{
		"memory", "chat_search", "inbox_list", "inbox_get", "meeting_list", "meeting_get", "web_search", "web_fetch",
	}, toolNames(w.tools(pi)), "exactly the reads")

	for _, tool := range w.tools(pi) {
		assert.True(t, agenttool.ConsultAllows(tool.Name), tool.Name)

		if tool.Name == "memory" {
			assert.Contains(t, string(tool.InputSchema), `"enum":["view"]`, "the schema lists view only")
		}
	}

	for _, refused := range []string{
		"secret_list", "secret_read", "show_artifact", "routines", "inbox_add", "inbox_update", "inbox_done",
		"inbox_comment", "inbox_chats", "generate_image", "audio_speak", "muse_ask", "listen_search", "node_exec",
		"agent_browser_open", "browser_video_start", "whatsapp_chats", "zalo_send", "request_connection",
		"ask_bot", "notion__search_pages", "account_read",
	} {
		status, text, isError := w.use(pi, refused, `{}`)
		assert.Equal(t, http.StatusOK, status, refused)
		assert.True(t, isError, "%s: %s", refused, text)
		assert.Equal(t, agenttool.ConsultRefusal, text, refused)
	}

	// The memory is read, never changed.
	_, text, isError := w.use(pi, "memory", `{"command":"view","path":"/memories"}`)
	assert.False(t, isError, text)

	for _, command := range []string{
		`{"command":"create","path":"/memories/x.md","file_text":"x"}`,
		`{"command":"insert","path":"/memories/MEMORY.md","insert_line":0,"insert_text":"x"}`,
		`{"command":"str_replace","path":"/memories/MEMORY.md","old_str":"a","new_str":"b"}`,
		`{"command":"delete","path":"/memories/MEMORY.md"}`,
		`{"command":"rename","old_path":"/memories/a.md","new_path":"/memories/b.md"}`,
	} {
		_, text, isError = w.use(pi, "memory", command)
		assert.True(t, isError, command)
		assert.Equal(t, agenttool.ConsultRefusal, text, command)
	}

	// Reads that are given run.
	_, text, isError = w.use(pi, "inbox_list", `{}`)
	assert.False(t, isError, text)

	_, text, isError = w.use(pi, "chat_search", `{"query":"revenue"}`)
	assert.False(t, isError, text)

	// The asking Bot's own chat keeps its tools.
	own := w.piIn(chat.ID, asker.ID)
	assert.Contains(t, toolNames(w.tools(own)), "inbox_add")
	assert.Contains(t, toolNames(w.tools(own)), "ask_bot")
}
