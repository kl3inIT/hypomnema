package whatsapp

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
)

// messageOf reads what the runtime needs of a message, and whether it is one a person sent that has something to
// read: a text, a file, or a voice message. The account's own messages, status updates and channels' posts are
// not (Hermes filters broadcast chats, whatsapp_common.py:258-260), nor reactions, stickers and the protocol's own
// messages, which have nothing to read.
func (c *conn) messageOf(ctx context.Context, e *events.Message) (channels.Message, bool) {
	info, msg := e.Info, e.Message
	if msg == nil || info.IsFromMe || info.ID == "" || info.Chat.Server == types.BroadcastServer ||
		info.Chat.Server == types.NewsletterServer {
		return channels.Message{}, false
	}

	m := channels.Message{ID: info.ID, ChatID: info.Chat.ToNonAD().String(), Direct: !info.IsGroup, FromPerson: true}

	var ci *waE2E.ContextInfo

	switch {
	case msg.GetConversation() != "":
		m.Text = msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		m.Text, ci = msg.GetExtendedTextMessage().GetText(), msg.GetExtendedTextMessage().GetContextInfo()
	case msg.GetImageMessage() != nil:
		img := msg.GetImageMessage()
		m.Text, ci = img.GetCaption(), img.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID, Image: true}}
	case msg.GetDocumentMessage() != nil:
		doc := msg.GetDocumentMessage()
		m.Text, ci = doc.GetCaption(), doc.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID, Name: doc.GetFileName()}}
	case msg.GetVideoMessage() != nil:
		video := msg.GetVideoMessage()
		m.Text, ci = video.GetCaption(), video.GetContextInfo()
		m.Files = []channels.File{{Key: info.ID}}
	case msg.GetAudioMessage().GetPTT():
		// A voice note, heard before the Bot reads it; an audio file is a file.
		m.Voice, ci = info.ID, msg.GetAudioMessage().GetContextInfo()
	case msg.GetAudioMessage() != nil:
		m.Files, ci = []channels.File{{Key: info.ID}}, msg.GetAudioMessage().GetContextInfo()
	default:
		return channels.Message{}, false
	}

	m.IsText = strings.TrimSpace(m.Text) != ""
	m.Sender = c.person(ctx, info.Sender, info.SenderAlt)
	m.SenderIDs = senderIDs(m.Sender, info.Sender, info.SenderAlt)

	for _, raw := range ci.GetMentionedJID() {
		jid, err := types.ParseJID(raw)
		if err != nil || jid.User == "" {
			continue
		}

		// WhatsApp writes a mention in the text as @ and the number, or the LID in a group that hides numbers.
		m.Mentions = append(m.Mentions, channels.Mention{Key: "@" + jid.User, PersonID: c.person(ctx, jid, types.EmptyJID)})
	}

	if ci.GetStanzaID() != "" {
		m.ReplyTo = ci.GetStanzaID()

		if quoted, err := types.ParseJID(ci.GetParticipant()); err == nil && quoted.User != "" {
			m.ReplyToSender = c.person(ctx, quoted, types.EmptyJID)
		}

		m.ReplyToText = quotedText(ci.GetQuotedMessage())

		if f, ok := c.quotedFile(ci, info); ok {
			m.Files = append(m.Files, f)

			if strings.TrimSpace(m.ReplyToText) == "" {
				m.ReplyToText = f.Placeholder()
			}
		}
	}

	c.keep(info.ID, keptMessage{chat: info.Chat.ToNonAD(), sender: info.Sender, msg: msg})

	return m, true
}

// quotedFile is the file the message a reply quotes carries, as one the Bot reads like the reply's own. The quoted
// message is looked up by its id among the kept ones first (Hermes lookupQuotedMedia, bridge_helpers.js:390-417);
// else the media in the reply's own QuotedMessage, which holds its keys, is kept under that id to be downloaded
// from (OpenClaw downloadQuotedInboundMedia, extensions/whatsapp inbound/media.ts:75-105, with the quoted media
// read by extractReplyContext, inbound/extract.ts:380-421). With neither there is no file and the quoted text
// stands alone.
func (c *conn) quotedFile(ci *waE2E.ContextInfo, info types.MessageInfo) (channels.File, bool) {
	id := ci.GetStanzaID()
	if id == "" {
		return channels.File{}, false
	}

	k, found := c.lookup(id)
	if found {
		if f, ok := fileOf(k.msg); ok {
			f.Key, f.Quoted = id, true

			return f, true
		}
	}

	inner := unwrap(ci.GetQuotedMessage())

	f, ok := fileOf(inner)
	if !ok {
		return channels.File{}, false
	}

	if !found {
		k = keptMessage{chat: info.Chat.ToNonAD()}
		if p, err := types.ParseJID(ci.GetParticipant()); err == nil {
			k.sender = p
		}
	}

	k.msg = inner
	c.keep(id, k)

	f.Key, f.Quoted = id, true

	return f, true
}

// fileOf is the file a message carries: an image, a document, a video or an audio file or recording.
func fileOf(msg *waE2E.Message) (channels.File, bool) {
	switch {
	case msg.GetImageMessage() != nil:
		return channels.File{Image: true}, true
	case msg.GetDocumentMessage() != nil:
		return channels.File{Name: msg.GetDocumentMessage().GetFileName()}, true
	case msg.GetVideoMessage() != nil, msg.GetAudioMessage() != nil:
		return channels.File{}, true
	}

	return channels.File{}, false
}

// unwrap is the message inside the wrappers WhatsApp puts around one: disappearing, view-once and a document's
// caption.
func unwrap(msg *waE2E.Message) *waE2E.Message {
	for msg != nil {
		var inner *waE2E.Message

		switch {
		case msg.GetEphemeralMessage().GetMessage() != nil:
			inner = msg.GetEphemeralMessage().GetMessage()
		case msg.GetViewOnceMessage().GetMessage() != nil:
			inner = msg.GetViewOnceMessage().GetMessage()
		case msg.GetViewOnceMessageV2().GetMessage() != nil:
			inner = msg.GetViewOnceMessageV2().GetMessage()
		case msg.GetDocumentWithCaptionMessage().GetMessage() != nil:
			inner = msg.GetDocumentWithCaptionMessage().GetMessage()
		default:
			return msg
		}

		msg = inner
	}

	return nil
}

// quotedText reads the text of a quoted WhatsApp message: conversation, extended text, or a media caption
// (issue #2476; Hermes gateway/relay/ws_transport.py:260, OpenClaw whatsapp inbound replyToBody). The file of
// quoted media is read apart, by quotedFile.
func quotedText(msg *waE2E.Message) string {
	msg = unwrap(msg)

	switch {
	case msg == nil:
		return ""
	case msg.GetConversation() != "":
		return msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetCaption()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetCaption()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetCaption()
	default:
		return ""
	}
}

// person is the id the runtime knows a person by: their number, <digits>@s.whatsapp.net, which the owner names
// people by and which is their direct chat. A person named by a LID is named by the number the message gives
// beside it (whatsmeow's SenderAlt) or the device has learned; else by the LID. The account itself, by its number
// or its LID, is its number, so that a mention or a reply in a group that hides numbers is still one of it
// (OpenClaw compares the bot's identities, on-message.ts:436-439; Hermes its bot ids, whatsapp_common.py:221-238).
func (c *conn) person(ctx context.Context, jid, alt types.JID) string {
	jid, alt = jid.ToNonAD(), alt.ToNonAD()
	pn, lid := c.client.Own()

	if same(jid, pn.ToNonAD()) || same(jid, lid.ToNonAD()) {
		return pn.ToNonAD().String()
	}

	if jid.Server == types.HiddenUserServer {
		if alt.Server == types.DefaultUserServer && alt.User != "" {
			return alt.String()
		}

		if number, err := c.client.PNOf(ctx, jid); err == nil && number.User != "" {
			return number.ToNonAD().String()
		}
	}

	return jid.String()
}

// senderIDs collects any non-empty, non-AD JIDs from jids that differ from
// primary, so group membership matching can check both a sender's normalized
// phone number and their LID (issue #2283).
func senderIDs(primary string, jids ...types.JID) []string {
	var alt []string

	for _, jid := range jids {
		if jid.IsEmpty() {
			continue
		}

		id := jid.ToNonAD().String()
		if id != primary && !slices.Contains(alt, id) {
			alt = append(alt, id)
		}
	}

	return alt
}

// The Markdown a Bot writes, in WhatsApp's own marks: **bold** and __bold__ as *bold*, ~~struck~~ as ~struck~, a
// heading as a bold line and [a link](url) as "a link (url)", code kept as it is. It is Hermes' format_message
// (gateway/platforms/whatsapp_common.py:281-300, MIT), without its italic rule, which needs look-arounds Go's
// regexp has not.
var (
	codeFence    = regexp.MustCompile("(?s)```.*?```")
	codeSpan     = regexp.MustCompile("`[^`\n]+`")
	boldStars    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	boldLines    = regexp.MustCompile(`__(.+?)__`)
	struck       = regexp.MustCompile(`~~(.+?)~~`)
	heading      = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	markdownLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

// formatted is a text in WhatsApp's marks.
func formatted(text string) string {
	var kept []string

	stash := func(re *regexp.Regexp, s string) string {
		return re.ReplaceAllStringFunc(s, func(code string) string {
			kept = append(kept, code)

			return "\x00" + strconv.Itoa(len(kept)-1) + "\x00"
		})
	}

	out := stash(codeSpan, stash(codeFence, text))
	out = boldStars.ReplaceAllString(out, "*$1*")
	out = boldLines.ReplaceAllString(out, "*$1*")
	out = struck.ReplaceAllString(out, "~$1~")
	out = heading.ReplaceAllStringFunc(out, func(line string) string {
		inner := strings.TrimSpace(heading.FindStringSubmatch(line)[1])
		for len(inner) > 1 && strings.HasPrefix(inner, "*") && strings.HasSuffix(inner, "*") {
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
		}

		return "*" + inner + "*"
	})
	out = markdownLink.ReplaceAllString(out, "$1 ($2)")

	for i, code := range kept {
		out = strings.Replace(out, "\x00"+strconv.Itoa(i)+"\x00", code, 1)
	}

	return out
}
