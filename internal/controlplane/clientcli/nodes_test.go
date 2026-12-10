package clientcli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
)

// Scenario: the owner pairs a reinstalled computer again with its node from anywhere they are logged in (issue
// #2363): `nodes token new` names the node by its name and prints a token that authenticates that node, while the
// server's own `nodes` commands stay the control plane's.
func TestTheOwnerGetsANewTokenForANodeByItsName(t *testing.T) {
	t.Parallel()

	assert.True(t, Handles([]string{"nodes", "token", "new", "mac"}))
	assert.False(t, Handles([]string{"nodes", "token", "add", "mac", "x"}), "the control plane's")
	assert.False(t, Handles([]string{"nodes", "list"}), "the control plane's")

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	node, _, err := w.svc.AddNode(t.Context(), "Dat's MacBook", 0)
	require.NoError(t, err)

	out, err := w.cmd(t, "nodes", "token", "new", "Dat's MacBook", "--name", "mac-app")
	require.NoError(t, err)

	words := strings.Fields(out)
	token := words[len(words)-1]
	found, _, err := w.svc.AuthenticateNodeToken(t.Context(), token)
	require.NoError(t, err, out)
	assert.Equal(t, node.ID, found.ID)

	tokens, err := w.svc.ListNodeTokens(t.Context(), node.ID)
	require.NoError(t, err)
	require.Len(t, tokens, 2)
	assert.Equal(t, "mac-app", tokens[1].Name)

	_, err = w.cmd(t, "nodes", "token", "new", "nowhere")
	require.Error(t, err)
}
