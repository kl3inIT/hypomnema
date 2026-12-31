package agentapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// withEntry is withApps with a tool whose page the menu offers (board, for the app only, which an opening does not
// mind) and one that says it failed (broken).
func withEntry(mw *mcpWorld) {
	withApps(mw)
	mw.entry("board", "Board", "ui://docs/chart", nil)
	mw.entry("broken", "Broken", "ui://docs/chart", func() *mcp.CallToolResult {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "no data today"}}}
	})
}

func (mw *mcpWorld) entry(name, title, uri string, answer func() *mcp.CallToolResult) {
	mw.mcp.AddTool(&mcp.Tool{Name: name, Title: title, InputSchema: map[string]any{"type": "object"}, Meta: mcp.Meta{
		"ui": map[string]any{
			"resourceUri": uri, "visibility": []any{"app"}, "entrypoints": []any{map[string]any{"type": "global"}},
		},
		"openai/ui": map[string]any{"entrypoints": []any{map[string]any{"type": "global"}}},
	}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mw.ran(name + string(req.Params.Arguments))

		if answer != nil {
			return answer(), nil
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name + " done"}}}, nil
	})
}

func (mw *mcpWorld) openBoard() orchestration.MCPAppView {
	mw.t.Helper()
	mw.set("board", orchestration.PolicyAllow)

	view, refusal, err := mw.api.OpenMCPApp(mw.t.Context(), "docs", "board")
	require.NoError(mw.t, err)
	require.Nil(mw.t, refusal)

	return view
}

// Scenario (#3081): the menu offers the entry once, with its server; listing and a reload call nothing. Opening calls
// the tool with {} and keeps the page and the result, the credential hidden; no chat, Bot or message is made.
func TestTheOwnerOpensAnEntryAndAReloadCallsNothing(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withEntry)

	entries, unread, err := mw.api.MCPAppEntries(t.Context())
	require.NoError(t, err)
	assert.Empty(t, unread)
	assert.Equal(t, []agentapi.MCPAppEntry{
		{Label: "docs", Tool: "board", Title: "Board"}, {Label: "docs", Tool: "broken", Title: "Broken"},
	}, entries)

	_, ok, err := mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	assert.False(t, ok, "never opened")
	assert.Empty(t, mw.ranTools())

	before, err := mw.svc.ListChats(t.Context(), "", 0, 0)
	require.NoError(t, err)

	view := mw.openBoard()
	assert.Equal(t, "Board", view.Title)
	assert.Equal(t, "ui://docs/chart", view.ResourceURI)
	assert.Equal(t, "board done", resultText(t, view.ToolResult))
	assert.NotContains(t, view.HTML, docsKeyValue)

	kept, ok, err := mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, view, kept)
	assert.Equal(t, []string{"board{}"}, mw.ranTools(), "one call, with {}")

	after, err := mw.svc.ListChats(t.Context(), "", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	// The entry is no longer offered: what it was opened with is shown no more, and it opens no more.
	_, err = mw.integrations.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
		URL: mw.url, ToolsExclude: &[]string{"board"},
	})
	require.NoError(t, err)

	_, ok, err = mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	assert.False(t, ok)

	_, _, err = mw.api.OpenMCPApp(t.Context(), "docs", "board")
	require.ErrorIs(t, err, agentapi.ErrNoEntry)
}

// Scenario (#3081): a server whose tools declare no entrypoint adds nothing.
func TestAServerWithoutEntrypointsAddsNothing(t *testing.T) {
	t.Parallel()

	entries, unread, err := newMCPWorld(t, withApps).api.MCPAppEntries(t.Context())
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.Empty(t, unread)
}

// Scenario (#3081): the page calls, as the owner, only what its own server lets a page call: not a tool for the model
// only, one the owner excluded, one of another server or one there is not; never refuses, allow runs.
func TestAnOpenedPageCallsOnlyItsServersAppTools(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withEntry)
	mw.connect("other")
	view := mw.openBoard()

	for _, tool := range []string{"refresh", "search", "lookup"} {
		mw.set(tool, orchestration.PolicyAllow)
	}

	result, refusal, err := mw.api.CallMCPAppView(t.Context(), view, "refresh", json.RawMessage(`{"days":7}`))
	require.NoError(t, err)
	require.Nil(t, refusal)
	assert.Equal(t, "refresh done", resultText(t, result))

	mw.set("refresh", orchestration.PolicyNever)

	_, refusal, err = mw.api.CallMCPAppView(t.Context(), view, "refresh", nil)
	require.NoError(t, err)
	assert.Equal(t, &agentapi.MCPAppRefusal{Message: "You set refresh to Never for mcp:docs. It has not run."}, refusal)

	mw.set("refresh", orchestration.PolicyAllow)

	_, err = mw.integrations.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
		URL: mw.url, ToolsExclude: &[]string{"refresh"},
	})
	require.NoError(t, err)

	for _, name := range []string{"refresh", "search", "other__lookup", "docs__lookup", "missing"} {
		_, _, err := mw.api.CallMCPAppView(t.Context(), view, name, nil)
		require.ErrorIs(t, err, agentapi.ErrNoAppTool, name)
	}

	assert.Equal(t, []string{"board{}", "refresh"}, mw.ranTools())
}

// Scenario (#3081): what cannot be opened is said, and nothing is kept: a tool that declares no entrypoint, a server
// that is not connected, never, the tool's own error and a page that is not there. An entry set to never leaves the
// menu, and what it was opened with is shown no more.
func TestAnOpeningThatFailsSaysWhyAndKeepsNothing(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, func(mw *mcpWorld) {
		withEntry(mw)
		mw.entry("pageless", "Pageless", "ui://docs/gone", nil)
	})

	for label, tool := range map[string]string{"docs": "chart", "nowhere": "board"} {
		_, _, err := mw.api.OpenMCPApp(t.Context(), label, tool)
		require.ErrorIs(t, err, orchestration.ErrNotFound, label+" "+tool)
	}

	failed := func(tool string) string {
		t.Helper()

		_, refusal, err := mw.api.OpenMCPApp(t.Context(), "docs", tool)
		require.NoError(t, err)
		require.NotNil(t, refusal)
		assert.False(t, refusal.Waiting)

		_, kept, err := mw.svc.MCPAppViewOf(t.Context(), "docs", tool)
		require.NoError(t, err)
		assert.False(t, kept)

		return refusal.Message
	}

	mw.set("broken", orchestration.PolicyAllow)
	mw.set("pageless", orchestration.PolicyAllow)
	assert.Equal(t, "broken on mcp:docs failed: no data today", failed("broken"))
	assert.Contains(t, failed("pageless"), mcpclient.ErrAppMissing.Error())

	mw.set("broken", orchestration.PolicyNever)
	assert.Equal(t, "You set broken to Never for mcp:docs. It has not run.", failed("broken"))

	mw.openBoard()
	mw.set("board", orchestration.PolicyNever)

	_, ok, err := mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	assert.False(t, ok)

	entries, _, err := mw.api.MCPAppEntries(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []agentapi.MCPAppEntry{{Label: "docs", Tool: "pageless", Title: "Pageless"}}, entries)
}

// Scenario (#3081): the owner's own call asks on a card of no chat. It waits; on yes it runs once with what the card
// showed; the same call again asks again; on no it does not run.
func TestAPagesHeldCallWaitsForTheOwnersCardAndRunsOnce(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withEntry)
	view := mw.openBoard()

	type called struct {
		result  json.RawMessage
		refusal *agentapi.MCPAppRefusal
		err     error
	}

	for i, approve := range []bool{true, false} {
		done := make(chan called, 1)

		go func() {
			result, refusal, err := mw.api.CallMCPAppView(context.WithoutCancel(t.Context()), view, "refresh",
				json.RawMessage(`{"days":7}`))
			done <- called{result, refusal, err}
		}()

		asked := mw.pending()
		assert.True(t, asked.OwnersOwn())
		assert.Equal(t, "owner", asked.AskedBy)
		assert.Contains(t, asked.Payload, orchestration.Field{Label: "Arguments", Value: `{"days":7}`})
		assert.Len(t, mw.ranTools(), 1+i, "nothing runs before the answer")

		_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeSession)
		require.ErrorIs(t, err, orchestration.ErrInvalid, "there is no chat to approve for")

		_, err = mw.proxy.Decide(t.Context(), asked.ID, approve, orchestration.ScopeOnce)
		require.NoError(t, err)

		got := <-done
		require.NoError(t, got.err)

		if approve {
			require.Nil(t, got.refusal)
			assert.Equal(t, "refresh done", resultText(t, got.result))
		} else {
			assert.Equal(t, &agentapi.MCPAppRefusal{Message: "You declined refresh. It has not run."}, got.refusal)
		}
	}

	assert.Equal(t, []string{"board{}", "refresh"}, mw.ranTools())
}

// Scenario (#3081): nobody answers in time, or the page is closed: the card stays, one for the same call however often
// it is asked. Approved later, the call runs when it is made again, once, and only as approved: not with other
// arguments, and not on a server the label was moved to.
func TestACardAnsweredLateLetsTheSameCallRunOnce(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withEntry, func(mw *mcpWorld) { mw.hold = 50 * time.Millisecond })

	open := func() *agentapi.MCPAppRefusal {
		t.Helper()

		_, refusal, err := mw.api.OpenMCPApp(t.Context(), "docs", "board")
		require.NoError(t, err)

		return refusal
	}

	for range 2 {
		refusal := open()
		require.NotNil(t, refusal)
		assert.True(t, refusal.Waiting)
	}

	closed, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := mw.api.OpenMCPApp(closed, "docs", "board")
	require.Error(t, err)

	_, err = mw.proxy.Decide(t.Context(), mw.pending().ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)
	assert.Empty(t, mw.ranTools(), "an answer opens nothing by itself")

	require.Nil(t, open(), "the owner opens it again")
	require.NotNil(t, open(), "it asks again")
	assert.Equal(t, []string{"board{}"}, mw.ranTools())

	view, ok, err := mw.svc.MCPAppViewOf(t.Context(), "docs", "board")
	require.NoError(t, err)
	require.True(t, ok)

	_, err = mw.proxy.Decide(t.Context(), mw.pending().ID, false, orchestration.ScopeOnce)
	require.NoError(t, err)

	call := func(v orchestration.MCPAppView, arguments string) (*agentapi.MCPAppRefusal, error) {
		_, refusal, err := mw.api.CallMCPAppView(t.Context(), v, "refresh", json.RawMessage(arguments))

		return refusal, err
	}

	refusal, err := call(view, `{"days":7}`)
	require.NoError(t, err)
	require.True(t, refusal.Waiting)

	_, err = mw.proxy.Decide(t.Context(), mw.pending().ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	refusal, err = call(view, `{"days":30}`)
	require.NoError(t, err)
	assert.True(t, refusal.Waiting, "other arguments are another call")

	// The same server at another address: the page is of the old one, and so is the approval.
	_, err = mw.integrations.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
		URL: mw.url + "/moved", Headers: map[string]string{"Authorization": docsKey},
	})
	require.NoError(t, err)

	_, err = call(view, `{"days":7}`)
	require.ErrorIs(t, err, agentapi.ErrNoAppTool)

	_, ok, err = mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	assert.False(t, ok)

	moved := view
	moved.Address = mw.url + "/moved"
	refusal, err = call(moved, `{"days":7}`)
	require.NoError(t, err)
	assert.True(t, refusal.Waiting)

	assert.Equal(t, []string{"board{}"}, mw.ranTools())
}

// Scenario (#3081): a server that is off says so in the list and on an opening, and hides neither the other servers'
// entries nor the page it was last opened with.
func TestAServerThatIsOffIsSaidToBe(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withEntry)
	view := mw.openBoard()

	mw.integrations.CloseMCP()
	mw.remote.Close()

	entries, unread, err := mw.api.MCPAppEntries(t.Context())
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.Equal(t, []string{"docs"}, slices.Collect(maps.Keys(unread)))

	_, refusal, err := mw.api.OpenMCPApp(t.Context(), "docs", "board")
	require.NoError(t, err)
	require.NotNil(t, refusal)
	assert.Contains(t, refusal.Message, "mcp:docs could not be reached")

	_, refusal, err = mw.api.CallMCPAppView(t.Context(), view, "refresh", nil)
	require.NoError(t, err)
	require.NotNil(t, refusal)

	_, ok, err := mw.api.KeptMCPAppView(t.Context(), "docs", "board")
	require.NoError(t, err)
	assert.True(t, ok)
}

// oneSlowServer lists the entry of mcp:docs at once and never answers for another server.
type oneSlowServer struct{ agentapi.RemoteMCP }

func (oneSlowServer) MCPTools(ctx context.Context, label string) ([]integration.MCPTool, error) {
	if label != "docs" {
		<-ctx.Done()

		return nil, ctx.Err()
	}

	return []integration.MCPTool{{Tool: "board", Entry: "Board"}, {Tool: "hidden", Entry: "Hidden"}}, nil
}

// Scenario (#3081): a server that does not answer in time is said to be unread, and takes no other server's entries
// away; what the owner set to never stays out.
func TestASlowServerTakesNoOtherServersEntriesAway(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	mw.connect("slow")
	mw.set("hidden", orchestration.PolicyNever)
	mw.api.WithRemoteMCP(oneSlowServer{})

	synctest.Test(t, func(t *testing.T) {
		entries, unread, err := mw.api.MCPAppEntries(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []agentapi.MCPAppEntry{{Label: "docs", Tool: "board", Title: "Board"}}, entries)
		assert.Equal(t, map[string]string{"slow": context.DeadlineExceeded.Error()}, unread)
	})
}
