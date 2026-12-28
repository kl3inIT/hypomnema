package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestOwnerCanSetMCPCapabilityPolicy(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("owner", bearertoken.Owner)
	coordinator, _ := w.token("coordinator", bearertoken.Coordinator)

	const native = "docs.Lookup-v1"
	const capability = "read_resource#capability"
	const label = "docs"

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "test"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{}},
	})
	server.AddTool(&mcp.Tool{Name: native, InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	remote := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(remote.Close)

	base, ok := remote.Client().Transport.(*http.Transport)
	require.True(t, ok)
	client := mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))
	integrations := integration.New(w.svc, w.secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(client)
	t.Cleanup(integrations.CloseMCP)
	w.srv.WithIntegrations(integrations)

	_, err := integrations.ConnectMCP(ctx, integration.MCPID, label, integration.MCPServer{URL: remote.URL})
	require.NoError(t, err)

	listed := func() []openapi.ConnectionAction {
		t.Helper()
		res, err := owner.ListConnectionActionsWithResponse(ctx, integration.MCPID, label)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode(), string(res.Body))

		return res.JSON200.Data
	}
	policyOf := func(actions []openapi.ConnectionAction, id string) openapi.ActionPolicy {
		t.Helper()
		i := slices.IndexFunc(actions, func(a openapi.ConnectionAction) bool { return a.Id == id })
		require.NotEqual(t, -1, i, "the server listed no action %q", id)

		return actions[i].Policy
	}

	assert.Equal(t, openapi.Ask, policyOf(listed(), capability))

	allowed, err := owner.SetConnectionActionWithResponse(ctx, integration.MCPID, label, native,
		openapi.ActionPolicyChange{Policy: openapi.Allow})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, allowed.StatusCode(), string(allowed.Body))

	denied, err := owner.SetConnectionActionWithResponse(ctx, integration.MCPID, label, capability,
		openapi.ActionPolicyChange{Policy: openapi.Never})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, denied.StatusCode(), string(denied.Body))
	assert.Equal(t, capability, denied.JSON200.Id)
	assert.Equal(t, openapi.Never, denied.JSON200.Policy)

	forbidden, err := coordinator.SetConnectionActionWithResponse(ctx, integration.MCPID, label, capability,
		openapi.ActionPolicyChange{Policy: openapi.Allow})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, forbidden.StatusCode(), string(forbidden.Body))

	got := listed()
	assert.Equal(t, openapi.Never, policyOf(got, capability))
	assert.Equal(t, openapi.Allow, policyOf(got, native))

	// A server's request for input always asks. It is outside the owner's tool policy editor.
	input, err := owner.SetConnectionActionWithResponse(ctx, integration.MCPID, label, native+"#input",
		openapi.ActionPolicyChange{Policy: openapi.Allow})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, input.StatusCode(), string(input.Body))
}

// Scenario (#3038): a tool the server marks read-only is listed as a read that runs; any other asks. The owner's
// answer for a tool is kept even when it equals the default, so a later change of the mark never overrides it.
func TestAnMCPToolsMarkSetsItsDefaultAndTheOwnersAnswerStays(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("owner", bearertoken.Owner)

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "test"}, nil)
	add := func(name string, readOnly bool) {
		server.AddTool(&mcp.Tool{Name: name, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly},
			InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	add("pinned-read", true)
	add("free-read", true)
	add("pinned-write", false)

	remote := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(remote.Close)

	base, ok := remote.Client().Transport.(*http.Transport)
	require.True(t, ok)
	integrations := integration.New(w.svc, w.secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	t.Cleanup(integrations.CloseMCP)
	w.srv.WithIntegrations(integrations)

	_, err := integrations.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{URL: remote.URL})
	require.NoError(t, err)

	listed := func() map[string]string {
		t.Helper()
		res, err := owner.ListConnectionActionsWithResponse(ctx, integration.MCPID, "docs")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode(), string(res.Body))

		out := map[string]string{}
		for _, a := range res.JSON200.Data {
			out[a.Id] = fmt.Sprintf("%s %s default %s", a.Kind, a.Policy, a.Default)
		}

		return out
	}

	assert.Equal(t, map[string]string{
		"pinned-read":  "reads allow default allow",
		"free-read":    "reads allow default allow",
		"pinned-write": "needs_care ask default ask",
	}, listed())

	for tool, policy := range map[string]openapi.ActionPolicy{"pinned-read": openapi.Allow, "pinned-write": openapi.Ask} {
		res, err := owner.SetConnectionActionWithResponse(ctx, integration.MCPID, "docs", tool,
			openapi.ActionPolicyChange{Policy: policy})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode(), string(res.Body))
	}

	add("pinned-read", false)
	add("free-read", false)
	add("pinned-write", true)
	_, err = integrations.Check(ctx, integration.MCPID, "docs")
	require.NoError(t, err)

	// A listing already in flight serves the old list meanwhile.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, map[string]string{
			"pinned-read":  "needs_care allow default ask",
			"free-read":    "needs_care ask default ask",
			"pinned-write": "reads ask default allow",
		}, listed())
	}, 10*time.Second, 10*time.Millisecond)
}
