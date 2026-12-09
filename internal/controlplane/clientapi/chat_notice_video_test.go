package clientapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #2474, review of PR #2487): a video's end wakes the chat with the line the Bot reads, which names
// the MEDIA line and tells it what to do. The owner's web chat shows a short line instead: the video is ready, with
// its length and size, or it failed, with why.
func TestShownChatMessageShortensAVideosWake(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ text, want string }{
		{
			"The video vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa asked for in this chat is done (5 s, 720p, 16:9). To send it " +
				"into the chat, put this line on a line of its own in your reply, outside a code block: " +
				"MEDIA:generated-videos/vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa/video.mp4",
			"Video ready (5 s, 720p, 16:9)",
		},
		{
			"The video vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa asked for in this chat is done. To send it into the chat, put " +
				"this line on a line of its own in your reply, outside a code block: " +
				"MEDIA:generated-videos/vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa/video.mp4",
			"Video ready",
		},
		{
			"The video vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa asked for in this chat failed: " +
				"OutputVideoSensitiveContentDetected: the video may contain sensitive content. Tell the owner why.",
			"Video failed: OutputVideoSensitiveContentDetected: the video may contain sensitive content",
		},
	} {
		got, ok := shownChatMessage(orchestration.ToolsFull, orchestration.ChatMessage{
			Role: orchestration.ChatSystem, Kind: orchestration.ChatWake, Text: tc.text,
		})
		require.True(t, ok)
		assert.Equal(t, tc.want, got.Text)
	}
}
