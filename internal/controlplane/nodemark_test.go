package controlplane

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario: issue #2261, case 11. The owner is told in the main chat and on the main Bot's Channels when a node is
// marked for failed starts, with the node, how many Tasks and the last error (masked when the node reported it,
// orchestration's TestAMarkSaysTheLastErrorMasked), cut to a line; and when the mark clears, how.
func TestANodeMarkTellsTheMainChat(t *testing.T) {
	t.Parallel()

	r := &diskAlertRecorder{mainChat: "chat_main"}
	tell := tellNodeMark(r, r, slog.New(slog.DiscardHandler))

	tell(t.Context(), orchestration.NodeMark{
		NodeID: "nod_1", Node: "aioffice-app", Reason: orchestration.UnavailableStartFailed, Tasks: 3,
		LastError: "fork/exec /home/hypnode/.hypomnema-node/bin/hypomnema-node: no such file or directory",
	})
	tell(t.Context(), orchestration.NodeMark{
		NodeID: "nod_1", Node: "aioffice-app", Reason: orchestration.UnavailableStartFailed, Cleared: true,
		By: orchestration.ClearedByHello,
	})
	tell(t.Context(), orchestration.NodeMark{
		NodeID: "nod_1", Node: "aioffice-app", Tasks: 3, LastError: strings.Repeat("x", 1000),
	})

	require.Len(t, r.lines, 3)
	assert.Equal(t, "chat_main: Workers failed to start on node aioffice-app for 3 Tasks in a row, and each of them "+
		"then started on another node: it takes no new work. The last error: fork/exec "+
		"/home/hypnode/.hypomnema-node/bin/hypomnema-node: no such file or directory. Repair the node (run its install "+
		"command again); its next connection, or hypomnema nodes resume aioffice-app, lets it take work again.",
		r.lines[0])
	assert.Equal(t, "chat_main: Node aioffice-app takes new work again: it connected again.", r.lines[1])
	assert.Contains(t, r.lines[2], strings.Repeat("x", maxMarkError)+"…. Repair")
	assert.NotContains(t, r.lines[2], strings.Repeat("x", maxMarkError+1))
	assert.Equal(t, []string{
		orchestration.DefaultBotID + " chat_main A node's workers fail to start",
		orchestration.DefaultBotID + " chat_main A node takes work again",
		orchestration.DefaultBotID + " chat_main A node's workers fail to start",
	}, r.cards)
}

// Scenario: issue #2374. A mark and its clearing raised moments apart for the same node are delivered in order, while
// another node's notice is not held up behind the first.
func TestNodeMarksForOneNodeAreToldInOrder(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondNodeDone := make(chan struct{})
	clearedDone := make(chan struct{})

	var (
		mu      sync.Mutex
		n1Order []bool
	)

	tell := queueNodeMarks(func(_ context.Context, m orchestration.NodeMark) {
		switch m.NodeID {
		case "nod_1":
			if !m.Cleared {
				close(firstStarted)
				<-releaseFirst
			}

			mu.Lock()
			n1Order = append(n1Order, m.Cleared)
			mu.Unlock()

			if m.Cleared {
				close(clearedDone)
			}
		case "nod_2":
			close(secondNodeDone)
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	tell(ctx, orchestration.NodeMark{NodeID: "nod_1", Node: "a"})
	cancel()

	<-firstStarted
	tell(t.Context(), orchestration.NodeMark{NodeID: "nod_1", Node: "a", Cleared: true})
	tell(t.Context(), orchestration.NodeMark{NodeID: "nod_2", Node: "b"})

	// nod_2 is not blocked by nod_1, and nod_1's clearing has not run before its mark finished.
	<-secondNodeDone
	mu.Lock()
	assert.Empty(t, n1Order)
	mu.Unlock()

	close(releaseFirst)
	<-clearedDone

	mu.Lock()
	assert.Equal(t, []bool{false, true}, n1Order)
	mu.Unlock()
}
