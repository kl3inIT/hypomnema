package modelgateway_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (review round 2 of PR #1342, P2): Claude refuses the request's content on a 403 with two accounts. The
// refusal is the request's, not the account's: the second account is not asked, and neither account rests (Bifrost's
// caller_fault marks no key; OpenRouter's block "does not count against the provider's health").
func TestAContentRefusalIsNotTriedOnTheNextAccount(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, plain(http.StatusForbidden, `{"type":"error","error":{"type":"permission_error",`+
		`"message":"Output blocked by content filtering policy"}}`))
	acc := &accounts{ids: []string{"acc_1", "acc_2"}}
	g := newClaudeGateway(t, backend, acc)

	status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusForbidden, status, body)
	assert.Equal(t, 1, got.calls(), "the other account is not asked")
	assert.True(t, acc.cooledUntil().IsZero(), "no account rests for the request's content")
}
