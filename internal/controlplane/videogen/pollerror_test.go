package videogen_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: review of PR #2478 (P2): a poll fails, then the next answers. The job's error is the last poll's
// failure only while polls fail: the answer clears it with the count, so an open job shows no stale failure.
func TestAPollThatAnswersClearsTheLastFailure(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	j := w.generate(t)

	w.ark.mu.Lock()
	w.ark.getStatus = http.StatusBadGateway
	w.ark.mu.Unlock()
	w.svc.Poll(t.Context())

	got := w.job(t, j.ID)
	require.Equal(t, 1, got.PollFailures)
	require.Contains(t, got.Error, "HTTP 502")

	w.ark.mu.Lock()
	w.ark.getStatus = 0
	w.ark.mu.Unlock()
	w.ark.set(j.TaskID, map[string]any{"status": "running"})
	w.svc.Poll(t.Context())

	got = w.job(t, j.ID)
	assert.Equal(t, videogen.Running, got.State)
	assert.Equal(t, 0, got.PollFailures)
	assert.Empty(t, got.Error)
}
