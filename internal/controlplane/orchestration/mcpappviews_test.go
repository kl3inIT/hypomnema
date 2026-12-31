package orchestration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (#3081): the page the owner opened is kept with no chat. Opened again it is replaced under the same id;
// from a server moved to another address it gets another; it goes with its Connection, which must be there and where
// it was when the page is kept.
func TestAnOpenedAppIsKeptOncePerEntryAsLongAsItsConnection(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	connect := func(address string) {
		//nolint:gosec // G101: the name of a vault secret, not a credential
		_, err := w.s.SaveServiceConnection(ctx, Connection{
			Integration: MCPIntegration, Label: "hello", Secret: "conn-mcp-hello", Address: address,
		}, nil)
		require.NoError(t, err)
	}
	view := MCPAppView{
		Label: "hello", Address: "https://a.test/mcp", Tool: "open_hello", Title: "Hello",
		ResourceURI: "ui://hello/page.html", HTML: "<p>one</p>", CSP: json.RawMessage(`{}`),
		ToolResult: json.RawMessage(`{"content":[]}`),
	}

	_, err := w.s.KeepMCPAppView(ctx, view)
	require.ErrorIs(t, err, ErrNotFound, "no such Connection")

	connect(view.Address)

	first, err := w.s.KeepMCPAppView(ctx, view)
	require.NoError(t, err)

	view.HTML = "<p>two</p>"
	again, err := w.s.KeepMCPAppView(ctx, view)
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)

	got, ok, err := w.s.MCPAppViewOf(ctx, "hello", "open_hello")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "<p>two</p>", got.HTML)

	connect("https://b.test/mcp")

	_, err = w.s.KeepMCPAppView(ctx, view)
	require.ErrorIs(t, err, ErrConflict, "the server was moved while its page was read")

	view.Address = "https://b.test/mcp"
	moved, err := w.s.KeepMCPAppView(ctx, view)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, moved.ID)

	_, err = w.s.GetMCPAppView(ctx, first.ID)
	require.ErrorIs(t, err, ErrNotFound)

	view.HTML = string(make([]byte, MaxMCPAppBytes))
	_, err = w.s.KeepMCPAppView(ctx, view)
	require.ErrorIs(t, err, ErrInvalid)

	_, err = w.s.RemoveConnection(ctx, MCPIntegration, "hello")
	require.NoError(t, err)

	_, err = w.s.GetMCPAppView(ctx, moved.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

// Scenario (#3081): a database that already has a chat's app is upgraded, and the app reads as before.
func TestTheMCPAppViewsMigrationLeavesTheChatsApps(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_mcp_app_views.sql")
	db, p := databaseAt(t, version-1)

	for _, stmt := range []string{
		`INSERT INTO chats (id, title, bot_id, created_at, updated_at) VALUES ('cht_app', '', 'coordinator', 1, 1)`,
		`INSERT INTO chat_messages (chat_id, role, kind, text, created_at)
			VALUES ('cht_app', 'system', 'mcp_app', 'Weekly downloads', 3)`,
		`INSERT INTO mcp_app_pages (sha256, size, html)
			VALUES ('0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 12, '<p>chart</p>')`,
		`INSERT INTO mcp_apps (id, chat_id, bot_id, message_seq, label, tool, title, resource_uri, page_sha256,
				tool_input, tool_result, created_at)
			SELECT 'app_1', 'cht_app', 'coordinator', seq, 'docs', 'chart', 'Weekly downloads', 'ui://docs/chart',
				'0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '{"days":7}', '{"content":[]}', 3
			FROM chat_messages WHERE chat_id = 'cht_app'`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err)
	}

	read := func() (id, input, html string) {
		require.NoError(t, db.QueryRowContext(ctx, `SELECT a.id, a.tool_input, p.html FROM mcp_apps a
			JOIN mcp_app_pages p ON p.sha256 = a.page_sha256`).Scan(&id, &input, &html))

		return id, input, html
	}

	for _, move := range []func() error{
		func() error { _, err := p.UpTo(ctx, version); return err },
		func() error { _, err := p.DownTo(ctx, version-1); return err },
	} {
		require.NoError(t, move())

		id, input, html := read()
		assert.Equal(t, []string{"app_1", `{"days":7}`, "<p>chart</p>"}, []string{id, input, html})
	}
}

// Scenario (#3081): the owner's own held call has no chat to open, so its notification leads to the Inbox.
func TestTheOwnersOwnApprovalLeadsToTheInbox(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	_, _, err := w.s.AskApproval(t.Context(), NewApproval{
		Integration: MCPIntegration, Label: "hello", Action: "say_hello", ActionName: "say_hello", AskedBy: "owner",
		Title: "say_hello: hello", MatchHash: "digest",
	})
	require.NoError(t, err)

	got := queuedPushes(t, w.s)
	require.Len(t, got, 1)
	assert.True(t, got[0].Waiting)
	assert.Equal(t, "Your own request waits for your approval", got[0].Title)
	assert.Equal(t, "/inbox", got[0].Path)
}
