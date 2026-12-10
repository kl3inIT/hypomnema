package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// A worker that ends takes its sessions with it (idle five minutes, a refreshed token, the node's restart), and the
// next turn of each conversation would be a full send (issue #2574). agy keeps a session's conversation in the
// account's home, so the node writes what it needs to find it again, a record per held session, to the home, and the
// next worker of the account resumes the session and is sent only the messages after those it holds.
//
// From soyelmismo/hermes-antigravity-subscription session_registry.py (a registry of conversation snapshots with a
// 6 h time to live, at most 3 per key and 64 in all: _DEFAULT_TTL_SECONDS, _MAX_PER_KEY, _MAX_TOTAL), and from the ACP
// plugins that resume: rhgo1749/hermes-antigravity-acp client.py:5455-5494 sends session/resume with sessionId, cwd
// and no mcpServers, and refuses an answer that names another session; conversation_state.py persists the state and
// takes a stale session as harmless, since the resume fails and the turn starts over; oh-my-pi host.ts:560-587 sends
// session/load. Here the method is the one agy declares, as internal/node/acp/runner.go does: session/resume, which
// replays nothing, else session/load, whose replayed history is dropped.
//
// A session that cannot be resumed is dropped from the record and the turn is a full send on a new session, split
// into parts when it is long (segment.go).

const (
	// storedSessionsFile is the record of the account's sessions, in its home.
	storedSessionsFile = "hypomnema-agy-sessions.json"
	// storedSessionsVersion changes with the file's shape; a file of another version is not read.
	storedSessionsVersion = 1
	// storedSessionTTL is how long an unused session is kept (session_registry.py _DEFAULT_TTL_SECONDS, 6 h).
	storedSessionTTL = 6 * time.Hour
	// maxStoredSessions bounds the sessions kept for an account (session_registry.py _MAX_TOTAL).
	maxStoredSessions = 64
	// maxStoredPerConversation bounds the sessions kept for one conversation (session_registry.py _MAX_PER_KEY).
	maxStoredPerConversation = 3
	// methodResume and methodLoad are the ACP methods that open a session agy holds.
	methodResume = "session/resume"
	methodLoad   = "session/load"
)

// storedSession is the record of one session: what a resumed session is matched on, as sessionState holds it.
type storedSession struct {
	ID           string    `json:"id"`
	Conversation string    `json:"conversation"`
	Model        string    `json:"model"`
	Tools        string    `json:"tools,omitempty"`
	Seen         []string  `json:"seen"`
	ReplyText    string    `json:"reply_text,omitempty"`
	ReplyCalls   []string  `json:"reply_calls,omitempty"`
	LastUsed     time.Time `json:"last_used"`
}

type storedSessions struct {
	Version  int             `json:"version"`
	Sessions []storedSession `json:"sessions"`
}

func (s *sessionState) stored() storedSession {
	return storedSession{
		ID: s.id, Conversation: s.conversation, Model: s.model, Tools: s.tools, Seen: s.seen,
		ReplyText: s.reply.text, ReplyCalls: s.reply.calls, LastUsed: s.lastUsed,
	}
}

func (s storedSession) state() *sessionState {
	return &sessionState{
		id: s.ID, conversation: s.Conversation, model: s.Model, tools: s.Tools, seen: s.Seen,
		reply: emittedReply{text: s.ReplyText, calls: s.ReplyCalls}, lastUsed: s.LastUsed,
	}
}

func (e *poolEntry) storedPath() string { return filepath.Join(e.dir.Root, storedSessionsFile) }

// loadStored reads the account's record once for the worker: the sessions an earlier worker held, those past their
// time dropped. A file that is missing or does not read is an empty record. The caller holds the lease.
func (e *poolEntry) loadStored() {
	if e.storedLoaded {
		return
	}

	e.storedLoaded = true

	raw, err := os.ReadFile(e.storedPath())
	if err != nil {
		return
	}

	var file storedSessions
	if json.Unmarshal(raw, &file) != nil || file.Version != storedSessionsVersion {
		return
	}

	now := e.clock()

	for _, s := range file.Sessions {
		if s.ID != "" && s.Conversation != "" && now.Sub(s.LastUsed) <= storedSessionTTL {
			e.stored = append(e.stored, s)
		}
	}
}

// saveStored writes the record: the sessions the worker holds and the others it read, bounded in number and time.
// A failure leaves the record as it was; the sessions are then only kept in memory, as before. The caller holds the
// lease.
func (e *poolEntry) saveStored() {
	e.loadStored()

	held := make(map[string]bool, len(e.sessions))
	all := make([]storedSession, 0, len(e.sessions)+len(e.stored))

	for _, s := range e.sessions {
		held[s.id] = true

		all = append(all, s.stored())
	}

	for _, s := range e.stored {
		if !held[s.ID] {
			all = append(all, s)
		}
	}

	slices.SortStableFunc(all, func(a, b storedSession) int { return b.LastUsed.Compare(a.LastUsed) })

	now := e.clock()
	perConversation := map[string]int{}
	kept := all[:0]

	for _, s := range all {
		if now.Sub(s.LastUsed) > storedSessionTTL || perConversation[s.Conversation] >= maxStoredPerConversation ||
			len(kept) >= maxStoredSessions {
			continue
		}

		perConversation[s.Conversation]++

		kept = append(kept, s)
	}

	e.stored = e.stored[:0]

	for _, s := range kept {
		if !held[s.ID] {
			e.stored = append(e.stored, s)
		}
	}

	raw, err := json.Marshal(storedSessions{Version: storedSessionsVersion, Sessions: kept})
	if err != nil {
		return
	}

	_ = writeFileAtomic(e.storedPath(), raw, 0o600)
}

// dropStored forgets a session in the record: one that failed or was closed is not resumed.
func (e *poolEntry) dropStored(sid string) {
	e.loadStored()

	if i := slices.IndexFunc(e.stored, func(s storedSession) bool { return s.ID == sid }); i >= 0 {
		e.stored = slices.Delete(e.stored, i, i+1)
	}

	e.saveStored()
}

func (e *poolEntry) clock() time.Time {
	if e.now != nil {
		return e.now()
	}

	return time.Now()
}

// restore finds the session an earlier worker held for the conversation and resumes it on this worker: the session,
// opened and now held by the worker, and the first message to send it. It gives nil and 0 when the record has no
// session that holds the earlier messages, or agy does not resume it: the turn is then a full send on a new session.
// The caller holds the lease.
func (l *lease) restore(ctx context.Context, conversation, model string, messages []ChatMessage) (
	*sessionState, int, error,
) {
	e := l.entry
	if conversation == "" || e.resume == "" {
		return nil, 0, nil
	}

	e.loadStored()

	var candidates []*sessionState

	for _, s := range e.stored {
		if s.Tools == e.toolsKey {
			candidates = append(candidates, s.state())
		}
	}

	found, from := bestSession(candidates, conversation, model, messages)
	if found == nil {
		return nil, 0, nil
	}

	err := resumeSession(ctx, e.client, e.dir.logFile(), e.dir.Root, found.id, model, e.resume)
	if err == nil {
		if i := slices.IndexFunc(e.stored, func(s storedSession) bool { return s.ID == found.id }); i >= 0 {
			e.stored = slices.Delete(e.stored, i, i+1)
		}

		e.sessions = append(e.sessions, found)
		e.trim(ctx, found.id)

		return found, from, nil
	}

	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}

	// A session agy does not have is dropped, and the turn is a full send on a new one.
	e.dropStored(found.id)

	if !e.client.alive() || errors.Is(err, context.DeadlineExceeded) {
		l.dirty = true
	}

	if !e.client.alive() {
		return nil, 0, classifyError(err)
	}

	return nil, 0, nil
}

// resumeSession opens a session agy holds, within the handshake's bound. An answer that names another session is a
// failure, never prompted (client.py:5465-5492). session/load answers after replaying the session's history as
// updates, which are not this turn's and are dropped. The relay agent's fallback is checked as for a new session;
// the tool bridge is not, as agy may list its tools once for the process and not again for a resumed session
// (inference: no reference says).
func resumeSession(ctx context.Context, client *Client, logPath, cwd, sid, model, method string) error {
	rctx, cancel := context.WithTimeout(ctx, poolHandshakeTTL)
	defer cancel()

	logOffset := fileSize(logPath)
	errOffset := client.stderrLen()

	res, err := client.Call(rctx, method, map[string]any{"sessionId": sid, "cwd": cwd, "mcpServers": []any{}})
	if err != nil {
		return fmt.Errorf("agy %s: %w", method, err)
	}

	var opened struct {
		SessionID string `json:"sessionId"`
	}

	_ = json.Unmarshal(res, &opened)

	if opened.SessionID != "" && opened.SessionID != sid {
		return fmt.Errorf("agy %s answered session %q, not %q", method, opened.SessionID, sid)
	}

	drainNotifications(client)

	if err := selectModel(rctx, client, sid, model); err != nil {
		return err
	}

	return verifyRelaySetup(logPath, logOffset, client.stderrSince(errOffset), nil)
}
