package bridge_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
)

// Scenario (issue #2833): a concurrent RequestPublishPRBody writes a temporary file before renaming it into place.
// PRBodyRequests must ignore .tmp files so readers never observe an in-flight request that disappears on rename.
func TestPRBodyRequestsIgnoresTempFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, bridge.EnablePublishPRBody(dir))

	tmp := filepath.Join(dir, "prbody", "request-0123456789abcdef.tmp")
	require.NoError(t, os.WriteFile(tmp, []byte("{"), 0o600))

	pending, err := bridge.PRBodyRequests(dir)
	require.NoError(t, err)
	assert.Empty(t, pending)

	id, err := bridge.RequestPublishPRBody(dir, bridge.PRBodyRequest{Body: "## Verification\nOK"})
	require.NoError(t, err)

	pending, err = bridge.PRBodyRequests(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, pending)

	req, err := bridge.ReadPRBodyRequest(dir, id)
	require.NoError(t, err)
	assert.Equal(t, "## Verification\nOK", req.Body)
}

// Scenario (issue #2848): several publish_pr_body calls wait at once, as when the worker canceled one and sent another.
// The node must apply them in the order they were asked, so the last body asked for is the one the host keeps.
func TestPRBodyRequestsAreListedInTheOrderAsked(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, bridge.EnablePublishPRBody(dir))

	var asked []string

	for range 12 {
		id, err := bridge.RequestPublishPRBody(dir, bridge.PRBodyRequest{Body: "body"})
		require.NoError(t, err)

		asked = append(asked, id)
	}

	pending, err := bridge.PRBodyRequests(dir)
	require.NoError(t, err)
	assert.Equal(t, asked, pending)
}
