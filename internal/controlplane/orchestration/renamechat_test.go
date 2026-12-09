package orchestration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// Scenario (issue #2455): the owner renames a chat; the title is trimmed, an empty, too long or reserved one is
// refused and leaves the title, and a Lark chat, which the title may mark, keeps its own.
func TestTheOwnerRenamesAChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	c, err := w.s.CreateChat(ctx, "", "first")
	require.NoError(t, err)

	renamed, err := w.s.RenameChat(ctx, c.ID, "  Plan the trip  ")
	require.NoError(t, err)
	assert.Equal(t, "Plan the trip", renamed.Title)

	exact := strings.Repeat("é", MaxChatTitle)
	renamed, err = w.s.RenameChat(ctx, c.ID, exact)
	require.NoError(t, err, "80 characters, not 80 bytes")
	assert.Equal(t, exact, renamed.Title)

	for _, bad := range []string{"", "  \n ", strings.Repeat("a", MaxChatTitle+1), "Lark: Ann", "Routine digest"} {
		_, err = w.s.RenameChat(ctx, c.ID, bad)
		require.ErrorIs(t, err, ErrInvalid, "title %q", bad)
	}

	got, err := w.s.GetChat(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, exact, got.Title, "a refusal leaves the title")

	_, err = w.s.RenameChat(ctx, "cht_missing", "x")
	require.ErrorIs(t, err, ErrNotFound)

	_, err = w.s.Channels().SetChannel(ctx, channelstore.Channel{
		Name: "maps", AppID: "cli_m4p5", Secret: "lark-channel-maps", Bot: DefaultBotID,
		Mode: channelstore.ChannelOwner, OwnerID: "ou_owner", Enabled: true,
	})
	require.NoError(t, err)

	group, err := w.s.ChannelGroupChatFor(ctx, "maps", "oc_group", "Lark: Maps team")
	require.NoError(t, err)

	_, err = w.s.RenameChat(ctx, group.ChatID, "Maps team")
	require.ErrorIs(t, err, ErrInvalid, "a Lark chat")

	kept, err := w.s.GetChat(ctx, group.ChatID)
	require.NoError(t, err)
	assert.Equal(t, "Lark: Maps team", kept.Title)
}
