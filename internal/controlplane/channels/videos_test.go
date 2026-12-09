package channels_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// generated are the videos the control plane made, by the MEDIA reference of each and the Bot that asked for it.
type generated map[string]struct {
	bot  string
	data []byte
}

func (g generated) Video(_ context.Context, bot, asked string, limit int64) (channels.Attachment, string, bool) {
	if !strings.HasPrefix(asked, "generated-videos/") {
		return channels.Attachment{}, "", false
	}

	v, ok := g[asked]

	switch {
	case !ok || v.bot != bot:
		return channels.Attachment{}, "it is not there", true
	case int64(len(v.data)) > limit:
		return channels.Attachment{}, "it is too large", true
	}

	return channels.Attachment{Name: strings.Split(asked, "/")[1] + ".mp4", Data: v.data}, "", true
}

// Scenario: issue #2474, row 6: the chat was woken with a video the control plane made, and the Bot sends it with
// the MEDIA line it was given. The video's bytes reach the Channel's sender as a file after the reply's text, as a
// file of the Bot's folder does; another Bot's video is not sent, and the chat is told why; a file of the folder
// is still sent.
func TestTheBotSendsAGeneratedVideoIntoTheChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	mp4 := []byte("\x00\x00\x00\x18ftypmp42 the video")
	w.channels.WithVideos(generated{
		"generated-videos/vgen_1/video.mp4": {bot: orchestration.DefaultBotID, data: mp4},
		"generated-videos/vgen_2/video.mp4": {bot: "other", data: []byte("another Bot's")},
	})
	w.setUp(channelstore.ChannelOwner)
	w.bots.put(t, orchestration.DefaultBotID, "notes.txt", []byte("notes"))

	w.lark.say(direct("om_1", ownerDM, ownerID, "make me a video of a cat surfing"))
	chat := w.chatOf(ownerDM)

	w.answer(chat, "Here is the cat.\n", "MEDIA:generated-videos/vgen_1/video.mp4\n",
		"MEDIA:generated-videos/vgen_2/video.mp4\nMEDIA:notes.txt\n")

	require.Eventually(t, func() bool { return len(w.lark.noticed()) == 1 && len(w.lark.sentFiles()) == 2 },
		eventual, tick)
	assert.Equal(t, []string{ownerDM + ": Here is the cat."}, w.lark.sent())
	assert.Equal(t, []string{ownerDM + ": vgen_1.mp4", ownerDM + ": notes.txt"}, w.lark.sentFiles())
	assert.Equal(t, mp4, w.lark.bytes["vgen_1.mp4"])
	assert.Equal(t, []string{ownerDM + ": video.mp4 was not sent: it is not there."}, w.lark.noticed())
}
