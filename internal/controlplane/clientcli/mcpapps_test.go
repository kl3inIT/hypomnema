package clientcli

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// menuApps offers one page, which it opens.
type menuApps struct {
	clientapi.MCPApps

	opened bool
}

func (m *menuApps) MCPAppEntries(context.Context) ([]agentapi.MCPAppEntry, map[string]string, error) {
	return []agentapi.MCPAppEntry{{Label: "acme", Tool: "open_board", Title: "Board"}},
		map[string]string{"gone": "connection refused"}, nil
}

func (m *menuApps) OpenMCPApp(_ context.Context, label, tool string,
) (orchestration.MCPAppView, *agentapi.MCPAppRefusal, error) {
	m.opened = true

	return orchestration.MCPAppView{
		ID: "apv_1", Label: label, Tool: tool, Title: "Board", ToolResult: json.RawMessage(`{"content":[]}`),
	}, nil, nil
}

func (m *menuApps) KeptMCPAppView(context.Context, string, string) (orchestration.MCPAppView, bool, error) {
	return orchestration.MCPAppView{}, false, nil
}

// Scenario: the owner lists the pages, reads one that was never opened, which opens nothing, and opens it. A Bot's
// token does none of it.
func TestMCPAppsFromTheTerminal(t *testing.T) {
	t.Parallel()

	apps := &menuApps{}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithMCPApps(apps) })
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "mcp-apps")
	require.NoError(t, err)
	assert.Equal(t, "acme  open_board  Board\nmcp:gone could not be read: connection refused\n", out)

	out, err = w.cmd(t, "mcp-apps", "open", "--kept", "acme", "open_board")
	require.NoError(t, err)
	assert.Equal(t, "not opened yet\n", out)
	assert.False(t, apps.opened)

	out, err = w.cmd(t, "mcp-apps", "open", "acme", "open_board")
	require.NoError(t, err)
	assert.Equal(t, "apv_1  Board\n{\"content\":[]}\n", out)

	w.login(t, bearertoken.Coordinator)

	_, err = w.cmd(t, "mcp-apps")
	require.Error(t, err)
}
