package channels

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

const (
	// updateEvery is the least time between two updates of a reply: Lark
	// allows five a second on one card (MemoryOS, from Lark's limits).
	updateEvery = 500 * time.Millisecond
	// closeAfter is how long a reply waits for its kept message once the
	// Bot stopped working, before it is closed with what was shown.
	closeAfter = 5 * time.Second
	// statusPreview is how much of a tool's arguments its status line shows.
	statusPreview = 60
)

// relayFor returns the relay for chat, recording waitID (when non-empty) as
// waiting for a reply before releasing cn.mu, and says whether a newly started
// retired relay must be retired once deliver finishes. A concurrent message
// that resolved an earlier chat before a Bot change or /new cannot swap the
// active relay back to the old chat; instead it reuses any retired relay still
// draining that chat, or starts a retired one that exits once its own turn
// finishes (issue #2429).
func (cn *conn) relayFor(ctx context.Context, chat channelstore.ChannelChat, waitID string) (*relay, bool) {
	for {
		cn.mu.Lock()
		r, running := cn.relays[chat.ExternalChatID]
		if !running {
			r = cn.relayLocked(ctx, chat)
			if waitID != "" {
				r.awaits(waitID)
			}
			cn.mu.Unlock()

			return r, false
		}

		if r.chat.ChatID == chat.ChatID {
			if waitID != "" {
				r.awaits(waitID)
			}
			cn.mu.Unlock()

			return r, false
		}
		cn.mu.Unlock()

		current, ok := cn.currentChatID(ctx, chat.ExternalChatID)

		var staleSent int64
		if ok && current != chat.ChatID {
			staleSent = cn.latestSeq(ctx, chat)
		}

		cn.mu.Lock()
		if cur, still := cn.relays[chat.ExternalChatID]; still && cur != r {
			cn.mu.Unlock()

			continue
		}

		if ok && current != chat.ChatID {
			if existing := cn.retired[chat.ChatID]; existing != nil {
				if waitID != "" {
					existing.awaits(waitID)
				}
				cn.mu.Unlock()

				return existing, false
			}

			stale := &relay{
				all: cn.all, cn: cn, conn: cn.conn, chat: chat, sent: staleSent,
				retireCh: make(chan struct{}),
			}
			stale.retired.Store(true)
			if waitID != "" {
				stale.awaits(waitID)
			}

			cn.retired[chat.ChatID] = stale
			cn.mu.Unlock()

			go stale.run(ctx)

			return stale, true
		}

		next := cn.relayLocked(ctx, chat)
		if waitID != "" {
			next.awaits(waitID)
		}
		cn.mu.Unlock()

		return next, false
	}
}

func (cn *conn) latestSeq(ctx context.Context, chat channelstore.ChannelChat) int64 {
	sent := chat.SentSeq
	for {
		msgs, err := cn.all.store.ListChatMessages(ctx, chat.ChatID, sent, orchestration.ChatPageDefault)
		if err != nil || len(msgs) == 0 {
			return sent
		}

		sent = msgs[len(msgs)-1].Seq
	}
}

func (cn *conn) currentChatID(ctx context.Context, externalChatID string) (string, bool) {
	chats, err := cn.all.store.ChannelChats(ctx, cn.name)
	if err != nil {
		return "", false
	}

	for _, c := range chats {
		if c.ExternalChatID == externalChatID {
			return c.ChatID, true
		}
	}

	return "", false
}

// relayLocked starts sending a chat's replies to its chat at the service,
// once per chat, retiring any relay watching an earlier chat (e.g. after a
// Channel's Bot changed or /new, issues #2423 and #2429), and returns what
// sends them.
func (cn *conn) relayLocked(ctx context.Context, chat channelstore.ChannelChat) *relay {
	if r, running := cn.relays[chat.ExternalChatID]; running {
		if r.chat.ChatID == chat.ChatID {
			return r
		}

		r.retire()
		delete(cn.relays, chat.ExternalChatID)
		cn.retired[r.chat.ChatID] = r
	}

	r := &relay{
		all: cn.all, cn: cn, conn: cn.conn, chat: chat, sent: chat.SentSeq,
		retireCh: make(chan struct{}),
	}
	cn.relays[chat.ExternalChatID] = r

	go r.run(ctx)

	return r
}

// relay sends what the Bot says in one chat to its chat at the service. The
// text as it is written comes from the supervisor's live frames and fills a
// reply; the kept message that follows is what the reply ends as, so a frame
// that was lost changes nothing (the web client is put right the same way).
type relay struct {
	all  *Channels
	cn   *conn
	conn Conn
	chat channelstore.ChannelChat
	// retireCh is closed when a newer chat replaced this relay; an idle relay
	// exits at once, while one mid-turn finishes its in-flight reply and
	// settles its marks first, without updating the Channel's current mapping.
	retireCh   chan struct{}
	retireOnce sync.Once
	retired    atomic.Bool
	// sent is the last kept message that was sent.
	sent int64
	// frames is the Bot's live frames of the chat.
	frames <-chan coordinator.Frame

	// The reply being written, the text the Bot wrote, what a tool that runs
	// is doing, what the reply shows and when it was last updated.
	reply   Reply
	text    strings.Builder
	status  string
	shown   string
	updated time.Time
	// openedAfter is the chat's last kept message when the reply was opened: a turn that ended later opened it.
	openedAfter int64
	// unasked says the turn whose tool last started is one no person asked for.
	unasked bool

	mu sync.Mutex
	// waiting are the person's messages that have no reply yet, with what
	// takes off the mark that says the Bot works on each.
	waiting []waiting
}

// stopped closes the reply of a turn the person stopped: with the text it had
// and a line that says so. With no reply and no text the notice that answered
// /stop has said it.
func (r *relay) stopped(ctx context.Context, text string) {
	text = strings.TrimSpace(text)

	switch {
	case text != "":
		text += "\n\n" + noticeStopped
	case r.reply != nil:
		text = noticeStopped
	}

	r.finish(ctx, text)
}

// retire tells a replaced relay to exit once any in-flight reply has closed
// and its working marks have been settled (issue #2429).
func (r *relay) retire() {
	r.retireOnce.Do(func() {
		r.retired.Store(true)
		close(r.retireCh)
	})
}

// inFlight reports whether this relay still has an open reply, buffered live
// text, an unanswered message with its working mark, or a running turn.
func (r *relay) inFlight() bool {
	if r.reply != nil || strings.TrimSpace(r.text.String()) != "" {
		return true
	}

	r.mu.Lock()
	waiting := len(r.waiting) > 0
	r.mu.Unlock()

	return waiting || r.all.coord.Working(r.chat.ChatID)
}

func (r *relay) run(ctx context.Context) {
	frames, stop := r.all.coord.Watch(r.chat.ChatID)
	defer stop()
	defer r.untrackRetired()

	r.frames = frames

	wake := r.all.store.Subscribe(ctx)
	retire := r.retireCh

	var closing <-chan time.Time

	r.kept(ctx)

	for {
		if retire == nil && r.tryExitRetired() {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-retire:
			retire = nil
			r.kept(ctx)
		case f := <-frames:
			if r.frame(ctx, f) {
				closing = time.After(closeAfter)
			}
		case <-wake:
			r.kept(ctx)
		case <-closing:
			closing = nil

			// A new turn began meanwhile: what is open and waits is its own. The wait goes on, since kept may
			// have read that turn's end.
			if r.all.coord.Working(r.chat.ChatID) {
				closing = time.After(closeAfter)

				continue
			}

			// The Bot stopped and kept no reply: what was written stays, and nothing waits any more.
			r.finish(ctx, r.text.String())
			r.settle(ctx, false)

			if retire == nil {
				return
			}
		}
	}
}

func (r *relay) tryExitRetired() bool {
	r.cn.mu.Lock()
	defer r.cn.mu.Unlock()

	if r.inFlight() {
		return false
	}

	if r.cn.retired[r.chat.ChatID] == r {
		delete(r.cn.retired, r.chat.ChatID)
	}

	return true
}

func (r *relay) untrackRetired() {
	r.cn.mu.Lock()
	if r.cn.retired[r.chat.ChatID] == r {
		delete(r.cn.retired, r.chat.ChatID)
	}
	r.cn.mu.Unlock()
}

// frame handles one live frame and says whether the Bot stopped, so
// that a reply still open is closed soon if no kept one comes.
func (r *relay) frame(ctx context.Context, f coordinator.Frame) bool {
	data, _ := f.Data.(map[string]any)

	switch f.Event {
	case coordinator.FrameReset:
		// A new reply begins. The coordinator keeps a reply before it begins the next one, so the reply being
		// written ends with its kept message and what goes under it (its artifacts), not with what was written:
		// ended so, the kept reply would come again as a reply of its own (#443). A reply that shows only what a
		// tool did is kept for the next one.
		if strings.TrimSpace(r.text.String()) != "" {
			r.keep(ctx)
		}

		if strings.TrimSpace(r.text.String()) != "" {
			r.finish(ctx, r.text.String())
		}

		r.status = ""
	case coordinator.FrameDelta:
		if data["kind"] == "text" {
			added, _ := data["delta"].(string)
			r.text.WriteString(added)
			r.show(ctx, false, "")
		}
	case coordinator.FrameTool:
		// What a tool that runs is doing, under the text, as Hermes and OpenClaw show progress, as much as the Bot's
		// tool display shows (issue #441): nothing when off, its name when on, the start of its arguments when full.
		// A setting that cannot be read shows nothing.
		display, err := r.all.store.ChatToolDisplay(ctx, r.chat.ChatID)
		if err != nil {
			display = orchestration.ToolsOff
		}

		shown, ok := coordinator.ShownFrame(display, f)
		if !ok {
			return false
		}

		data, _ = shown.Data.(map[string]any)
		r.status = ""
		if data["phase"] == "start" {
			r.status = statusOf(data)
			r.unasked = data["unasked"] == true
		}

		id, _ := data["id"].(string)
		r.show(ctx, true, id)
	case coordinator.FrameState:
		return data["working"] == false
	}

	return false
}

// statusOf is the line a running tool shows: its name and the start of its
// arguments.
func statusOf(data map[string]any) string {
	name, _ := data["name"].(string)
	if name == "" {
		return ""
	}

	preview := ""
	if raw, ok := data["args"].(json.RawMessage); ok {
		preview = string(raw)
	} else if raw, err := json.Marshal(data["args"]); err == nil && string(raw) != "null" {
		preview = string(raw)
	}

	preview = strings.Join(strings.Fields(preview), " ")
	if r := []rune(preview); len(r) > statusPreview {
		preview = string(r[:statusPreview]) + "…"
	}

	if preview == "" {
		return "⚡ " + name
	}

	return "⚡ " + name + ": " + preview
}

// show brings the reply up to what the Bot wrote and is doing: it
// opens the reply with the first thing to show, and updates it at most twice
// a second unless now is set.
func (r *relay) show(ctx context.Context, now bool, toolID string) {
	written, _ := mediaOf(r.text.String())
	body := cut(written, r.cn.caps.MaxText)

	// A turn no person asked for may end with nothing to say: what a tool does opens no message for it (#2675).
	if r.unasked && r.reply == nil && strings.TrimSpace(body) == "" {
		return
	}

	switch {
	case r.status != "" && strings.TrimSpace(body) != "":
		body += "\n\n" + r.status
	case r.status != "":
		body = r.status
	case strings.TrimSpace(body) != "":
		body += writing
	default:
		return
	}

	if body == r.shown {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	if r.reply == nil {
		openedAfter, ok := r.toolSeq(ctx, toolID)
		if !ok {
			openedAfter = r.lastSeq(ctx)
		}

		reply, sentTo, err := r.conn.OpenReply(ctx, r.chat.ExternalChatID, r.replyTo(), body)
		if err != nil {
			r.failed(ctx, "opening a reply", err)

			return
		}

		r.named(ctx, sentTo)

		r.reply, r.shown, r.updated, r.openedAfter = reply, body, r.all.now(), openedAfter

		return
	}

	if !now && r.all.now().Sub(r.updated) < updateEvery {
		return
	}

	if err := r.reply.Update(ctx, body); err != nil {
		r.failed(ctx, "updating a reply", err)
	}

	r.shown, r.updated = body, r.all.now()
}

// kept sends the Bot's kept messages that were not sent yet: each
// ends the reply being written, or is a reply of its own when none is.
func (r *relay) kept(ctx context.Context) {
	for {
		msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, r.sent, orchestration.ChatPageDefault)
		if err != nil || len(msgs) == 0 {
			return
		}

		// A reply is kept after its last piece was written, but the two arrive on their own channels. Every
		// piece of a reply that was just read is already waiting, so it is taken first: a piece taken after
		// its reply would open a reply nothing closes. A reset among them ends the reply before it with its own
		// kept message (frame), so each reply ends once, with its own text (#443).
		for pending := true; pending; {
			select {
			case f := <-r.frames:
				r.frame(ctx, f)
			default:
				pending = false
			}
		}

		sent := r.sent
		if !r.send(ctx, slices.DeleteFunc(msgs, func(m orchestration.ChatMessage) bool { return m.Seq <= sent }), false) {
			return
		}
	}
}

// lastSeq is the chat's last kept message.
func (r *relay) lastSeq(ctx context.Context) int64 {
	chat := r.chat
	chat.SentSeq = r.sent

	return r.cn.latestSeq(ctx, chat)
}

// toolSeq is the kept row of the tool call, when its row is in the chat.
func (r *relay) toolSeq(ctx context.Context, id string) (int64, bool) {
	if id == "" {
		return 0, false
	}

	after := r.sent
	for {
		msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, after, orchestration.ChatPageDefault)
		if err != nil || len(msgs) == 0 {
			return 0, false
		}

		for _, m := range msgs {
			if m.Role != orchestration.ChatTool {
				continue
			}

			var parts []struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(m.Parts, &parts) != nil {
				continue
			}

			for _, p := range parts {
				if p.ID == id {
					return m.Seq, true
				}
			}
		}

		after = msgs[len(msgs)-1].Seq
	}
}

// laterTurn says a turn after the one the quiet row ended has shown something or kept a tool's row.
func (r *relay) laterTurn(ctx context.Context, quiet int64) bool {
	if r.status != "" || strings.TrimSpace(r.text.String()) != "" {
		return true
	}

	for {
		msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, quiet, orchestration.ChatPageDefault)
		if err != nil {
			r.failed(ctx, "reading what came after a quiet turn", err)

			return true
		}

		if len(msgs) == 0 {
			return false
		}

		if slices.ContainsFunc(msgs, func(m orchestration.ChatMessage) bool {
			return m.Role == orchestration.ChatTool
		}) {
			return true
		}

		quiet = msgs[len(msgs)-1].Seq
	}
}

// keep ends the reply being written with its kept message when a reset begins the next reply. That message is
// the first not sent that ends a reply: the coordinator keeps each reply before it begins the next, and the
// ones after it belong to replies whose frames were not read yet.
func (r *relay) keep(ctx context.Context) {
	msgs, err := r.all.store.ListChatMessages(ctx, r.chat.ChatID, r.sent, orchestration.ChatPageDefault)
	if err != nil || len(msgs) == 0 {
		return
	}

	r.send(ctx, msgs, true)
}

// markSent records seq as sent before the service call, so a restart or
// shutdown right after sending cannot re-send the same reply (issue #2769).
func (r *relay) markSent(ctx context.Context, seq int64) bool {
	if !r.retired.Load() {
		if err := r.all.store.MarkChannelSent(ctx, r.chat.ExternalChatID, seq); err != nil {
			r.failed(ctx, "recording what was sent", err)

			return false
		}
	}

	r.sent = seq

	return true
}

// send ends a reply, or sends one, for each kept message; with one, it stops after the first that ends a reply.
// It returns false when recording sent progress fails, so kept stops instead of looping on the same messages.
func (r *relay) send(ctx context.Context, msgs []orchestration.ChatMessage, one bool) bool {
	lastSeq := r.sent

	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		ended := true

		switch {
		case m.Role == orchestration.ChatCoordinator && strings.TrimSpace(m.Text) != "" &&
			i+1 < len(msgs) && msgs[i+1].Kind == orchestration.ChatStopped:
			// What a turn the person stopped had written is kept together with its stopped row (coordinator
			// keepReply): the reply closes with it and says it was stopped.
			text := m.Text
			i++
			m = msgs[i]

			if !r.markSent(ctx, m.Seq) {
				return false
			}

			r.stopped(ctx, text)
			r.settle(ctx, false)
		case m.Role == orchestration.ChatCoordinator && strings.TrimSpace(m.Text) != "":
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			r.finish(ctx, m.Text+r.artifacts(ctx, m.Seq))
			r.settle(ctx, false)
		case m.Role == orchestration.ChatCoordinator && coordinator.QuietReply(m.Text, m.Parts):
			// The turn ended with nothing to say: nothing is sent, and what it held waits no more. A reply that
			// showed only what a tool did ends as one with no answer. One opened after this row was kept is a later
			// turn's when that turn has written, runs a tool or kept a tool's row: its own kept message ends it.
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			if r.reply != nil && (r.openedAfter < m.Seq || !r.laterTurn(ctx, m.Seq)) {
				r.closeQuiet(ctx)
			}

			r.settleHeld(ctx, m)

			// A quiet turn wrote no text, so it ends none: what keep holds is a later turn's, whose row is still ahead.
			ended = false
		case m.Kind == orchestration.ChatStopped:
			// The server recorded that the person stopped the turn: it was stopped, not failed.
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			r.stopped(ctx, r.text.String())
			r.settle(ctx, false)
		case m.Kind == orchestration.ChatContinued:
			// The control plane restarted and the Bot goes on with the turn a restart cut (issue #716): the person
			// is told, and the message the Bot works on still waits for its reply.
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			r.line(ctx, m.Text)

			ended = false
		case m.Kind == orchestration.ChatCut:
			// A restart cut the turn and it is not continued: the person is told, and the message is not worked
			// on any more.
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			r.line(ctx, m.Text)
			r.settle(ctx, false)

			ended = false
		case m.Kind == orchestration.ChatFailed:
			// The model's call failed: what was written stays, with a line that says why it stops there
			// (MemoryOS), and the message is marked as failed (Hermes).
			if !r.markSent(ctx, m.Seq) {
				return false
			}

			partial := strings.TrimSpace(r.text.String())
			if partial != "" {
				partial += "\n\n"
			}

			r.finish(ctx, partial+fmt.Sprintf(noticeNoReply, botName(ctx, r.all.store, r.chat.Bot)))
			r.settle(ctx, true)
		default:
			ended = false
		}

		lastSeq = m.Seq

		if one && ended {
			return true
		}
	}

	if lastSeq > r.sent {
		return r.markSent(ctx, lastSeq)
	}

	return true
}
