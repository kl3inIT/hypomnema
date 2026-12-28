package modelgateway_test

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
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
// takes its own node.
func TestTwoAgyTurnsThatStartTogetherGoToTwoNodes(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a", "nod_b"}, hold: make(chan struct{}), script: answers(helloTurn...)}
	accounts := &agyTogether{}
	accounts.both.Add(2)
	g, _ := newAgyGateway(t, nodes, accounts)

	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	// Each node holds its turn's first event, so both turns are open at once.
	assert.Eventually(t, func() bool { return nodes.count("nod_a")+nodes.count("nod_b") == 2 },
		5*time.Second, 10*time.Millisecond)

	close(nodes.hold)
	wg.Wait()

	assert.Equal(t, 1, nodes.count("nod_a"))
	assert.Equal(t, 1, nodes.count("nod_b"))
}
