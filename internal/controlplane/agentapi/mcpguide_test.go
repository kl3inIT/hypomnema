package agentapi_test

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// libraryLine is the Context7 line of the "Tools" block (issue #1772, decision 14).
const libraryLine = "- Context7: For a library's API, configuration or version, resolve the id first " +
	"(resolve-library-id), then query with the whole question (query-docs)."

// libraryWorld is an MCP world whose server also has the two tools Context7 has, under the label context7.
func libraryWorld(t *testing.T) *mcpWorld {
	t.Helper()

	mw := newMCPWorld(t, func(mw *mcpWorld) {
		for _, name := range []string{"resolve-library-id", "query-docs"} {
			mw.mcp.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{}, nil
				})
		}
	})

	return mw
}

// Scenario (#1772, decision 14): the Context7 line reaches a Bot and a worker that have the server's two tools, and
// no agent that lacks them: the Connection is not offered to it, it is off for chats, or the owner left a tool out.
func TestTheContext7LineIsToldOnlyToAnAgentWithItsTools(t *testing.T) {
	t.Parallel()

	mw := libraryWorld(t)
	ctx := t.Context()

	connect := func(label string, chats bool, exclude ...string) {
		t.Helper()

		_, err := mw.integrations.ConnectMCP(ctx, integration.MCPID, label, integration.MCPServer{
			URL: mw.url, Chats: &chats, ToolsExclude: &exclude,
		})
		require.NoError(t, err)
	}

	connect("context7", true)
	connect("nochats", false)

	given, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Given", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:context7"}},
	})
	require.NoError(t, err)
	assert.Contains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, given)), "\n"+libraryLine+"\n")

	worker := mw.workerOf("node-a", "", "mcp:context7")
	session, err := mw.svc.AgentSessionOf(ctx, worker)
	require.NoError(t, err)
	assert.Contains(t, agenttool.ToolGuide(mw.api.WorkerTools(ctx, session.DispatchID, worker)), "\n"+libraryLine+"\n")

	other, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Other", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	require.NoError(t, err)
	assert.NotContains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, other)), "Context7",
		"a Bot not given the Connection is not told of it")

	bare := mw.workerOf("node-b", "")
	bareSession, err := mw.svc.AgentSessionOf(ctx, bare)
	require.NoError(t, err)
	assert.NotContains(t, agenttool.ToolGuide(mw.api.WorkerTools(ctx, bareSession.DispatchID, bare)), "Context7",
		"a worker whose Run was not given the Connection")

	quiet, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Quiet", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:nochats"}},
	})
	require.NoError(t, err)
	assert.NotContains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, quiet)), "Context7",
		"another label is no Context7, whatever tools it has")

	connect("context7", false)
	assert.NotContains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, given)), "Context7", "off for chats")

	connect("context7", true, "query-docs")
	assert.NotContains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, given)), "Context7", "a tool the owner left out")
}
