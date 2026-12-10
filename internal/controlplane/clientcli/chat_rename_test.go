package clientcli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario: the owner renames a chat from the terminal (issue #2455); a title the server refuses leaves the chat
// as it was.
func TestTheOwnerRenamesAChatFromTheTerminal(t *testing.T) {
	t.Parallel()

	w := newWorldWith(t, &replier{})
	w.login(t, bearertoken.Owner)

	c, err := w.svc.CreateChat(t.Context(), "", "old")
	require.NoError(t, err)

	out, err := w.cmd(t, "chats", "rename", c.ID, "  New title  ")
	require.NoError(t, err)
	assert.Contains(t, out, `is titled "New title"`)

	for _, bad := range []string{"  ", strings.Repeat("a", 81), "Lark: Ann", "Routine nightly"} {
		_, err = w.cmd(t, "chats", "rename", c.ID, bad)
		require.Error(t, err, "title %q", bad)
	}

	var got openapi.Chat
	w.jsonCmd(t, &got, "", "chats", "rename", c.ID, "Last one")
	assert.Equal(t, "Last one", got.Title)
}
