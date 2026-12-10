package coordinator

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (review of PR #2252): in a work chat the owner queued a message while a turn ran, and the same Bot asks
// again. The store keeps the queue while the ask is open, so the question must still reach pi, not wait behind it.
func TestAQueuedOwnerMessageDoesNotHoldBackAQuestion(t *testing.T) {
	t.Parallel()

	svc, clock := newStore(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	asker, err := svc.PutBot(ctx, orchestration.Bot{Name: "Asker", Peers: orchestration.PeerList{Every: true}})
	require.NoError(t, err)
	asked, err := svc.PutBot(ctx, orchestration.Bot{Name: "Asked"})
	require.NoError(t, err)
	from, err := svc.CreateChat(ctx, asker.ID, "")
	require.NoError(t, err)

	first, _, err := svc.AskBot(ctx, from.ID, asked.ID, "One?")
	require.NoError(t, err)
	work := first.WorkChat

	sup, p, pi := scriptedSupervisor(t, svc, work)
	require.NoError(t, sup.deliver(ctx, work))
	require.Len(t, pi.prompts, 1)

	clock.set(start.Add(time.Second))
	_, queued, err := svc.SendOwnerMessage(ctx, work,
		orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: "and also"}, true)
	require.Error(t, err, "the first ask is still open")
	require.Nil(t, queued)

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	_, _, err = svc.SettleBotAsk(ctx, first.ID, orchestration.AskAnswered, "a")
	require.NoError(t, err)

	clock.set(start.Add(2 * time.Second))
	queued2, err := svc.QueueChatMessage(ctx, work,
		orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: "and also"})
	require.NoError(t, err)
	require.NotNil(t, queued2)

	clock.set(start.Add(3 * time.Second))
	_, _, err = svc.AskBot(ctx, from.ID, asked.ID, "Two?")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, work))
	require.Len(t, pi.prompts, 2)
	assert.Contains(t, pi.prompts[1], "Two?")
}
