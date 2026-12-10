package shim

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1716): replaceExit keeps an already-confirmed exit record (such as a real exit with OOM kills
// written by the shim during proofWait), while still replacing an unconfirmed record or creating a missing one.
func TestReplaceExitKeepsConfirmedRecord(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	// 1. Missing exit file: replaceExit creates it.
	require.NoError(t, replaceExit(root, Exit{Code: -1, Error: "unconfirmed", Unconfirmed: true}))
	got, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, got.Unconfirmed)

	// 2. Existing unconfirmed record: replaceExit replaces it with a confirmed one.
	require.NoError(t, replaceExit(root, Exit{Code: -1, Error: "proven gone", Unconfirmed: false}))
	got, found, err = ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.False(t, got.Unconfirmed)
	assert.Equal(t, "proven gone", got.Error)

	// 3. Existing confirmed real exit record: replaceExit must not overwrite it.
	require.NoError(t, root.Remove(ExitFile))
	require.NoError(t, writeExit(root, Exit{Code: 19, OOMKills: 3}))
	require.NoError(t, replaceExit(root, Exit{Code: -1, Error: "stop fallback", Unconfirmed: false}))

	got, found, err = ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 19, got.Code, "real exit code must be preserved")
	assert.Equal(t, int64(3), got.OOMKills, "real OOM kill count must be preserved")
	assert.False(t, got.Unconfirmed)
	assert.Empty(t, got.Error)
}
