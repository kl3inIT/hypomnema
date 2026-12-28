package webpush_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The scenarios of issue #3023, row 10: a Bot that waits for the owner's word tells him once, with what for and why.

var waitingBot = inboxstore.Actor{Kind: inboxstore.Bot, ID: orchestration.DefaultBotID}

// wait is the Bot adding what it waits for, in its chat, as inbox_add waits does.
func (w *blockedWorld) wait(key string, holds ...int) inboxstore.Todo {
	w.t.Helper()

	urls := make([]string, len(holds))
	for i, pr := range holds {
		urls[i] = fmt.Sprint(repoURL, pr)
	}

	item, err := w.svc.Inbox().Create(w.t.Context(), waitingBot, inboxstore.NewTodo{
		Title: "Say when your demo is over", Notes: "I hold the merges until you say so.",
		State: inboxstore.Open, Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
		Source: inboxstore.Source{Kind: inboxstore.FromChat, ID: w.chat.ID}, Chat: w.chat.ID,
		Wait: &inboxstore.Wait{Key: key, Holds: urls, Chat: w.chat.ID},
	})
	require.NoError(w.t, err)

	return item
}

// answered is the Bot closing its wait once the owner has answered in the chat.
func (w *blockedWorld) answered(item inboxstore.Todo) {
	w.t.Helper()

	w.say(orchestration.ChatOwner, "", "The demo is over.")

	cur, err := w.svc.Inbox().Get(w.t.Context(), item.ID)
	require.NoError(w.t, err)
	_, err = w.svc.Inbox().Drop(w.t.Context(), inboxstore.Change{
		Actor: waitingBot, ID: cur.ID, Revision: cur.Revision, Chat: w.chat.ID,
	}, "He said the demo is over.", nil)
	require.NoError(w.t, err)
}

// holding is a world with n finished pull requests, all reviewed correct.
func holding(t *testing.T, n int) *blockedWorld {
	t.Helper()

	w := newBlockedWorld(t)
	w.verdict = func(int) string { return "correct" }
	w.open(n)
	w.run()
	w.after(5)

	return w
}

var tenHeld = []int{100, 101, 102, 103, 104, 105, 106, 107, 108, 109}

// Scenario: the case of the issue. A Bot told to hold merges until the owner's word gives one push with the reason,
// nothing more on later wake-ups, and nothing after his answer.
func TestABotHoldingMergesForTheOwnersWordTellsOnce(t *testing.T) {
	t.Parallel()

	w := holding(t, 10)
	item := w.wait("demo-over", tenHeld...)
	w.after(5 * 60)
	require.Len(t, w.told(), 1)
	assert.Contains(t, w.told()[0].Notification.Title, "waits for you")
	assert.Contains(t, w.told()[0].Notification.Body, "Say when your demo is over")
	assert.Contains(t, w.told()[0].Notification.Body, "I hold the merges until you say so.")
	assert.Contains(t, w.told()[0].Notification.Navigate, "/chats/"+w.chat.ID)

	again := w.wait("demo-over", tenHeld...)
	assert.Equal(t, item.ID, again.ID, "the same wait is the same item")
	w.after(60)
	require.Len(t, w.told(), 1)

	w.answered(item)
	w.after(5)
	require.Len(t, w.told(), 1, "the merges have their hour after his answer")
	w.endPRs("merged")
	w.after(90)
	assert.Len(t, w.told(), 1)
}

// Scenario: the Bot still holds them an hour after his answer: they are finished work that waits, and told as that.
func TestPullRequestsStillHeldAfterTheAnswerAreTold(t *testing.T) {
	t.Parallel()

	w := holding(t, 2)
	item := w.wait("demo-over", 100, 101)
	w.after(5 * 60)
	w.answered(item)
	w.after(50)
	require.Len(t, w.told(), 1)
	w.after(20)
	require.Len(t, w.told(), 2)
	assert.Contains(t, w.told()[1].Notification.Title, "2 finished pull requests")
}

// Scenario: only the pull requests a wait is about are quiet. Another one, and any when the wait names none, is told.
func TestAWaitSilencesOnlyThePullRequestsItHolds(t *testing.T) {
	t.Parallel()

	w := holding(t, 3)
	w.wait("demo-over", 100, 101)
	w.after(70)
	require.Len(t, w.told(), 2)
	body := w.told()[1].Notification.Body
	assert.Contains(t, body, "#102")
	assert.NotContains(t, body, "#100")

	other := holding(t, 1)
	other.wait("which-logo")
	other.after(70)
	assert.Len(t, other.told(), 2, "a wait about something else hides no finished work")
}

// Scenario: adding the wait again, under the same key, updates the open one and pushes nothing; what it waits for
// next, after this one closed, is a new notice.
func TestAWaitIsOneForEachThingWaitedFor(t *testing.T) {
	t.Parallel()

	w := holding(t, 3)
	item := w.wait("demo-over", 100)
	w.after(5)
	require.Len(t, w.told(), 1)

	more := w.wait("Demo-Over", 100, 101)
	assert.Equal(t, item.ID, more.ID)
	assert.Len(t, more.Wait.Holds, 2)
	w.after(5)
	require.Len(t, w.told(), 1)

	w.answered(item)
	assert.NotEqual(t, item.ID, w.wait("demo-over", 100).ID)
	w.after(5)
	assert.Len(t, w.told(), 2)
}

// Scenario: two waits for different things hold one same pull request. Each is told, and that pull request is not told
// as finished work until both are closed.
func TestTwoWaitsThatShareAPullRequestStayTwo(t *testing.T) {
	t.Parallel()

	w := holding(t, 2)
	demo := w.wait("demo-over", 100, 101)
	w.after(5)
	price := w.wait("price", 100)
	assert.NotEqual(t, demo.ID, price.ID)
	w.after(5)
	require.Len(t, w.told(), 2)

	w.answered(demo)
	w.after(70)
	require.Len(t, w.told(), 3)
	assert.Contains(t, w.told()[2].Notification.Body, "#101")
	assert.NotContains(t, w.told()[2].Notification.Body, "#100")

	w.answered(price)
	// The next notice of finished work waits for the one told to end.
	w.prs[101].Status = githost.RequestMerged
	w.after(70)
	require.Len(t, w.told(), 4)
	assert.Contains(t, w.told()[3].Notification.Body, "#100")
}

// Scenario: a wait added again with only the pull request finished since keeps the ones it held, and drops those the
// last read found merged or closed.
func TestAWaitAddedAgainKeepsWhatItHeld(t *testing.T) {
	t.Parallel()

	w := holding(t, 3)
	w.wait("demo-over", 100, 101)
	more := w.wait("demo-over", 102)
	assert.Equal(t, []string{repoURL + "100", repoURL + "101", repoURL + "102"}, more.Wait.Holds)
	w.after(90)
	require.Len(t, w.told(), 1, "none is told as finished work")

	w.prs[100].Status = githost.RequestMerged
	w.prs[101].Status = githost.RequestClosed
	w.after(90)

	assert.Equal(t, []string{repoURL + "102"}, w.wait("demo-over").Wait.Holds)
}

// Scenario: the Bot needs it no more before the push is sent: none goes out.
func TestAWaitClosedBeforeItsPushSendsNothing(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.answered(w.wait("demo-over"))
	w.run()
	w.after(5)
	assert.Empty(t, w.told())
}
