package agentapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

const madeUpTool = "made_up_tool"

// The modules of this package's control plane are one that is no feature, so that no test here names one.
func init() {
	agenttool.UseModules(agenttool.ToolFamily{
		Name: "made_up", Description: "A made-up module's tool", Pattern: "made_up_*", Tools: []string{madeUpTool},
		InOffer: true, WhenToUse: "Try the made-up module with made_up_tool.",
	})
}

// madeUp is the made-up module's tool, which answers what it was asked and by whom.
func madeUp(offered *atomic.Bool) agentapi.ModuleTool {
	return agentapi.ModuleTool{
		Name: madeUpTool,
		Definition: func(context.Context) (agenttool.BrowserTool, bool) {
			return agenttool.BrowserTool{Name: madeUpTool, Description: "A made-up tool.",
				InputSchema: json.RawMessage(`{"type":"object"}`)}, offered == nil || offered.Load()
		},
		Call: func(_ context.Context, call agentapi.ModuleCall) (string, bool, error) {
			switch string(call.Arguments) {
			case `{"fail":"agent"}`:
				return "give it a topic", true, nil
			case `{"fail":"server"}`:
				return "", false, errors.New("the store is gone")
			}

			return call.Who.ChatID + call.Who.DispatchID + " " + string(call.Arguments), false, nil
		},
	}
}

// Scenario (issue #3062): a module's tool is every worker runtime's and a Bot's pi's, not a coordinator's or a
// Routine script's; it is called as who asked, its own error is a tool result, and the control plane's failure is not
// told. A Bot it is switched off for is neither offered it nor may call it.
func TestAModulesToolIsOfferedAndCalledPerCaller(t *testing.T) {
	t.Parallel()

	runtimes := map[string]string{"d_claude": "claude", "d_codex": "codex", "d_omp": "omp", "d_oc": "opencode"}
	w, _, _ := gatewayWorld(t, false, runtimes)
	w.api.WithModuleTools(madeUp(nil))
	ctx := t.Context()

	for dispatch := range runtimes {
		key, err := w.svc.AddAgentSession(ctx, dispatch, nil)
		require.NoError(t, err)
		assert.Contains(t, w.allNames(key), madeUpTool, dispatch)

		_, text, isError := w.use(key, madeUpTool, `{"a":1}`)
		assert.False(t, isError)
		assert.Equal(t, dispatch+` {"a":1}`, text)
	}

	_, coordinator, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	assert.NotContains(t, w.allNames(coordinator), madeUpTool)
	assertNotCalled(t, w, coordinator)
	assert.Contains(t, w.allNames(pi), madeUpTool)

	_, text, isError := w.use(pi, madeUpTool, `{"fail":"agent"}`)
	assert.True(t, isError)
	assert.Equal(t, "give it a topic", text)

	status, body := w.call(http.MethodPost, agenttool.PathToolsCall, pi,
		agenttool.BrowserCall{Tool: madeUpTool, Arguments: json.RawMessage(`{"fail":"server"}`)})
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.NotContains(t, string(body), "the store is gone")

	bot, err := w.svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	bot.ToolsOff = []string{"made_up"}
	_, err = w.svc.PutBot(ctx, bot)
	require.NoError(t, err)

	assert.NotContains(t, w.allNames(pi), madeUpTool)
	assertNotCalled(t, w, pi)
}

// Scenario (issue #3062): what is registered decides. A tool its module does not offer now, and one whose module is
// not compiled in though a Bot's stored list still allows it by name, are neither offered nor called.
func TestAToolThatIsNotRegisteredIsNeitherOfferedNorCalled(t *testing.T) {
	t.Parallel()

	var offered atomic.Bool

	with, _, _ := gatewayWorld(t, false, nil)
	with.api.WithModuleTools(madeUp(&offered))
	without, _, _ := gatewayWorld(t, false, nil)

	for name, w := range map[string]*world{"not offered now": with, "not compiled in": without} {
		ctx := t.Context()
		bot, err := w.svc.GetBot(ctx, orchestration.DefaultBotID)
		require.NoError(t, err, name)
		bot.Tools = []string{madeUpTool}
		_, err = w.svc.PutBot(ctx, bot)
		require.NoError(t, err, name)

		_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
		require.NoError(t, err, name)
		chat, err := w.svc.CreateChat(ctx, "", "")
		require.NoError(t, err, name)
		pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
		require.NoError(t, err, name)

		assert.NotContains(t, w.allNames(pi), madeUpTool, name)
		assert.NotEmpty(t, w.allNames(pi), name)
		assertNotCalled(t, w, pi)
	}
}

func assertNotCalled(t *testing.T, w *world, key string) {
	t.Helper()

	status, body := w.call(http.MethodPost, agenttool.PathToolsCall, key,
		agenttool.BrowserCall{Tool: madeUpTool, Arguments: json.RawMessage(`{"a":1}`)})
	assert.NotContains(t, string(body), `{\"a\":1}`, "it was not called: %d", status)
}
