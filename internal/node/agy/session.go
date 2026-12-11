package agy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// One agy session per conversation (issue #2277), from the Hermes plugin's successor
// (soyelmismo/hermes-antigravity-subscription): a worker keeps the history it was sent, a request whose messages
// strictly extend that history is sent only the rest (client.py _create_chat_completion, prompt.py
// _messages_match_prefix), the assistant message right after it is left out when it is the session's own answer
// (client.py _assistant_matches_emitted), and anything else is a full send on a new session. agy cuts one long
// prompt, not a session (README.md, "Trajectory Persistence & Context Length"): measured 2026-12-07 with agy 1.5.25
// and gemini-4-neon-low, one session was sent five prompts of 150,000 bytes (about 62,000 tokens each), then a short
// one that read 307,692 cached prompt tokens and recalled a code from the end of each, the first included.
//
// The sessions live on the account's one warm worker and are written to the account's home (resume.go, issue #2574):
// when the worker ends (idle, a refreshed token, the node's restart) the next worker resumes the conversation's agy
// session and sends only the messages after it, and a session it cannot resume is a full send on a new one. The Hermes
// plugin does this with --conversation and snapshots on disk (session_registry.py); the ACP plugins with
// session/resume (hermes-antigravity-acp client.py) and session/load (oh-my-pi host.ts).

// maxHeldSessions bounds the sessions a worker keeps; the least recently used is closed past it (the Hermes plugin's
// session_registry.py keeps 64 snapshots in all; a worker here is one account's).
const maxHeldSessions = 16

// sessionCloseWait bounds the session/close of a session no longer kept.
const sessionCloseWait = 2 * time.Second

// sessionState is a session a worker keeps for a conversation: the messages it was sent and what it answered last.
type sessionState struct {
	id           string
	conversation string
	model        string
	// seen are the digests of the messages the session was sent, in order.
	seen     []string
	reply    emittedReply
	lastUsed time.Time
	// tools is the digest of the tool set of the worker that opened the session, which agy fixes for a process.
	tools string
}

// emittedReply is what a session answered: its text, or the ids of the tool calls it ended with.
type emittedReply struct {
	text  string
	calls []string
}

// replyNotes gathers a turn's emittedReply from its events.
type replyNotes struct {
	text  strings.Builder
	calls []string
}

func (r *replyNotes) reply() emittedReply { return emittedReply{text: r.text.String(), calls: r.calls} }

func (r *replyNotes) note(ev TurnEvent) {
	switch ev.Kind {
	case UpdateText:
		r.text.WriteString(ev.Text)
	case UpdateToolCall:
		if ev.ToolCall != nil {
			r.calls = append(r.calls, ev.ToolCall.ID)
		}
	case UpdateThinking, UpdateUsage, UpdateDone, UpdateError, UpdateIgnore:
	}
}

// is says a message the client sent back is the session's own answer: the same tool calls, by their ids, or the same
// text (client.py _assistant_matches_emitted, which compares the stripped text and the calls).
func (r *emittedReply) is(m ChatMessage) bool {
	if m.Role != "assistant" {
		return false
	}

	var calls []struct {
		ID string `json:"id"`
	}

	if len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null" && json.Unmarshal(m.ToolCalls, &calls) != nil {
		return false
	}

	ids := make([]string, 0, len(calls))
	for _, c := range calls {
		ids = append(ids, c.ID)
	}

	if len(r.calls) > 0 || len(ids) > 0 {
		return slices.Equal(ids, r.calls)
	}

	var text strings.Builder

	for _, p := range messageParts(m.Content) {
		if p.kind != partText {
			return false
		}

		text.WriteString(p.text)
	}

	said := strings.TrimSpace(r.text)

	return said != "" && strings.TrimSpace(text.String()) == said
}

// digests are the messages' digests, over what the fold reads of each, with the JSON of its content and calls
// compacted.
func digests(messages []ChatMessage) []string {
	out := make([]string, len(messages))

	for i, m := range messages {
		h := sha256.New()

		for _, part := range [][]byte{
			[]byte(m.Role), compactJSON(m.Content), compactJSON(m.ToolCalls), []byte(m.ToolCallID), []byte(m.Name),
		} {
			h.Write(part)
			h.Write([]byte{0})
		}

		out[i] = hex.EncodeToString(h.Sum(nil))
	}

	return out
}

func compactJSON(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}

	return b.Bytes()
}

// matches says the session was sent a strict prefix of messages, and from which message on they are new to it.
func (s *sessionState) matches(conversation, model string, messages []string) (int, bool) {
	if s.conversation != conversation || s.model != model || len(s.seen) >= len(messages) {
		return 0, false
	}

	if !slices.Equal(s.seen, messages[:len(s.seen)]) {
		return 0, false
	}

	return len(s.seen), true
}

// continuation is the worker's session for a turn of conversation and the index of the first message to send it,
// or nil and 0 when no session holds the earlier messages. The caller holds the lease or Pool.mu.
func (e *poolEntry) continuation(conversation, model string, messages []ChatMessage) (*sessionState, int) {
	return bestSession(e.sessions, conversation, model, messages)
}

// bestSession is the one of sessions that holds the most of messages, and the index of the first message to send it.
func bestSession(sessions []*sessionState, conversation, model string, messages []ChatMessage) (*sessionState, int) {
	if conversation == "" {
		return nil, 0
	}

	sums := digests(messages)

	var (
		best *sessionState
		from int
	)

	for _, s := range sessions {
		if n, ok := s.matches(conversation, model, sums); ok && (best == nil || n > from) {
			best, from = s, n
		}
	}

	if best == nil {
		return nil, 0
	}

	if best.reply.is(messages[from]) {
		from++
	}

	if from == len(messages) {
		// Only the session's own answer came back: nothing new to send it.
		return nil, 0
	}

	return best, from
}

// hold keeps the session a turn ran on: held, updated, when the turn went on in it, or a new one, the least
// recently used closed past maxHeldSessions. The caller holds the lease. The sessions are written to the account's
// home, for a worker that comes after this one (resume.go).
func (e *poolEntry) hold(ctx context.Context, held *sessionState, state sessionState, now time.Time) {
	state.lastUsed = now
	state.tools = e.toolsKey

	if held != nil {
		*held = state
	} else {
		e.sessions = append(e.sessions, &state)
		e.trim(ctx, state.id)
	}

	e.saveStored()
}

// trim closes the least recently used sessions past maxHeldSessions, never the one of keep.
func (e *poolEntry) trim(ctx context.Context, keep string) {
	for len(e.sessions) > maxHeldSessions {
		oldest := slices.MinFunc(e.sessions, func(a, b *sessionState) int {
			switch {
			case a.id == keep:
				return 1
			case b.id == keep:
				return -1
			}

			return a.lastUsed.Compare(b.lastUsed)
		})
		e.forget(ctx, oldest.id)
	}
}

// forget drops a session the worker kept and closes it in agy, which keeps a session until it is closed. An agy
// without session/close answers an error, which changes nothing. The caller holds the lease.
func (e *poolEntry) forget(ctx context.Context, sid string) {
	i := slices.IndexFunc(e.sessions, func(s *sessionState) bool { return s.id == sid })
	if i >= 0 {
		e.sessions = slices.Delete(e.sessions, i, i+1)
	}

	e.dropStored(sid)

	if i < 0 {
		return
	}

	if e.client == nil || !e.client.alive() {
		return
	}

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCloseWait)
	defer cancel()

	_, _ = e.client.Call(cctx, "session/close", map[string]any{"sessionId": sid})
}

// mayContinue says a turn of conversation may go on in a session the account's worker keeps: one idle worker holds
// a session for it, or the worker is in a turn, after which it may. A prompt too long to fold whole is refused before
// a worker is taken only when this is false; runTurn decides on the session it finds.
func (p *Pool) mayContinue(root, conversation, model string, messages []ChatMessage) bool {
	if conversation == "" {
		return false
	}

	abs, err := filepath.Abs(root)
	if err != nil {
		return false
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, e := range p.entries {
		if e.dir.Root != abs {
			continue
		}

		if e.inUse {
			return true
		}

		if held, _ := e.continuation(conversation, model, messages); held != nil {
			return true
		}
	}

	return false
}
