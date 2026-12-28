package agentapi_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// markedTool is a tool of the server with the annotations given, which counts its runs.
func (mw *mcpWorld) markedTool(name string, marks *mcp.ToolAnnotations) {
	mw.mcp.AddTool(&mcp.Tool{Name: name, Annotations: marks, InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			mw.ran(name)

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name + " done"}}}, nil
		})
}

// withMarks adds a tool its server marks read-only (search) and one it marks as writing (write); lookup has no
// annotations. A card is not waited for, so a call that asks answers at once that it waits.
func withMarks(mw *mcpWorld) {
	mw.hold = 50 * time.Millisecond
	mw.markedTool("search", &mcp.ToolAnnotations{ReadOnlyHint: true})
	mw.markedTool("write", &mcp.ToolAnnotations{ReadOnlyHint: false})
	mw.markedTool("titled", &mcp.ToolAnnotations{Title: "Titled"})
}

// mark changes what the server says of a tool, and has its tools read again as the owner's "Check again" does.
func (mw *mcpWorld) mark(tool string, readOnly bool) {
	mw.t.Helper()
	mw.markedTool(tool, &mcp.ToolAnnotations{ReadOnlyHint: readOnly})

	_, err := mw.integrations.Check(mw.t.Context(), integration.MCPID, "docs")
	require.NoError(mw.t, err)
	// A listing already in flight serves the old list meanwhile.
	require.Eventually(mw.t, func() bool {
		tools, err := mw.integrations.MCPTools(mw.t.Context(), "docs")

		return err == nil && slices.ContainsFunc(tools, func(t integration.MCPTool) bool {
			return t.Tool == tool && t.ReadOnly == readOnly
		})
	}, 10*time.Second, 10*time.Millisecond)
}

// called is the agent's call of a tool: whether it ran, or what the agent was told instead.
func (mw *mcpWorld) called(key, tool string) string {
	mw.t.Helper()

	status, text, isError := mw.use(key, "docs__"+tool, `{}`)
	require.Equal(mw.t, http.StatusOK, status, text)

	if !isError {
		return "ran"
	}

	return text
}

const waits = "Waiting for the owner's approval"

// Scenario (#3038): a tool the server marks read-only runs with no card; one marked false, or not marked, asks. A
// worker's call follows the same rule as a Bot's.
func TestAnMCPToolMarkedReadOnlyRunsWithoutACard(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withMarks)
	pi, _ := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	worker := mw.workerOf("node-a", "", "mcp:docs")

	for _, key := range []string{pi, worker} {
		assert.Equal(t, "ran", mw.called(key, "search"), "marked read-only")

		for _, tool := range []string{"write", "lookup", "titled"} {
			assert.Contains(t, mw.called(key, tool), waits, tool)
		}
	}

	assert.Equal(t, []string{"search", "search"}, mw.ranTools())
}

// Scenario (#3038): the default follows the server's mark: true to false asks again, false to true runs.
func TestAnMCPToolsDefaultFollowsItsMark(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withMarks)
	pi, _ := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})

	require.Equal(t, "ran", mw.called(pi, "search"))

	mw.mark("search", false)
	assert.Contains(t, mw.called(pi, "search"), waits)

	mw.mark("write", true)
	assert.Equal(t, "ran", mw.called(pi, "write"))
	assert.Equal(t, []string{"search", "write"}, mw.ranTools())
}

// Scenario (#3038): the owner's ask, never and allow each win over the default the mark gives.
func TestTheOwnersAnswerWinsOverAnMCPToolsMark(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withMarks)
	pi, _ := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})

	mw.set("search", orchestration.PolicyAsk)
	assert.Contains(t, mw.called(pi, "search"), waits)

	mw.set("search", orchestration.PolicyNever)
	assert.Contains(t, mw.called(pi, "search"), "Refused: the owner set")

	mw.set("write", orchestration.PolicyAllow)
	assert.Equal(t, "ran", mw.called(pi, "write"))
	assert.Equal(t, []string{"write"}, mw.ranTools())
}

// Scenario (#3038): a server's question during a call of a read-only tool still goes on the owner's card.
func TestAReadOnlyMCPToolsQuestionStillAsks(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withMarks, func(mw *mcpWorld) {
		mw.mcp.AddTool(&mcp.Tool{Name: "peek", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
			InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{
					InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{Message: "Look?"}},
					RequestState:  "round-1",
				}, nil
			})
	})
	worker := mw.workerOf("node-a", "", "mcp:docs")

	assert.Contains(t, mw.called(worker, "peek"), waits)
	assert.Equal(t, "peek"+serviceproxy.MCPInputSuffix, mw.pending().Action)
}

// Scenario (#3038): an app's call follows the same rule as the Bot's pi's.
func TestAnAppsCallOfAReadOnlyMCPToolRunsWithoutACard(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps, withMarks)
	app := mw.shownApp(docsBot())

	_, failure, err := mw.api.CallMCPApp(t.Context(), app, "search", nil)
	require.NoError(t, err)
	// withApps' search is the model's only; withMarks replaced it with one the app may call too.
	assert.Empty(t, failure)

	_, failure, err = mw.api.CallMCPApp(t.Context(), app, "write", nil)
	require.NoError(t, err)
	assert.Contains(t, failure, waits)
	assert.Equal(t, []string{"chart", "search"}, mw.ranTools())
}
