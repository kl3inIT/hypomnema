package modelgateway

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A node runs one agy worker an account, so a turn of an account a node already runs waits there: another node is
// tried first, even a busier one, and the node with fewer turns comes first among the rest (review of PR #1889).
func TestAgyOrderTriesANodeNotRunningTheAccountFirst(t *testing.T) {
	t.Parallel()

	a := &agyState{load: map[string]int{}, accounts: map[agyTurnOf]int{}, missing: map[string]time.Time{}}
	now := time.Now()

	a.take([]string{"nod_a"}, "acc_1", "", now)
	a.take([]string{"nod_b"}, "acc_2", "", now)
	a.take([]string{"nod_b"}, "acc_3", "", now)

	assert.Equal(t, []string{"nod_b", "nod_a"}, a.order([]string{"nod_a", "nod_b"}, "acc_1", "", now))
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order([]string{"nod_a", "nod_b"}, "acc_4", "", now))

	a.leave("nod_a", "acc_1")
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order([]string{"nod_a", "nod_b"}, "acc_1", "", now))
	assert.NotContains(t, a.accounts, agyTurnOf{"nod_a", "acc_1"}, "a node's account is forgotten once its turns end")
}

// A conversation's turn goes back to the node that served it last, where its agy session is kept, while that node
// runs no turn of the account and the session may still be there (issue #2277).
func TestAgyOrderTriesTheConversationsNodeFirst(t *testing.T) {
	t.Parallel()

	a := newAgyState(&agyNodesStub{})
	now := time.Now()
	nodes := []string{"nod_a", "nod_b"}

	a.serve("nod_b", "acc_1", "chat-1", now)

	assert.Equal(t, []string{"nod_b", "nod_a"}, a.order(nodes, "acc_1", "chat-1", now))
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order(nodes, "acc_1", "chat-2", now), "another conversation")
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order(nodes, "acc_2", "chat-1", now), "another account")
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order(nodes, "acc_1", "chat-1", now.Add(agySessionFor)),
		"the node's worker, and its session, ended meanwhile")

	a.take([]string{"nod_b"}, "acc_1", "", now)
	assert.Equal(t, []string{"nod_a", "nod_b"}, a.order(nodes, "acc_1", "chat-1", now),
		"the account's worker there is busy: its turn would wait")
	a.leave("nod_b", "acc_1")

	a.serve("nod_a", "acc_1", "chat-2", now.Add(agySessionFor))
	assert.NotContains(t, a.served, agyConversation{"acc_1", "chat-1"}, "an old conversation is forgotten")
}

type agyNodesStub struct{ AgyNodes }
