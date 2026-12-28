// Package channels runs the Channels (issues #136, #169 and #404): the
// runtime every kind of messaging service shares. A Channel is a door to one
// Bot: an account at a service and who may talk through it. A person's
// direct message to the account becomes a message of a chat with the
// Channel's Bot, and what the Bot says in that chat is sent back as a reply
// that fills as the text is written. In a group the owner switched on, a
// message that mentions the account is a message of the group's one chat
// with the Bot (issue #246). Each Channel has its own connection; several
// Channels may talk to one Bot (OpenClaw's bindings).
//
// The runtime is shared and each kind's transport is its own, as MemoryOS
// splits its ChannelSupervisor and ChannelInboundService from each
// ChannelAdapter, OpenClaw its channel plugins from routing and DM policy,
// and Hermes its BasePlatformAdapter from the gateway (issue #404): this
// package holds who may talk, taking a message once, groups and mentions,
// /new and /stop, the reply relay and questions; a kind's Channel (Lark's in
// channels/lark) connects, maps its events and sends. Who may talk to a
// Channel is closed by default.
package channels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Store is what the Channels keep (orchestration.Service).
type Store interface {
	Channel(ctx context.Context, name string) (channelstore.Channel, error)
	ListChannels(ctx context.Context) ([]channelstore.Channel, error)
	ChannelLoss(ctx context.Context, channel string) (channelstore.ChannelLoss, error)
	RecordChannelLoss(ctx context.Context, l channelstore.ChannelLoss) (channelstore.ChannelLoss, error)
	MarkChannelLossNotified(ctx context.Context, channel, lossID string) error
	ClearChannelLoss(ctx context.Context, channel string) error
	ChannelPerson(ctx context.Context, channel, personID string) (channelstore.ChannelPerson, error)
	KeepChannelMessage(ctx context.Context, channel, messageID string, payload []byte) (bool, error)
	PendingChannelMessage(ctx context.Context, channel, messageID string) ([]byte, error)
	PendingChannelMessages(ctx context.Context, channel string) ([]string, error)
	FinishChannelMessage(ctx context.Context, channel, messageID string) (bool, error)
	ForgetChannelMessagesBefore(ctx context.Context, before time.Time) error
	ChannelChatFor(ctx context.Context, channel, externalChatID, personID, title string,
	) (channelstore.ChannelChat, error)
	ChannelGroupChatFor(ctx context.Context, channel, externalChatID, title string) (channelstore.ChannelChat, error)
	ChannelChats(ctx context.Context, channel string) ([]channelstore.ChannelChat, error)
	ChannelGroup(ctx context.Context, channel, chatID string) (channelstore.ChannelGroup, error)
	ChannelGroups(ctx context.Context, channel string) ([]channelstore.ChannelGroup, error)
	JoinChannelGroup(ctx context.Context, channel, chatID, name string) error
	JoinChannelGroupFrom(ctx context.Context, channel, chatID, name, messageID string) error
	LeaveChannelGroup(ctx context.Context, channel, chatID string) error
	ListedChannelGroups(ctx context.Context, channel string, listed []channelstore.ChannelGroup,
		readAt time.Time) ([]string, error)
	AskedInChannelGroup(ctx context.Context, channel, chatID string) error
	ResetChannelChat(ctx context.Context, channel, externalChatID, title string, from *orchestration.ChannelMessageRef,
	) (channelstore.ChannelChat, error)
	MarkChannelSent(ctx context.Context, externalChatID string, seq int64) error
	RenameChannelChat(ctx context.Context, channel, oldID, newID string) error
	ListQuestions(ctx context.Context, f orchestration.QuestionFilter) ([]orchestration.Question, error)
	GetQuestion(ctx context.Context, id string) (orchestration.Question, error)
	AnswerQuestion(ctx context.Context, id string, by orchestration.Addressee, a orchestration.Answer,
	) (orchestration.Question, error)
	AnswerQuestionFrom(ctx context.Context, id string, by orchestration.Addressee, a orchestration.Answer,
		from *orchestration.ChannelMessageRef) (orchestration.Question, error)
	ChannelForRun(ctx context.Context, runID string) (string, error)
	RecordQuestionCard(ctx context.Context, c channelstore.QuestionCard) error
	QuestionCardOf(ctx context.Context, questionID string) (channelstore.QuestionCard, error)
	QuestionCardByMessage(ctx context.Context, channel, messageID string) (channelstore.QuestionCard, error)
	OpenQuestionCards(ctx context.Context, channel string) ([]channelstore.QuestionCard, error)
	CloseQuestionCard(ctx context.Context, questionID string, seq int) error
	AddChatMessage(ctx context.Context, chatID string, role orchestration.ChatRole, text string,
	) (orchestration.ChatMessage, error)
	SendOwnerMessage(ctx context.Context, chatID string, m orchestration.NewChatMessage, busy bool,
	) (*orchestration.ChatMessage, *orchestration.QueuedMessage, error)
	ListChatMessages(ctx context.Context, chatID string, after int64, limit int) ([]orchestration.ChatMessage, error)
	ChatQueue(ctx context.Context, chatID string) ([]orchestration.QueuedMessage, error)
	Undelivered(ctx context.Context, chatID string) ([]orchestration.ChatMessage, error)
	ArtifactsBeforeReply(ctx context.Context, chatID string, seq int64) ([]orchestration.ArtifactRef, error)
	ChatToolDisplay(ctx context.Context, chatID string) (orchestration.ToolDisplay, error)
	GetBot(ctx context.Context, id string) (orchestration.Bot, error)
	Subscribe(ctx context.Context) <-chan struct{}
}

// botName is what a person is told a Bot is called: its name, read at each notice since it may change (issue
// #466), or its id when it cannot be read.
func botName(ctx context.Context, store Store, id string) string {
	b, err := store.GetBot(ctx, id)
	if err != nil {
		return id
	}

	return b.Name
}

// Coordinator is the part of the supervisor of the Bots' pi the Channels use.
type Coordinator interface {
	Enabled() bool
	Working(chatID string) bool
	Abort(ctx context.Context, chatID string) error
	Watch(chatID string) (frames <-chan coordinator.Frame, stop func())
}

// / What a Channel says in its own voice. English, as the web client is. To a
// person at the service the Channel's account is "this bot". The notices
// with %s name the Bot of the chat, except noticeOutsider, which names the
// service.
const (
	noticeOwnerOnly = "This bot takes messages from its owner only."
	noticeAllowlist = "This bot takes messages from its owner and the people he added."
	noticeGroups    = "This bot takes messages from its owner and members of its groups."
	noticeOutsider  = "This bot serves members of its %s organization only."
	noticeTextOnly  = "This bot cannot read this kind of message: send text, a voice message, an image or a file."
	noticeNoAnswer  = "%s is not running, so nothing will answer. Your message is kept."
	noticeFailed    = "This message could not be taken. Try again."
	noticeQueued    = "⏳ Queued: %s is still working on the message before."
	noticeNew       = "A new conversation has started."
	noticeStopped   = "Stopped."
	noticeIdle      = "Nothing is running."
	noticeNoReply   = "%s could not answer this. Try again."
	writing         = "…"
)

// The commands a person can type, as OpenClaw, Hermes and MemoryOS have /new
// and Hermes /stop.
const (
	commandNew  = "/new"
	commandStop = "/stop"
	// commandMenu opens what a press of the account's menu says to the Bot:
	// /menu and the item's key (OpenClaw, monitor.account.ts handleBotMenu).
	commandMenu = "/menu"
)

const (
	// forgetAfter is how long a taken message is remembered: a service
	// delivers an event again for hours (Lark's last delivery comes about
	// seven hours after the first).
	forgetAfter = 24 * time.Hour
	// retryEvery is how often the Channels are looked at again, for one that
	// could not connect.
	retryEvery  = 30 * time.Second
	sendTimeout = 30 * time.Second
	// mediaTimeout is how long sending a file may take (OpenClaw
	// extensions/feishu/src/media.ts, FEISHU_MEDIA_HTTP_TIMEOUT_MS).
	mediaTimeout = 2 * time.Minute
)

// Channels runs the Channels: one connection for each.
type Channels struct {
	store    Store
	coord    Coordinator
	registry Registry
	vault    *vault.Service
	logger   *slog.Logger
	now      func() time.Time
	// webURL is the web client's address, for the link under a reply.
	webURL string
	// files reads the Bots' folders, for the files a Bot sends; nil when
	// they cannot be read.
	files Files
	// videos reads the videos the control plane made for a Bot; nil when it makes none.
	videos Videos
	// hearer hears a voice message; nil refuses one (issue #723).
	hearer Hearer
	// look asks Run to look at the Channels now: one was set up or changed.
	look chan struct{}

	mu sync.Mutex
	// conns are the connections that were opened, by their Channel's name;
	// starting the Channels whose connection is being opened, and forgotten
	// those of them removed meanwhile; failures why a Channel's last attempt
	// to connect failed.
	conns     map[string]*conn
	starting  map[string]bool
	forgotten map[string]bool
	failures  map[string]string
	// inbox is where the owner is told of a Channel the service ended; nil tells nobody.
	inbox Inbox
}

// Inbox is the owner's Inbox, where a Channel that the service ended is told once (orchestration's
// inboxstore.Store, as a deactivated workspace is told).
type Inbox interface {
	TellAccount(ctx context.Context, n inboxstore.AccountNotice) (inboxstore.Todo, bool, error)
}

// WithInbox sets where the owner is told of a Channel the service logged out, banned or replaced.
func (c *Channels) WithInbox(inbox Inbox) *Channels {
	c.inbox = inbox

	return c
}

// conn is one Channel's connection and the chats it answers in.
type conn struct {
	all *Channels
	// name is the Channel's; appID the account the connection was opened as.
	name  string
	appID string
	// channel is the Channel as it was when the connection was made; gone says the service ended the connection.
	channel channelstore.Channel
	gone    bool
	conn    Conn
	// cancel ends what the connection runs, once a Closer is closed (Forget).
	cancel context.CancelFunc
	// caps are what the Channel's kind can do.
	caps Capabilities

	mu      sync.Mutex
	relays  map[string]*relay
	retired map[string]*relay
	// selfID is the account's own id, read once it is first needed.
	selfID string
	// turns let one message of each group at a time choose its chat.
	turns map[string]*sync.Mutex
	// handling are the messages being handled, so that one is handled by one
	// goroutine at a time: the one it came to, or the one that drains those a
	// restart left.
	handling map[string]bool
	// keepFailed remembers message ids for which a keep-failure notice was
	// already sent, so redeliveries do not repeat the notice (issue #1704).
	keepFailed map[string]bool
	// sem bounds concurrent message handlers per Channel (issue #1704).
	sem chan struct{}
	// history is what each group said that the bot did not answer, kept as
	// context for its next answer there (history.go); lastLine numbers them.
	history  map[string][]contextLine
	lastLine int64
}

// WithWebURL sets the web client's address; a reply then ends with a link to
// its chat there (MemoryOS's "Continue in MemoryOS", after Dust).
func (c *Channels) WithWebURL(url string) *Channels {
	c.webURL = strings.TrimSuffix(url, "/")

	return c
}

// WithFiles sets how the Bots' folders are read, for the files a Bot sends
// into its chat at the service (issue #312). Without it a file a Bot asks to send is
// refused.
func (c *Channels) WithFiles(files Files) *Channels {
	c.files = files

	return c
}

// WithVideos sets how the videos the control plane made are read, for a Bot that sends one into its chat (issue
// #2474, row 6).
func (c *Channels) WithVideos(videos Videos) *Channels {
	c.videos = videos

	return c
}

// Hearer turns a voice message's recording into what the Bot reads of it
// (issue #723): its transcript, recorded on the chat's gateway key, or why
// there is none. err, when set, is why the recording could not be read, and
// the Hearer says only that the message could not be heard.
type Hearer interface {
	Hear(ctx context.Context, chatID string, recording []byte, err error) string
}

// MaxVoiceBytes bounds a voice message's recording: the speech service's
// own bound (speech.MaxAudioBytes).
const MaxVoiceBytes = 128 << 20

// WithHearer sets how a voice message is heard, as Hermes and OpenClaw
// transcribe one before the turn (gateway/config.py:635;
// src/media-understanding/audio-preflight.ts). Without it a voice message is
// refused as any message that is not text is.
func (c *Channels) WithHearer(h Hearer) *Channels {
	c.hearer = h

	return c
}

// WithClock sets the clock that decides when a group's conversation is over;
// the wall clock by default.
func (c *Channels) WithClock(clock platform.Clock) *Channels {
	c.now = clock.Now

	return c
}

// New returns the Channels' runner. registry finds each Channel's kind, and
// the vault holds each account's secret, which is opened to connect.
func New(store Store, coord Coordinator, registry Registry, secrets *vault.Service, logger *slog.Logger) *Channels {
	return &Channels{
		store: store, coord: coord, registry: registry, vault: secrets, logger: logger, now: time.Now,
		look: make(chan struct{}, 1), conns: map[string]*conn{}, starting: map[string]bool{},
		forgotten: map[string]bool{},
		failures:  map[string]string{},
	}
}

// Capabilities are what the chats of a kind can do; an error when no Channel
// of that kind is registered.
func (c *Channels) Capabilities(kind Kind) (Capabilities, error) {
	ch, err := c.registry.Lookup(kind)
	if err != nil {
		return Capabilities{}, err
	}

	return ch.Capabilities(), nil
}

// Connect makes a Channel's connection with its account's secret, through
// the Channel of its kind. It is not listened to.
func (c *Channels) Connect(ctx context.Context, channel channelstore.Channel, secret string) (Conn, error) {
	kind, err := c.registry.Lookup(channel.Kind)
	if err != nil {
		return nil, err
	}

	return kind.Open(ctx, channel, secret)
}

// Open makes a Channel's connection from what the owner set up: its
// account's secret is opened from the vault for this call only.
func (c *Channels) Open(ctx context.Context, channel channelstore.Channel) (Conn, error) {
	if _, err := c.registry.Lookup(channel.Kind); err != nil {
		return nil, err
	}

	// A kind whose account keeps its keys elsewhere (WhatsApp's sessions file, issue #2153) has no secret in the
	// vault.
	if channel.Secret == "" {
		return c.Connect(ctx, channel, "")
	}

	opened, err := c.vault.Open(ctx, channel.Secret)
	if err != nil {
		return nil, fmt.Errorf("opening the secret of channel %s: %w", channel.Name, err)
	}

	return c.Connect(ctx, channel, opened.Payload[vault.KeyValue])
}

// State is whether a Channel is connected.
type State struct {
	// Connected says the connection was opened and, when the kind can tell, its account is still logged in; AppID is the account it was
	// opened as, which a later change of the Channel's account does not
	// replace until the control plane starts again.
	Connected bool
	AppID     string
	// LastError is why the last attempt to connect failed.
	LastError string
}

// State returns a Channel's state.
func (c *Channels) State(channel string) State {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cn := c.conns[channel]; cn != nil {
		if login, ok := cn.conn.(LoginChecker); ok && !login.LoggedIn() {
			return State{AppID: cn.appID, LastError: "the account is not logged in at the service"}
		}

		return State{Connected: true, AppID: cn.appID}
	}

	return State{LastError: c.failures[channel]}
}

// Look has Run look at the Channels now, so that one the owner just set up
// or switched on connects at once.
func (c *Channels) Look() {
	select {
	case c.look <- struct{}{}:
	default:
	}
}

// Run connects each Channel that is set up and switched on, and keeps them.
// The Channels are looked at again when one is set (Look) and every half
// minute, so a new Channel needs no restart and one that could not connect
// is tried again (MemoryOS, ChannelSupervisor). A connection once opened
// stays until the process ends, as Lark's SDK cannot close one, unless it is
// a Closer whose Channel is removed (Forget): a Channel that is switched off
// or removed takes no message, and another account is used from the next
// start.
func (c *Channels) Run(ctx context.Context) error {
	retry := time.NewTicker(retryEvery)
	defer retry.Stop()

	forget := time.NewTicker(time.Hour)
	defer forget.Stop()

	for {
		c.connect(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-c.look:
		case <-retry.C:
		case <-forget.C:
			if err := c.store.ForgetChannelMessagesBefore(ctx, c.now().Add(-forgetAfter)); err != nil {
				c.logger.WarnContext(ctx, "old channel messages were not forgotten",
					slog.String("event", "channels.forget_failed"), slog.Any("error", err))
			}
		}
	}
}

// connect opens the connection of every Channel that is on and has none.
// Each is opened on its own goroutine: one that its service keeps waiting
// does not hold the others back.
func (c *Channels) connect(ctx context.Context) {
	channels, err := c.store.ListChannels(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.logger.WarnContext(ctx, "the channels were not read", slog.String("event", "channels.channels_failed"),
				slog.Any("error", err))
		}

		return
	}

	for _, ch := range channels {
		if !ch.Enabled {
			continue
		}

		c.mu.Lock()
		busy := c.conns[ch.Name] != nil || c.starting[ch.Name]
		c.mu.Unlock()

		if busy || c.lossHolds(ctx, ch) {
			continue
		}

		c.mu.Lock()
		if c.conns[ch.Name] == nil && !c.starting[ch.Name] {
			c.starting[ch.Name] = true

			go c.start(ctx, ch)
		}
		c.mu.Unlock()
	}
}

// lossHolds says a Channel has a stored loss that keeps it from connecting, and tells the owner again when the
// earlier notice failed. A loss of another device, or a timed ban that is over, is cleared.
func (c *Channels) lossHolds(ctx context.Context, ch channelstore.Channel) bool {
	loss, err := c.store.ChannelLoss(ctx, ch.Name)
	if errors.Is(err, orchestration.ErrNotFound) {
		return false
	}

	if err != nil {
		if ctx.Err() == nil {
			c.logger.WarnContext(ctx, "a channel's loss was not read",
				slog.String("event", "channels.loss_read_failed"), slog.String("channel", ch.Name),
				slog.Any("error", err))
		}

		return true
	}

	if loss.Device != ch.AppID || (loss.ExpiresAt != nil && !c.now().Before(*loss.ExpiresAt)) {
		if err := c.store.ClearChannelLoss(ctx, ch.Name); err != nil {
			c.logger.WarnContext(ctx, "a channel's loss was not cleared",
				slog.String("event", "channels.loss_clear_failed"), slog.String("channel", ch.Name),
				slog.Any("error", err))

			return true
		}

		return false
	}

	c.mu.Lock()
	c.failures[ch.Name] = loss.Why + " " + loss.Do
	c.mu.Unlock()

	c.notifyLoss(ctx, ch, loss)

	return true
}

// start opens one Channel's connection. A Channel whose kind is not
// registered does not connect, and says why.
func (c *Channels) start(ctx context.Context, ch channelstore.Channel) {
	ctx, stop := context.WithCancel(ctx)
	cn := &conn{
		all: c, name: ch.Name, appID: ch.AppID, channel: ch, cancel: stop, relays: map[string]*relay{},
		retired: map[string]*relay{}, turns: map[string]*sync.Mutex{}, handling: map[string]bool{},
		keepFailed: map[string]bool{}, sem: make(chan struct{}, maxHandling), history: map[string][]contextLine{},
	}

	caps, err := c.Capabilities(ch.Kind)
	if err == nil {
		cn.caps = caps
		cn.conn, err = c.Open(ctx, ch)
	}

	var (
		pending    []string
		pendingErr error
	)

	if err == nil {
		// Snapshot messages left pending by a prior run before Listen starts taking live
		// ones, so drain cannot race accept for a live message and lose its chatID.
		pending, pendingErr = c.store.PendingChannelMessages(ctx, ch.Name)
		err = cn.conn.Listen(ctx, Events{
			Message: func(m Message) { cn.take(ctx, m) },
			Press:   func(p Press) string { return cn.press(ctx, p) },
			Menu:    func(p MenuPress) { cn.menu(ctx, p) },
			Joined:  func(g Group) { go cn.joined(ctx, g) },
			Left:    func(chatID string) { go cn.left(ctx, chatID) },
			Lost:    func(l Loss) { cn.lost(ctx, l) },
		})
	}

	if errors.Is(err, ErrUnlinked) {
		cn.lost(ctx, Loss{
			Kind: lossUnlinked, Why: "The service no longer holds this account's keys: it was logged out.", Do: linkAgain,
		})
		c.mu.Lock()
		delete(c.starting, ch.Name)
		c.mu.Unlock()
		stop()

		return
	}

	c.mu.Lock()
	forgotten := c.forgotten[ch.Name]
	delete(c.forgotten, ch.Name)

	if err == nil && forgotten {
		if closer, ok := cn.conn.(Closer); ok {
			c.mu.Unlock()
			closer.Close(ctx)
			stop()

			c.mu.Lock()
			delete(c.starting, ch.Name)
			delete(c.forgotten, ch.Name)
			c.mu.Unlock()

			c.Look()

			return
		}
	}

	delete(c.starting, ch.Name)

	if err == nil && cn.gone {
		c.mu.Unlock()

		return
	}

	if err != nil {
		c.failures[ch.Name] = err.Error()
		c.mu.Unlock()
		stop()
		c.logger.WarnContext(ctx, "a channel did not connect", slog.String("event", "channels.connect_failed"),
			slog.String("channel", ch.Name), slog.String("kind", string(ch.Kind)), slog.Any("error", err))

		return
	}

	c.conns[ch.Name] = cn
	delete(c.failures, ch.Name)
	c.mu.Unlock()

	c.logger.InfoContext(ctx, "a channel is connected", slog.String("event", "channels.connected"),
		slog.String("channel", ch.Name), slog.String("kind", string(ch.Kind)), slog.String("app_id", ch.AppID))

	if cur, err := c.store.Channel(ctx, ch.Name); err == nil {
		ch = cur
	}

	bot := ch.Bot
	if bot == "" {
		bot = orchestration.DefaultBotID
	}

	chats, err := c.store.ChannelChats(ctx, ch.Name)
	if err != nil {
		c.logger.WarnContext(ctx, "a channel's chats were not read", slog.String("event", "channels.chats_failed"),
			slog.String("channel", ch.Name), slog.Any("error", err))
	}

	cn.mu.Lock()
	for _, chat := range chats {
		// Skip chats of an earlier Bot (issue #2429) and any chat a message
		// arriving during connect already started a relay for.
		if chat.Bot != bot || cn.relays[chat.ExternalChatID] != nil {
			continue
		}

		cn.relayLocked(ctx, chat)
	}
	cn.mu.Unlock()

	go cn.questions(ctx)

	if !cn.caps.Unlisted {
		go cn.roster(ctx)
	}

	if pendingErr != nil {
		if ctx.Err() == nil {
			c.logger.WarnContext(ctx, "a channel's pending messages were not read",
				slog.String("event", "channels.drain_failed"), slog.String("channel", ch.Name),
				slog.Any("error", pendingErr))
		}
	} else if len(pending) > 0 {
		go cn.drain(ctx, pending)
	}
}

const (
	lossUnlinked = "unlinked"
	linkAgain    = "Link it again: open the Channel and scan a new code."
)

// lost ends a connection the service ended for good: its loss is stored beside the Channel, so the hold survives
// a restart, the Channel says why it is down, and the owner is told once in his Inbox for that loss. The same loss
// reported twice, as whatsmeow may, keeps its stored loss id and is one notice.
func (cn *conn) lost(ctx context.Context, l Loss) {
	c := cn.all

	c.mu.Lock()
	if cn.gone {
		c.mu.Unlock()

		return
	}

	cn.gone = true
	c.mu.Unlock()

	dctx := context.WithoutCancel(ctx)
	ch := cn.channel
	if cur, err := c.store.Channel(dctx, cn.name); err == nil {
		if cur.AppID != cn.appID {
			// The Channel now uses another device (linked again): this old connection's loss is not its hold.
			c.mu.Lock()
			if c.conns[cn.name] == cn {
				delete(c.conns, cn.name)
			}
			c.mu.Unlock()

			cn.cancel()

			return
		}

		// The owner may have changed the Channel while it was connected: the notice names its current Bot, and a
		// settings edit leaves the loss as it is.
		ch = cur
	} else if errors.Is(err, orchestration.ErrNotFound) {
		// The Channel was removed while this connection was live: there is no loss to hold or tell.
		c.mu.Lock()
		if c.conns[cn.name] == cn {
			delete(c.conns, cn.name)
		}
		c.mu.Unlock()

		cn.cancel()

		return
	}

	var expiresAt *time.Time
	if l.Expire > 0 {
		t := c.now().Add(l.Expire)
		expiresAt = &t
	}

	loss, err := c.store.RecordChannelLoss(dctx, channelstore.ChannelLoss{
		Channel: ch.Name, Device: cn.appID, Kind: l.Kind, Why: l.Why, Do: l.Do, ExpiresAt: expiresAt,
	})
	if err != nil {
		c.logger.WarnContext(dctx, "a channel's loss was not recorded",
			slog.String("event", "channels.loss_record_failed"), slog.String("channel", cn.name),
			slog.Any("error", err))
	}

	c.mu.Lock()
	if c.conns[cn.name] == cn {
		delete(c.conns, cn.name)
	}
	c.failures[cn.name] = l.Why + " " + l.Do
	c.mu.Unlock()

	cn.cancel()

	c.logger.WarnContext(dctx, "a channel's connection was ended by the service",
		slog.String("event", "channels.connection_lost"), slog.String("channel", cn.name),
		slog.String("kind", string(cn.channel.Kind)), slog.String("loss", l.Kind), slog.String("why", l.Why))

	if err == nil {
		c.notifyLoss(dctx, ch, loss)
	}
}

// notifyLoss tells the owner of a stored loss, once for its loss id: a settings edit, a retry or a restart is the
// same notice. A later loss has a new id and is a new notice. A failed write to the Inbox leaves the loss
// unnotified so the next look tries it again.
func (c *Channels) notifyLoss(ctx context.Context, ch channelstore.Channel, loss channelstore.ChannelLoss) {
	if c.inbox == nil || loss.Notified {
		return
	}

	ctx = context.WithoutCancel(ctx)
	bot := botName(ctx, c.store, ch.Bot)

	_, _, err := c.inbox.TellAccount(ctx, inboxstore.AccountNotice{
		Key:    fmt.Sprintf("channel:%s:%s:%s", loss.Channel, loss.Device, loss.LossID),
		Source: "channel:" + loss.Channel,
		Title:  fmt.Sprintf("%s channel %s is down", kindTitle(ch.Kind), loss.Channel),
		Notes:  fmt.Sprintf("Channel %s (Bot %s): %s %s", loss.Channel, bot, loss.Why, loss.Do),
		Quote:  loss.Why,
	})
	if err != nil {
		c.logger.WarnContext(ctx, "the owner was not told of a channel the service ended",
			slog.String("event", "channels.loss_notice_failed"), slog.String("channel", loss.Channel),
			slog.Any("error", err))

		return
	}

	if err := c.store.MarkChannelLossNotified(ctx, loss.Channel, loss.LossID); err != nil {
		c.logger.WarnContext(ctx, "a channel's loss was not marked told",
			slog.String("event", "channels.loss_notified_failed"), slog.String("channel", loss.Channel),
			slog.Any("error", err))
	}
}

func kindTitle(k channelstore.ChannelKind) string {
	if k == channelstore.KindWhatsApp {
		return "WhatsApp"
	}

	return string(k)
}

// Forget closes a removed Channel's connection when it is a Closer, and
// forgets it, so that a Channel set up again with its name connects anew.
// A connection still being opened is closed once it is open.
func (c *Channels) Forget(ctx context.Context, channel string) {
	c.mu.Lock()
	if c.starting[channel] {
		c.forgotten[channel] = true
	}

	cn := c.conns[channel]

	closer, ok := Closer(nil), false
	if cn != nil {
		closer, ok = cn.conn.(Closer)
	}

	if ok {
		delete(c.conns, channel)
	}
	c.mu.Unlock()

	if ok {
		closer.Close(ctx)
		cn.cancel()
	}
}

// TellOwner sends the owner a card through every Channel of a Bot that is on
// and connected: what a Routine of the Bot has to tell him when nobody is in
// a chat (issue #211; OpenClaw sends a failure alert to the job's owner). A
// Channel through which he already reads the chat named is left out, so he
// is told once.
func (c *Channels) TellOwner(ctx context.Context, bot, chatID, title, text string) {
	channels, err := c.store.ListChannels(ctx)
	if err != nil {
		c.logger.WarnContext(ctx, "the channels were not read", slog.String("event", "channels.channels_failed"),
			slog.Any("error", err))

		return
	}

	for _, ch := range channels {
		c.mu.Lock()
		cn := c.conns[ch.Name]
		c.mu.Unlock()

		if ch.Bot != bot || !ch.Enabled || cn == nil || ch.OwnerID == "" || cn.reads(ctx, chatID) {
			continue
		}

		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		_, err := cn.conn.SendQuestion(sendCtx, ch.OwnerID, Card{Title: title, Tone: ToneAlert, Text: text})

		cancel()

		if err != nil {
			c.logger.WarnContext(ctx, "the owner was not told", slog.String("event", "channels.notice_failed"),
				slog.String("channel", ch.Name), slog.Any("error", err))
		}
	}
}

// reads reports whether a chat is one of the Channel's: what is said in it
// reaches the service already.
func (cn *conn) reads(ctx context.Context, chatID string) bool {
	if chatID == "" {
		return false
	}

	chats, err := cn.all.store.ChannelChats(ctx, cn.name)
	if err != nil {
		return false
	}

	return slices.ContainsFunc(chats, func(c channelstore.ChannelChat) bool { return c.ChatID == chatID })
}
