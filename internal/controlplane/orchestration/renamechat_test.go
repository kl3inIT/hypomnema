package orchestration

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

func rename(s *Service, ctx context.Context, id, title string) (Chat, error) {
	return s.UpdateChat(ctx, id, &title, ChatModelChange{})
}

// Scenario (issue #2455): the owner renames a chat; the title is trimmed, an empty, too long or reserved one is
// refused and leaves the title, and a Lark chat, which the title may mark, keeps its own.
func TestTheOwnerRenamesAChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	c, err := w.s.CreateChat(ctx, "", "first")
	require.NoError(t, err)

	renamed, err := rename(w.s, ctx, c.ID, "  Plan the trip  ")
	require.NoError(t, err)
	assert.Equal(t, "Plan the trip", renamed.Title)

	exact := strings.Repeat("é", MaxChatTitle)
	renamed, err = rename(w.s, ctx, c.ID, exact)
	require.NoError(t, err, "80 characters, not 80 bytes")
	assert.Equal(t, exact, renamed.Title)

	refused := []string{
		"", "  \n ", strings.Repeat("a", MaxChatTitle+1), "Lark: Ann", "lark: Ann", "Routine digest", "ROUTINE digest",
		"Chat",
	}

	for _, bad := range refused {
		_, err = rename(w.s, ctx, c.ID, bad)
		require.ErrorIs(t, err, ErrInvalid, "title %q", bad)
	}

	got, err := w.s.GetChat(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, exact, got.Title, "a refusal leaves the title")

	effort := "huge"
	bad := "Never kept"
	_, err = w.s.UpdateChat(ctx, c.ID, &bad, ChatModelChange{Effort: &effort})
	require.ErrorIs(t, err, ErrInvalid)

	got, err = w.s.GetChat(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, exact, got.Title, "a refused model leaves the title")

	_, err = rename(w.s, ctx, "cht_missing", "x")
	require.ErrorIs(t, err, ErrNotFound)

	_, err = w.s.Channels().SetChannel(ctx, channelstore.Channel{
		Name: "maps", AppID: "cli_m4p5", Secret: "lark-channel-maps", Bot: DefaultBotID,
		Mode: channelstore.ChannelOwner, OwnerID: "ou_owner", Enabled: true,
	})
	require.NoError(t, err)

	group, err := w.s.ChannelGroupChatFor(ctx, "maps", "oc_group", "Lark: Maps team")
	require.NoError(t, err)

	_, err = rename(w.s, ctx, group.ChatID, "Maps team")
	require.ErrorIs(t, err, ErrInvalid, "a Channel chat")

	kept, err := w.s.GetChat(ctx, group.ChatID)
	require.NoError(t, err)
	assert.Equal(t, "Lark: Maps team", kept.Title)
}

// Scenario (issue #2455): a chat chose a model its provider no longer offers; renaming it, with no change of model,
// still works and leaves the choice as it was.
func TestRenamingAChatLeavesAnUnofferedModelAlone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.Profiles().ApplyProvider(ctx, "", "name: router\nkind: openai_compatible\n"+
		"base_url: https://router.example/v1\napi_key_ref: ROUTER_KEY\nmodels: [sonnet, haiku]\n")
	require.NoError(t, err)

	chat, err := w.s.CreateChatWithID(ctx, "", "", "", ChatModel{Provider: "router", Model: "haiku"})
	require.NoError(t, err)

	_, err = w.s.Profiles().ApplyProvider(ctx, "", "name: router\nkind: openai_compatible\n"+
		"base_url: https://router.example/v1\napi_key_ref: ROUTER_KEY\nmodels: [sonnet]\n")
	require.NoError(t, err)

	renamed, err := rename(w.s, ctx, chat.ID, "Plan the trip")
	require.NoError(t, err)
	assert.Equal(t, "Plan the trip", renamed.Title)
	assert.Equal(t, ChatModel{Provider: "router", Model: "haiku"}, renamed.Choice)
}
