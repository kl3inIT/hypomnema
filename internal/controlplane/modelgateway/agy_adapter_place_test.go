package modelgateway_test

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// agyTogether holds the first two turns at their account's verification check, the gateway's last step before it
// asks a node, until both are there.
type agyTogether struct {
	agyAccount

	checks atomic.Int32
	both   sync.WaitGroup
}

func (a *agyTogether) CheckVerification(context.Context, modelgateway.AccountToken) error {
	if a.checks.Add(1) <= 2 {
		a.both.Done()
		a.both.Wait()
	}

	return nil
}

// Scenario (issue #3032): two turns of one account choose their nodes before either node has answered. Each still
// takes its own node, and its client gets that node's answer (owner, 2026-12-04: one account runs on two nodes at once).
func TestTwoAgyTurnsThatStartTogetherGoToTwoNodes(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{
		nodes: []string{"nod_a", "nod_b"}, hold: make(chan struct{}),
		script: func(node string, _ nodeproto.AgyRequest) []nodeproto.AgyEvent {
			return []nodeproto.AgyEvent{{Kind: nodeproto.AgyText, Text: "from " + node}, {Kind: nodeproto.AgyDone}}
		},
	}
	accounts := &agyTogether{}
	accounts.both.Add(2)
	g, _ := newAgyGateway(t, nodes, accounts)

	bodies := make(chan string, 2)

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
			bodies <- body
		})
	}

	// Each node holds its turn's first event, so both turns are open at once.
	assert.Eventually(t, func() bool { return nodes.count("nod_a")+nodes.count("nod_b") == 2 },
		5*time.Second, 10*time.Millisecond)

	close(nodes.hold)
	wg.Wait()

	joined := <-bodies + "\n" + <-bodies
	assert.Contains(t, joined, `"content":"from nod_a"`)
	assert.Contains(t, joined, `"content":"from nod_b"`)

	assert.Equal(t, 1, nodes.count("nod_a"))
	assert.Equal(t, 1, nodes.count("nod_b"))

	nodes.mu.Lock()
	defer nodes.mu.Unlock()

	require.Len(t, nodes.requests, 2)
	assert.Equal(t, nodes.requests[0].AccountID, nodes.requests[1].AccountID, "the same account")
}
