package bridge_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2736): repeated acknowledgements of the same question must not rename over the ack file,
// because on Windows a concurrent recordAcknowledged reader racing that rename fails.
func TestAcknowledgeDoesNotRewriteUnchangedFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_1"))

	ackPath := filepath.Join(dir, "acks", "rep_1")
	first, err := os.Stat(ackPath)
	require.NoError(t, err)

	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_1"))

	second, err := os.Stat(ackPath)
	require.NoError(t, err)
	assert.True(t, os.SameFile(first, second), "a repeated acknowledgement must not replace the ack file")

	require.NoError(t, bridge.Acknowledge(dir, "rep_1", "q_2"))

	got, ok := bridge.Acknowledged(dir, "rep_1")
	assert.True(t, ok)
	assert.Equal(t, "q_2", got, "a different question id still replaces the ack file")
}

// Scenario (issue #2736): rewriting a mark with the same value must not rename over the mark file.
func TestMarkDoesNotRewriteUnchangedFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	seq, err := bridge.Ask(dir, nodeproto.Ask{Text: "which one?", To: "owner"})
	require.NoError(t, err)

	require.NoError(t, bridge.Mark(dir, seq, "question", "q_1"))

	markPath := filepath.Join(dir, "asks", strconv.Itoa(seq)+".question")
	first, err := os.Stat(markPath)
	require.NoError(t, err)

	require.NoError(t, bridge.Mark(dir, seq, "question", "q_1"))

	second, err := os.Stat(markPath)
	require.NoError(t, err)
	assert.True(t, os.SameFile(first, second), "an unchanged mark must not replace the mark file")

	require.NoError(t, bridge.Mark(dir, seq, "question", "q_2"))

	got, ok := bridge.Marked(dir, seq, "question")
	assert.True(t, ok)
	assert.Equal(t, "q_2", got, "a different value still replaces the mark file")
}

// Scenario (issue #2736): rewriting a refusal with the same reason must not rename over the refusal file.
func TestRejectDoesNotRewriteUnchangedFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, bridge.Reject(dir, "rep_1", "too long"))

	refusedPath := filepath.Join(dir, "acks", "rep_1.refused")
	first, err := os.Stat(refusedPath)
	require.NoError(t, err)

	require.NoError(t, bridge.Reject(dir, "rep_1", "too long"))

	second, err := os.Stat(refusedPath)
	require.NoError(t, err)
	assert.True(t, os.SameFile(first, second), "a repeated refusal must not replace the refusal file")

	require.NoError(t, bridge.Reject(dir, "rep_1", "duplicate"))

	got, ok := bridge.RefusedReport(dir, "rep_1")
	assert.True(t, ok)
	assert.Equal(t, "duplicate", got, "a different reason still replaces the refusal file")
}
