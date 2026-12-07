// Package zalo is ZaloChannel: the Channels of kind zalo (issue #2267), a bot of the Zalo Bot Platform each, made by
// its owner in Zalo Bot Creator and named by its token, beside channels/lark and channels/whatsapp on the same Channel
// and Conn contract. It is never the owner's personal Zalo: that is the Integration zalo (messaging/zalo, zca-js),
// which a Channel neither opens nor changes.
//
// It follows MemoryOS's Zalo bot (docs/increments/completed/mem-263-zalo-bot/design.md) and OpenClaw's
// (extensions/zalo): updates come by webhook at the control plane's public address, with a secret made for each
// opening, else by polling getUpdates (MEM-263, "Transport"); a group is answered only when the owner switched it on
// (MEM-285); Zalo posts a group's message only when it names or quotes the bot, and a name is plain text, @<its
// display name> (MEM-263, "What a real bot showed"), taken out of the question; a reply is plain messages of at most
// 2,000 characters, after typing is shown (MEM-263 "The reply"; OpenClaw monitor.ts ZALO_TEXT_LIMIT); a photo is
// uploaded (Zalo's sendPhoto docs). The runtime's
// rules, keeping a message before it is answered and once by its id among them, are channels'.
package zalo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

const (
	// textLimit is the most characters a message takes: 2,001 are refused (MemoryOS MEM-263; OpenClaw monitor.ts
	// ZALO_TEXT_LIMIT).
	textLimit = 2000
	// typingEvery is how often typing is shown again while the Bot works, typingFor how long at most, and
	// typingTimeout how long one call may take (MemoryOS MEM-263: every four seconds, stopped after 60, a
	// 5-second call, after OpenClaw's typing timeout and GoClaw's typing limit).
	typingEvery   = 4 * time.Second
	typingFor     = 60 * time.Second
	typingTimeout = 5 * time.Second
	// pollFirst and pollMost bound the wait after a poll fails, which doubles; a poll that answers nothing in less
	// than pollQuick is followed after it, so a Zalo that does not hold the poll is not called in a tight loop
	// (MemoryOS MEM-263, "A quick empty poll waits a second").
	pollFirst = time.Second
	pollMost  = 30 * time.Second
	pollQuick = time.Second
	// keptMessages is how many messages' chats a connection remembers, to show typing in them.
	keptMessages = 1000
	// maxPhoto is the largest photo sendPhoto takes uploaded (https://docs.zaloplatforms.com/docs/BOT/apis/sendPhoto).
	maxPhoto = 10 << 20
)

// photoTypes are the images sendPhoto takes.
var photoTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

// Config is what the Zalo Channels need of the control plane.
type Config struct {
	// APIBase is the Bot API's address: DefaultAPIBase but in tests.
	APIBase string
	// PublicURL is the control plane's address as Zalo and people reach it, where a Channel's webhook is and the
	// files its bot links are fetched; empty, a Channel polls and sends no file but a photo.
	PublicURL string
	HTTP      *http.Client
	Logger    *slog.Logger
	// Now is the clock the hosted files expire by; the wall clock when nil.
	Now func() time.Time
}

// ZaloChannel is the Channel of kind zalo.
type ZaloChannel struct {
	cfg   Config
	hooks *hooks
}

var (
	_ channels.Channel    = (*ZaloChannel)(nil)
	_ channels.Downloader = (*conn)(nil)
	_ channels.Closer     = (*conn)(nil)
)

// New returns the Channel of kind zalo.
func New(cfg Config) *ZaloChannel {
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}

	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{}
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	cfg.APIBase = strings.TrimSuffix(cfg.APIBase, "/")
	cfg.PublicURL = strings.TrimSuffix(cfg.PublicURL, "/")

	return &ZaloChannel{cfg: cfg, hooks: newHooks(cfg.Now)}
}

// Register serves the Channels' webhooks and the files their bots link. Neither is behind the owner's sign-in: a
// webhook is checked by its secret, and a file is found by its random token only.
func (c *ZaloChannel) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+EventsPath+"{channel}", c.hooks.ServeEvents)
	mux.HandleFunc("GET "+FilesPath+"{file}", c.hooks.ServeFiles)
}

// Kind is zalo.
func (*ZaloChannel) Kind() channels.Kind { return channelstore.KindZalo }

// Capabilities are a Zalo chat's: plain messages of 2,000 characters, no organization, no buttons, no list of the
// bot's groups, no quoted reply, and ids a person does not see in the app.
func (*ZaloChannel) Capabilities() channels.Capabilities {
	return channels.Capabilities{
		MaxText: textLimit, Platform: "Zalo", TextChoices: true, Unlisted: true, Unquoted: true, SenderIDs: true,
	}
}

// Open makes a Channel's connection with its bot's token; nothing is asked of Zalo until it is used.
func (c *ZaloChannel) Open(_ context.Context, channel channelstore.Channel, secret string) (channels.Conn, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("the Zalo channel has no token")
	}

	return &conn{
		ch: c, name: channel.Name, api: client{base: c.cfg.APIBase, token: secret, http: c.cfg.HTTP},
		names: map[string]string{}, chats: map[string]string{},
	}, nil
}

// conn is one Channel's bot.
type conn struct {
	ch   *ZaloChannel
	name string
	api  client

	mu sync.Mutex
	// me is the bot, read once.
	me botInfo
	// secret is the webhook's, when it listens by one.
	secret string
	// names are the senders' names as their messages gave them, and chats the chat of each message seen, both
	// bounded by keptMessages.
	names map[string]string
	chats map[string]string
}

// bot is the bot, as getMe answered it once.
func (c *conn) bot(ctx context.Context) (botInfo, error) {
	c.mu.Lock()
	me := c.me
	c.mu.Unlock()

	if me.ID != "" {
		return me, nil
	}

	me, err := c.api.getMe(ctx)
	if err != nil {
		return botInfo{}, err
	}

	c.mu.Lock()
	c.me = me
	c.mu.Unlock()

	return me, nil
}

// Self is the bot's id, which getMe answers: a token Zalo refuses fails here.
func (c *conn) Self(ctx context.Context) (string, error) {
	me, err := c.bot(ctx)

	return me.ID, err
}

// Listen reads the bot and opens its updates: a webhook at the control plane's public address with a secret made
// for this opening, else polling, which Zalo allows only with no webhook (MemoryOS MEM-263).
func (c *conn) Listen(ctx context.Context, on channels.Events) error {
	if _, err := c.bot(ctx); err != nil {
		return fmt.Errorf("reading the Zalo bot: %w", err)
	}

	if c.ch.cfg.PublicURL == "" {
		// Zalo answers 400 when no webhook is set (MemoryOS MEM-263), which is what polling needs.
		_ = c.api.deleteWebhook(ctx)

		go c.poll(ctx, on)

		return nil
	}

	secret := c.ch.hooks.listen(c.name, func(u update) { c.deliver(ctx, on, u) })

	if err := c.api.setWebhook(ctx, c.ch.cfg.PublicURL+EventsPath+url.PathEscape(c.name), secret); err != nil {
		c.ch.hooks.close(c.name, secret)

		return fmt.Errorf("setting the Zalo bot's webhook: %w", err)
	}

	c.mu.Lock()
	c.secret = secret
	c.mu.Unlock()

	return nil
}

// Close takes the Channel's webhook off the control plane and Zalo; polling ends with the context Listen was given.
func (c *conn) Close(ctx context.Context) {
	c.mu.Lock()
	secret := c.secret
	c.secret = ""
	c.mu.Unlock()

	if secret != "" {
		c.ch.hooks.close(c.name, secret)
		_ = c.api.deleteWebhook(ctx)
	}
}

// poll takes the bot's updates one at a time until ctx ends. Zalo keeps nothing once it handed an update over, so
// each is given to the Channels, which keep it, before the next poll (MemoryOS MEM-263).
func (c *conn) poll(ctx context.Context, on channels.Events) {
	wait := pollFirst

	for ctx.Err() == nil {
		started := c.ch.cfg.Now()

		u, err := c.api.getUpdates(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			c.ch.cfg.Logger.WarnContext(ctx, "a Zalo channel's poll failed", slog.String("event", "channels.zalo_poll_failed"),
				slog.String("channel", c.name), slog.Any("error", err))
			sleep(ctx, wait)

			wait = min(2*wait, pollMost)

			continue
		}

		wait = pollFirst

		if u.Message == nil {
			if c.ch.cfg.Now().Sub(started) < pollQuick {
				sleep(ctx, pollQuick)
			}

			continue
		}

		c.deliver(ctx, on, u)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// deliver gives an update's message to the Channels.
func (c *conn) deliver(ctx context.Context, on channels.Events, u update) {
	if m, ok := c.messageOf(ctx, u); ok && on.Message != nil {
		on.Message(m)
	}
}

// messageOf is an update's message as the Channels take it. A sticker, a voice message and what Zalo does not
// support carry neither text nor a file, which the Channels say they cannot read; a photo is a file, with its
// caption as its text (OpenClaw and GoClaw read captions).
func (c *conn) messageOf(ctx context.Context, u update) (channels.Message, bool) {
	zm := u.Message
	if zm == nil || zm.MessageID == "" || zm.Chat.ID == "" || zm.From.ID == "" {
		return channels.Message{}, false
	}

	m := channels.Message{
		ID: zm.MessageID, ChatID: zm.Chat.ID, Direct: !strings.EqualFold(zm.Chat.ChatType, "GROUP"),
		Sender: zm.From.ID, FromPerson: !zm.From.IsBot,
	}

	switch u.EventName {
	case "message.text.received":
		m.Text, m.IsText = zm.Text, true
	case "message.image.received":
		m.Text = zm.Caption
		if zm.PhotoURL != "" {
			m.Files = []channels.File{{Key: zm.PhotoURL, Image: true}}
		}
	}

	if !m.Direct {
		m.Mentions = c.mentions(ctx, m.Text)
	}

	if !m.Direct && len(m.Mentions) == 0 {
		// Zalo posts a group's message only when it names the bot or quotes one of the bot's messages, and the
		// update says neither (https://docs.zaloplatforms.com/docs/BOT/best-practices/build-bot-interaction-with-group.md;
		// OpenClaw's monitor.ts has no mention gate for Zalo): one that does not name it quotes it.
		if me, err := c.bot(ctx); err == nil {
			m.ReplyToSender = me.ID
		}
	}

	name := strings.TrimSpace(zm.From.DisplayName)
	if name == "" {
		name = strings.TrimSpace(zm.From.Name)
	}

	c.mu.Lock()
	remember(c.names, m.Sender, name)
	remember(c.chats, m.ID, m.ChatID)
	c.mu.Unlock()

	return m, true
}

// remember keeps a value, forgetting the others once the map holds keptMessages.
func remember(m map[string]string, key, value string) {
	if value == "" {
		return
	}

	if _, ok := m[key]; !ok && len(m) >= keptMessages {
		clear(m)
	}

	m[key] = value
}

// mentions are the bot's mentions in a group's text: Zalo writes one as plain text, @ and the bot's display name,
// with no entity, matched whole whatever its case (MemoryOS MEM-263). Its account name is taken as well.
func (c *conn) mentions(ctx context.Context, text string) []channels.Mention {
	me, err := c.bot(ctx)
	if err != nil {
		return nil
	}

	var out []channels.Mention

	for _, name := range []string{me.name(), strings.TrimSpace(me.AccountName)} {
		if name == "" {
			continue
		}

		for i := 0; i+1+len(name) <= len(text); i++ {
			if text[i] != '@' || !strings.EqualFold(text[i+1:i+1+len(name)], name) {
				continue
			}

			end := i + 1 + len(name)
			if end < len(text) && wordByte(text[end]) {
				continue
			}

			out = append(out, channels.Mention{Key: text[i:end], PersonID: me.ID, Name: me.name()})
		}
	}

	return out
}

// wordByte says a byte goes on a word, so that @Bot is not found in @Bots.
func wordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b >= 0x80
}

// Groups fails: the Bot API lists no group (MemoryOS MEM-285). The Channels do not ask (Capabilities.Unlisted).
func (*conn) Groups(context.Context) ([]channels.Group, error) {
	return nil, errors.New("the Zalo Bot API lists no groups")
}

// Notice sends a line, in messages of at most 2,000 characters.
func (c *conn) Notice(ctx context.Context, chatID, text string) error {
	_, err := c.sendText(ctx, chatID, text)

	return err
}

// sendText sends a text in messages of at most 2,000 characters and answers the last one's id.
func (c *conn) sendText(ctx context.Context, chatID, text string) (string, error) {
	var id string

	for _, part := range channels.Split(text, textLimit) {
		if strings.TrimSpace(part) == "" {
			continue
		}

		var err error
		if id, err = c.api.sendMessage(ctx, chatID, part); err != nil {
			return "", fmt.Errorf("sending a Zalo message: %w", err)
		}
	}

	return id, nil
}

// SendFile sends a file. A JPEG, PNG or WebP image of at most 10 MB is uploaded as a photo (Zalo's sendPhoto); the
// Bot API sends no other file, so any other goes as its name and a link to download it, which works for a day
// (issue #2267) and needs the control plane's public address.
func (c *conn) SendFile(ctx context.Context, chatID string, a channels.Attachment) error {
	name := strings.TrimSpace(a.Name)
	if name == "" {
		name = "file"
	}

	mediaType := http.DetectContentType(a.Data)
	if photoTypes[mediaType] && len(a.Data) <= maxPhoto {
		if err := c.api.sendPhoto(ctx, chatID, name, a.Data); err != nil {
			return fmt.Errorf("sending a photo to Zalo: %w", err)
		}

		return nil
	}

	if c.ch.cfg.PublicURL == "" {
		return errors.New("a Zalo bot sends a file other than an image by a link to the control plane, whose " +
			"public address (HYPOMNEMA_PUBLIC_URL) is not set")
	}

	id := c.ch.hooks.host(name, mediaType, a.Data)
	_, err := c.sendText(ctx, chatID, fmt.Sprintf("📎 %s (%s): %s", name, size(len(a.Data)),
		c.ch.cfg.PublicURL+FilesPath+id))

	return err
}

// size is a file's size as people read it.
func size(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// reply is a reply sent once, when it ends: Zalo edits no message (MemoryOS MEM-263).
type reply struct {
	conn *conn
	chat string
	once sync.Once
}

// OpenReply opens a reply that is sent when it is closed. Zalo quotes no message, so replyTo is not shown.
func (c *conn) OpenReply(_ context.Context, chatID, _, _ string) (channels.Reply, string, error) {
	return &reply{conn: c, chat: chatID}, chatID, nil
}

// Update shows nothing: the reply is sent once, and typing shows meanwhile.
func (*reply) Update(context.Context, string) error { return nil }

// Close sends the reply's final text, once.
func (r *reply) Close(ctx context.Context, text string) error {
	var err error

	r.once.Do(func() { _, err = r.conn.sendText(ctx, r.chat, text) })

	return err
}

// SendQuestion sends a card as a message. The Channels send no question through Zalo (Capabilities.Unquoted), only
// what the owner is told.
func (c *conn) SendQuestion(ctx context.Context, personID string, card channels.Card) (channels.QuestionRef, error) {
	id, err := c.sendText(ctx, personID, cardText(card))
	if err != nil {
		return channels.QuestionRef{}, err
	}

	return channels.QuestionRef{ID: personID + " " + id, MessageID: id}, nil
}

// ReplaceQuestion says how a card ended in a message of its own: Zalo edits no message.
func (c *conn) ReplaceQuestion(ctx context.Context, ref channels.QuestionRef, card channels.Card,
) (channels.QuestionRef, error) {
	chat, _, ok := strings.Cut(ref.ID, " ")
	if !ok {
		return channels.QuestionRef{}, fmt.Errorf("%q names no Zalo message", ref.ID)
	}

	if _, err := c.sendText(ctx, chat, cardText(card)); err != nil {
		return channels.QuestionRef{}, err
	}

	ref.Seq++

	return ref, nil
}

// cardText is a card in a message's words.
func cardText(card channels.Card) string {
	parts := []string{card.Title}

	if strings.TrimSpace(card.Text) != "" {
		parts = append(parts, card.Text)
	}

	for i, b := range card.Buttons {
		parts = append(parts, fmt.Sprintf("%d. %s", i+1, b.Label))
	}

	if card.Note != "" {
		parts = append(parts, card.Note)
	}

	return strings.Join(parts, "\n\n")
}

// Mark shows typing in the message's chat while the Bot works on it, again every four seconds for at most a minute,
// until it is taken off: Zalo has no reactions (MemoryOS MEM-263, acknowledge sends typing). A failure is not marked.
func (c *conn) Mark(ctx context.Context, messageID string, mark channels.Mark) (func(context.Context) error, error) {
	none := func(context.Context) error { return nil }

	c.mu.Lock()
	chat := c.chats[messageID]
	c.mu.Unlock()

	if chat == "" || mark != channels.MarkWorking {
		return none, nil
	}

	if err := c.api.typing(ctx, chat); err != nil {
		return nil, fmt.Errorf("showing typing in Zalo: %w", err)
	}

	stop := make(chan struct{})

	go func() {
		ctx := context.WithoutCancel(ctx)
		every := time.NewTicker(typingEvery)
		defer every.Stop()

		until := time.After(typingFor)

		for {
			select {
			case <-stop:
				return
			case <-until:
				return
			case <-every.C:
				_ = c.api.typing(ctx, chat)
			}
		}
	}()

	var once sync.Once

	return func(context.Context) error {
		once.Do(func() { close(stop) })

		return nil
	}, nil
}

// PersonByEmail finds nobody: Zalo names no one by email (MemoryOS MEM-263).
func (*conn) PersonByEmail(context.Context, string) (string, error) {
	return "", errors.New("a Zalo person is named by their user id, not by email")
}

// NameOf is a person's name as their last message gave it.
func (c *conn) NameOf(_ context.Context, personID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if name := c.names[personID]; name != "" {
		return name, nil
	}

	return "", fmt.Errorf("no message of %s was seen", personID)
}

// Download fetches a photo a message carries from the address Zalo gave, at most limit bytes.
func (c *conn) Download(ctx context.Context, _ string, f channels.File, limit int64) ([]byte, error) {
	u, err := url.Parse(f.Key)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("the photo's address is not a web address")
	}

	ctx, cancel := context.WithTimeout(ctx, 2*requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := c.ch.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading a Zalo photo: %w", withoutAddress(err))
	}
	defer resp.Body.Close() //nolint:errcheck // Read to its end or bounded; nothing to report.

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading a Zalo photo: HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("downloading a Zalo photo: %w", err)
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the photo is more than %d bytes", limit)
	}

	return data, nil
}
