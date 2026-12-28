package coordinator

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

// Scenario (issue #3023, row 10): when the owner writes in a chat where its Bot waits for his word, the turn opens
// with the open wait, so that the Bot closes it or says it still waits; no other turn does, and none once it closed.
func TestTheOwnersTurnIsGivenTheOpenWait(t *testing.T) {
	t.Parallel()

	svc, vmap, main := recallWorld(t)
	ctx := t.Context()
	bot := inboxstore.Actor{Kind: inboxstore.Bot, ID: vmap.ID}

	other, err := svc.CreateChat(ctx, vmap.ID, "")
	require.NoError(t, err)

	item, err := svc.Inbox().Create(ctx, bot, inboxstore.NewTodo{
		Title: "Say when your demo is over", Notes: "I hold the merges until you say so.",
		State: inboxstore.Open, Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
		Source: inboxstore.Source{Kind: inboxstore.FromChat, ID: main.ID}, Chat: main.ID,
		Wait: &inboxstore.Wait{Key: "demo-over", Chat: main.ID},
	})
	require.NoError(t, err)

	inMain, inOther := scripted(t, svc, main.ID), scripted(t, svc, other.ID)
	say := func(chat, text string) string {
		_, err := svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, text)
		require.NoError(t, err)

		if chat == other.ID {
			return inOther()
		}

		return inMain()
	}

	prompt := say(main.ID, "The demo is over.")
	assert.True(t, strings.HasPrefix(prompt, orchestration.OpenWaitsOpen), prompt)
	assert.Contains(t, prompt, item.ID)
	assert.Contains(t, prompt, "Say when your demo is over")
	assert.Contains(t, prompt, "The demo is over.")

	assert.NotContains(t, say(other.ID, "Anything new?"), orchestration.OpenWaitsOpen, "another chat")

	_, err = svc.Inbox().Drop(ctx, inboxstore.Change{Actor: bot, ID: item.ID, Revision: item.Revision, Chat: main.ID},
		"He answered.", nil)
	require.NoError(t, err)
	assert.NotContains(t, say(main.ID, "Thanks."), orchestration.OpenWaitsOpen, "the wait closed")
}
