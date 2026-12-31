package clientapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/pluginstest"
)

// helloPlugin connects the example plugin's own server as mcp:hello (examples/plugins/hello, issue #3081).
func (w *world) helloPlugin() pluginstest.Stack {
	w.t.Helper()

	plugin, err := pluginstest.Start(w.t.Context(), "../../../examples/plugins/hello")
	if errors.Is(err, pluginstest.ErrNotInstalled) && os.Getenv("HYPOMNEMA_NEED_EXAMPLE_PLUGIN") != "required" {
		w.t.Skip(err)
	}

	require.NoError(w.t, err)
	w.t.Cleanup(plugin.Stop)

	stack, err := pluginstest.Wire(w.svc, w.secrets, plugin, time.Minute)
	require.NoError(w.t, err)
	w.t.Cleanup(stack.Integrations.CloseMCP)
	require.NoError(w.t, stack.Connect(w.t.Context(), plugin, "hello"))

	w.srv.WithMCPApps(stack.Agents).WithApprovals(stack.Proxy).WithIntegrations(stack.Integrations)

	return stack
}

// Scenario (#3081): the owner opens the example plugin's page from the menu and presses its button, over the client
// API and against the example's own server. A reload reads the kept page. The button's tool set to ask waits on a card
// of no chat and runs once he approves. Nobody else lists, opens, reads or calls.
func TestTheOwnerOpensTheExamplePluginsPage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)
	w.helloPlugin()

	entry := openapi.MCPAppEntryName{Server: "hello", Tool: "open_hello"}
	named := &openapi.GetMCPAppViewParams{Server: "hello", Tool: "open_hello"}

	entries, err := owner.ListMCPAppEntriesWithResponse(ctx)
	require.NoError(t, err)
	require.NotNil(t, entries.JSON200, string(entries.Body))
	assert.Equal(t, []openapi.MCPAppEntry{{Server: "hello", Tool: "open_hello", Title: "Hello"}}, entries.JSON200.Data)
	assert.Empty(t, entries.JSON200.Unread)

	never, err := owner.GetMCPAppViewWithResponse(ctx, named)
	require.NoError(t, err)
	require.NotNil(t, never.JSON200, string(never.Body))
	assert.Nil(t, never.JSON200.View)

	opened, err := owner.OpenMCPAppViewWithResponse(ctx, entry)
	require.NoError(t, err)
	require.NotNil(t, opened.JSON200, string(opened.Body))
	require.NotNil(t, opened.JSON200.View, string(opened.Body))

	view := *opened.JSON200.View
	said, _ := view.ToolResult["structuredContent"].(map[string]any)
	assert.Equal(t, "Hello from the plugin's server.", said["message"])

	kept, err := owner.GetMCPAppViewWithResponse(ctx, named)
	require.NoError(t, err)
	require.NotNil(t, kept.JSON200.View)
	assert.Equal(t, view.Id, kept.JSON200.View.Id)
	assert.Equal(t, view.ToolResult, kept.JSON200.View.ToolResult, "the same answer, with the same time: no new call")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+view.FrameUrl, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { _ = resp.Body.Close() }()

	page, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(page), "<h1>Hello plugin</h1>")
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "sandbox allow-scripts allow-forms; default-src 'none'")

	press := func(c *openapi.ClientWithResponses) *openapi.CallMCPAppViewToolResponse {
		got, err := c.CallMCPAppViewToolWithResponse(ctx, view.Id, openapi.MCPAppToolCall{
			Name: "say_hello", Arguments: &map[string]any{"name": "Ada"},
		})
		assert.NoError(t, err)

		return got
	}
	greeting := func(r *openapi.CallMCPAppViewToolResponse) any {
		require.NotNil(t, r.JSON200, string(r.Body))
		require.NotNil(t, r.JSON200.Result, string(r.Body))

		said, ok := (*r.JSON200.Result)["structuredContent"].(map[string]any)
		require.True(t, ok, string(r.Body))

		return said["message"]
	}

	assert.Equal(t, "Hello, Ada!", greeting(press(owner)))

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	coordinator, _ := w.token("another", bearertoken.Coordinator)
	refused := map[string]*openapi.ClientWithResponses{
		"a Bot's pi": w.piToken(testRunCoordinator, chat.ID, chat.Bot), "a coordinator": coordinator, "no one": w.client(""),
	}

	// What a worker, a node and a Routine's script hold: none is a key of the client API.
	for _, kind := range []bearertoken.Kind{bearertoken.Session, bearertoken.Node, bearertoken.Run, bearertoken.Gateway} {
		key, err := bearertoken.Generate(kind)
		require.NoError(t, err)

		refused[string(kind)] = w.client(key)
	}

	for name, c := range refused {
		list, err := c.ListMCPAppEntriesWithResponse(ctx)
		require.NoError(t, err)
		read, err := c.GetMCPAppViewWithResponse(ctx, named)
		require.NoError(t, err)
		open, err := c.OpenMCPAppViewWithResponse(ctx, entry)
		require.NoError(t, err)

		for _, status := range []int{list.StatusCode(), read.StatusCode(), open.StatusCode(), press(c).StatusCode()} {
			assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, status, name)
		}
	}

	require.NoError(t, w.svc.SetActionPolicy(ctx, integration.MCPID, "hello", "say_hello", orchestration.PolicyAsk))

	pressed := make(chan *openapi.CallMCPAppViewToolResponse, 1)
	go func() { pressed <- press(owner) }()

	var card openapi.Approval

	require.Eventually(t, func() bool {
		pending := openapi.ApprovalStatusPending

		list, err := owner.ListApprovalsWithResponse(ctx, &openapi.ListApprovalsParams{Status: &pending})
		if err != nil || list.JSON200 == nil || len(list.JSON200.Data) != 1 {
			return false
		}

		card = list.JSON200.Data[0]

		return true
	}, 10*time.Second, 10*time.Millisecond)

	assert.Equal(t, "owner", card.AskedBy)
	assert.Nil(t, card.ChatId)

	decided, err := owner.DecideApprovalWithResponse(ctx, card.Id, openapi.ApprovalDecision{Decision: openapi.Approve})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, decided.StatusCode(), string(decided.Body))
	assert.Equal(t, "Hello, Ada!", greeting(<-pressed))

	missing, err := owner.CallMCPAppViewToolWithResponse(ctx, view.Id, openapi.MCPAppToolCall{Name: "open_nothing"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}
