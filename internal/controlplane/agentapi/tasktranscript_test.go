package agentapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #689, part 5): a worker is given task_transcript and told in its "Tools" block when to use it; it
// lists its Task's Dispatches and reads its own from a seq on, but a Dispatch of another Task is refused as not of
// its Task, by the Dispatch key alone. A Bot's pi has no such tool.
func TestAWorkerReadsOnlyItsOwnTasksTranscripts(t *testing.T) {
	t.Parallel()

	w, api := guideWorld(t)
	ctx := t.Context()

	key := w.workerUnder("", "laptop", "")
	other := w.workerUnder("", "laptop-2", "")

	session, err := w.svc.AgentSessionOf(ctx, key)
	require.NoError(t, err)
	otherSession, err := w.svc.AgentSessionOf(ctx, other)
	require.NoError(t, err)

	d, err := w.svc.GetDispatch(ctx, session.DispatchID)
	require.NoError(t, err)
	_, err = w.svc.AddItems(ctx, d.NodeID, d.ID, []orchestration.Item{
		{Seq: 1, Kind: orchestration.ItemMessage, Text: "Plan: draw the chart."},
		{Seq: 2, Kind: orchestration.ItemToolResult, Text: "ok"},
	})
	require.NoError(t, err)

	assert.Contains(t, toolNames(w.tools(key)), agenttool.ToolTaskTranscript)
	assert.Contains(t, agenttool.ToolGuide(api.WorkerTools(ctx, session.DispatchID, key)), "\n- Transcripts: ")

	status, text, isError := w.use(key, agenttool.ToolTaskTranscript, `{}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)

	var list struct {
		Dispatches []orchestration.TranscriptDispatch `json:"dispatches"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &list))
	require.Len(t, list.Dispatches, 1)
	assert.Equal(t, d.ID, list.Dispatches[0].ID)
	assert.Equal(t, int64(2), list.Dispatches[0].Items)
	assert.True(t, list.Dispatches[0].You)

	status, text, isError = w.use(key, agenttool.ToolTaskTranscript, `{"dispatch":"`+d.ID+`","after":1}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)

	var page orchestration.TranscriptPage
	require.NoError(t, json.Unmarshal([]byte(text), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, "ok", page.Items[0].Text)
	assert.False(t, page.HasMore)

	status, text, isError = w.use(other, agenttool.ToolTaskTranscript, `{"dispatch":"`+d.ID+`"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError)
	assert.Contains(t, text, "is not a Dispatch of your Task")
	assert.NotContains(t, text, "Plan: draw the chart.")

	status, text, isError = w.use(key, agenttool.ToolTaskTranscript, `{"dispatch":"`+otherSession.DispatchID+`"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError, text)

	status, text, isError = w.use(key, agenttool.ToolTaskTranscript, `{"dispatch_id":"`+d.ID+`"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError, "unknown JSON field must be rejected rather than silently listing dispatches")

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	assert.NotContains(t, toolNames(w.tools(pi)), agenttool.ToolTaskTranscript)
	status, _, _ = w.use(pi, agenttool.ToolTaskTranscript, `{}`)
	assert.Equal(t, http.StatusNotFound, status)
}
