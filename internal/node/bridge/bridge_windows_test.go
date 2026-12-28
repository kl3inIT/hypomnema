//go:build windows

package bridge_test

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// openExclusiveForTest holds path open with sharemode=0 so concurrent readers hit ERROR_SHARING_VIOLATION,
// writes content, and returns a release function that closes the handle.
func openExclusiveForTest(t *testing.T, path, content string) func() {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

	pathPtr, err := syscall.UTF16PtrFromString(path)
	require.NoError(t, err)

	h, err := syscall.CreateFile(
		pathPtr,
		syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.CREATE_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	require.NoError(t, err)

	raw := []byte(content)
	var written uint32
	if err := syscall.WriteFile(h, raw, &written, nil); err != nil {
		_ = syscall.CloseHandle(h)
		t.Fatalf("writing exclusive test file %s: %v", path, err)
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.CloseHandle(h)
		})
	}
	t.Cleanup(release)

	return release
}

// Scenario (issue #2736): on Windows, a reader hitting ERROR_SHARING_VIOLATION while a bridge file is being
// renamed into place must retry instead of treating the file as absent.
func TestBridgeReadersRetryWindowsSharingViolation(t *testing.T) {
	t.Parallel()

	t.Run("Marked", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		seq, err := bridge.Ask(dir, nodeproto.Ask{Text: "which one?", To: "owner"})
		require.NoError(t, err)

		markPath := filepath.Join(dir, "asks", strconv.Itoa(seq)+".question")
		release := openExclusiveForTest(t, markPath, "q_retry_1")
		go func() {
			time.Sleep(20 * time.Millisecond)
			release()
		}()

		got, ok := bridge.Marked(dir, seq, "question")
		assert.True(t, ok, "Marked must retry ERROR_SHARING_VIOLATION instead of returning absent")
		assert.Equal(t, "q_retry_1", got)
	})

	t.Run("Acknowledged", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		ackPath := filepath.Join(dir, "acks", "rep_retry_1")
		release := openExclusiveForTest(t, ackPath, "q_ack_1")
		go func() {
			time.Sleep(20 * time.Millisecond)
			release()
		}()

		got, ok := bridge.Acknowledged(dir, "rep_retry_1")
		assert.True(t, ok, "Acknowledged must retry ERROR_SHARING_VIOLATION instead of returning absent")
		assert.Equal(t, "q_ack_1", got)
	})

	t.Run("RefusedReport", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		refusedPath := filepath.Join(dir, "acks", "rep_retry_2.refused")
		release := openExclusiveForTest(t, refusedPath, "too long")
		go func() {
			time.Sleep(20 * time.Millisecond)
			release()
		}()

		got, ok := bridge.RefusedReport(dir, "rep_retry_2")
		assert.True(t, ok, "RefusedReport must retry ERROR_SHARING_VIOLATION instead of returning absent")
		assert.Equal(t, "too long", got)
	})
}

// Scenario (issue #2963): a mark or an acknowledgement replaces a file that a reader holds open with
// FILE_SHARE_DELETE, as readFile does. The reader keeps the old content and the next read gets the new one.
func TestBridgeRenameReplacesAFileAReaderHoldsOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_old"))

	pathPtr, err := syscall.UTF16PtrFromString(filepath.Join(dir, "acks", "rep_1"))
	require.NoError(t, err)

	h, err := syscall.CreateFile(
		pathPtr,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	require.NoError(t, err)

	held := os.NewFile(uintptr(h), "held")
	defer func() { _ = held.Close() }()

	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_new"))

	old, err := io.ReadAll(held)
	require.NoError(t, err)
	assert.Equal(t, "q_old", string(old))

	got, ok := bridge.Acknowledged(dir, "rep_1")
	assert.True(t, ok)
	assert.Equal(t, "q_new", got)
}

// Scenario (issue #2736): concurrent rename-over writes and reads on Windows must neither fail the rename
// nor return absent to the reader.
func TestConcurrentBridgeRenameAndReadOnWindows(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	seq, err := bridge.Ask(dir, nodeproto.Ask{Text: "which one?", To: "owner"})
	require.NoError(t, err)
	require.NoError(t, bridge.Mark(dir, seq, "question", "q_0"))
	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_0"))

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()

		for {
			select {
			case <-done:
				return
			default:
			}

			val, ok := bridge.Marked(dir, seq, "question")
			assert.True(t, ok, "Marked must never return absent while Mark renames over the file")
			assert.NotEmpty(t, val)
		}
	}()

	go func() {
		defer wg.Done()

		for {
			select {
			case <-done:
				return
			default:
			}

			val, ok := bridge.Acknowledged(dir, "rep_1")
			assert.True(t, ok, "Acknowledged must never return absent while Acknowledge renames over the file")
			assert.NotEmpty(t, val)
		}
	}()

	// Deferred so that a failed write does not leave the readers running over a removed directory.
	defer func() {
		close(done)
		wg.Wait()
	}()

	for i := 1; i <= 100; i++ {
		val := "q_" + strconv.Itoa(i)
		require.NoError(t, bridge.Mark(dir, seq, "question", val))
		require.NoError(t, bridge.Acknowledge(dir, "rep_1", val))
	}
}
