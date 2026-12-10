//go:build windows

package workertools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
)

// Scenario: on Windows, os.ReadFile on published/<id> can hit
// ERROR_SHARING_VIOLATION while CompletePublish renames the reply into place.
// Holding an exclusive handle on published/<id> reproduces that exact error
// deterministically and verifies publish_branch retries until readable
// (issue #2378).
func TestPublishBranchRetriesWindowsSharingViolation(t *testing.T) {
	t.Parallel()

	const errSharingViolation = syscall.Errno(32)

	dir := t.TempDir()
	require.NoError(t, bridge.EnablePublish(dir))

	c := newClientIn(t, dir)
	c.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "publish_branch", "arguments": map[string]any{},
	}})

	var requests []string

	require.Eventually(t, func() bool {
		var err error
		requests, err = bridge.PublishRequests(dir)

		return err == nil && len(requests) == 1
	}, 5*time.Second, 10*time.Millisecond)

	publishedDir := filepath.Join(dir, "published")
	require.NoError(t, os.MkdirAll(publishedDir, 0o700))

	replyPath := filepath.Join(publishedDir, requests[0])
	pathPtr, err := syscall.UTF16PtrFromString(replyPath)
	require.NoError(t, err)

	// Open with sharemode=0 so concurrent os.ReadFile fails with ERROR_SHARING_VIOLATION.
	handle, err := syscall.CreateFile(
		pathPtr,
		syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.CREATE_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	require.NoError(t, err)

	closed := false
	defer func() {
		if !closed {
			_ = syscall.CloseHandle(handle)
		}
	}()

	_, _, err = bridge.Published(dir, requests[0])
	require.ErrorIs(t, err, errSharingViolation)

	// Give the server's 10 ms poll loop time to hit ERROR_SHARING_VIOLATION.
	time.Sleep(40 * time.Millisecond)

	raw, err := json.Marshal(bridge.PublishResult{Message: "Pushed at abc123."})
	require.NoError(t, err)

	var written uint32
	require.NoError(t, syscall.WriteFile(handle, raw, &written, nil))
	require.Equal(t, len(raw), int(written))
	require.NoError(t, syscall.CloseHandle(handle))
	closed = true

	assert.Equal(t, "Pushed at abc123.", text(t, c.read()))
}
