package whatsapp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/proto/waE2E"
)

// The owner names a person by their number as people write it; the Channel knows them by WhatsApp's id of it.
func TestAPersonIsNamedByTheirNumber(t *testing.T) {
	t.Parallel()

	for _, who := range []string{"+1 555 010 0002", "1-555-010-0002", "(1) 555.010.0002", "15550100002@s.whatsapp.net"} {
		id, err := PersonOf(who)
		require.NoError(t, err, who)
		assert.Equal(t, "15550100002@s.whatsapp.net", id, who)
		assert.Equal(t, "+15550100002", NumberOf(id))
	}

	for _, who := range []string{"", "someone@example.com", "+1 555", "120363000000000001@g.us"} {
		_, err := PersonOf(who)
		require.Error(t, err, who)
	}

	assert.Equal(t, "+15550100000", NumberOf("15550100000.0:7@s.whatsapp.net"), "a device is its number")
}

// A Bot's Markdown is written in WhatsApp's marks, code left as it is (Hermes' format_message).
func TestABotsMarkdownIsWrittenInWhatsAppsMarks(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "*Plan*\n*bold*, *also*, ~gone~, docs (https://example.com) and `**kept**`\n```\n**kept**\n```",
		formatted("## Plan\n**bold**, __also__, ~~gone~~, [docs](https://example.com) and `**kept**`\n"+
			"```\n**kept**\n```"))
}

// A quoted WhatsApp message's text is read whole from conversation, extended text, media captions, and
// wrappers; media without text is left out (issue #2476).
func TestQuotedTextReadsTextCaptionsAndWrappers(t *testing.T) {
	t.Parallel()

	multi := "Check:\n1. robots.txt\n2. `sitemap.xml`\n```go\nfmt.Println(1)\n```"

	for _, tc := range []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{"nil", nil, ""},
		{"conversation", &waE2E.Message{Conversation: new("How is our SEO?")}, "How is our SEO?"},
		{"extended text whole", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: new(multi)}}, multi},
		{"image caption", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: new("chart")}}, "chart"},
		{"document caption", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: new("report")}}, "report"},
		{"video caption", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: new("demo")}}, "demo"},
		{"ephemeral wrapper", &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{Conversation: new("disappearing")},
		}}, "disappearing"},
		{"view-once wrapper", &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: new("once")}},
		}}, "once"},
		{"view-once v2 wrapper", &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: new("once v2")}},
		}}, "once v2"},
		{"document-with-caption wrapper", &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: new("attached")}},
		}}, "attached"},
		{"image without caption", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, ""},
		{"audio without text", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, ""},
	} {
		assert.Equal(t, tc.want, quotedText(tc.msg), tc.name)
	}
}
