// Package botasks settles the asks of a Bot to another Bot (issue #2250): it follows each open ask's work chat and,
// when the asked Bot has finished its turn, writes the answer, or why there is none, into the asking chat.
//
// It is the follower of a Routine's prompt run (routines.Runner.followPrompt, routines.go:1033-1135) for an ask: it
// wakes on the store's commits and on a ticker, reads the store and not memory so that a restart loses nothing, and
// gives up after the limit of a prompt run (routinestore.PromptTimeout, 60 minutes), aborting pi if it still works.
package botasks

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

const (
	// TickEvery is how often the open asks are looked at besides after a commit (the Routine runner's, 60 seconds).
	TickEvery = 60 * time.Second
	// Timeout is how long an ask may stay open from when it was made, the limit of a Routine's prompt run.
	Timeout = 60 * time.Minute
)

// Texts of an ask that ends without an answer: what the asking Bot reads.
const (
	noAnswer      = "no answer: the Bot ended its turn without a reply."
	timedOutText  = "no answer in 60 minutes; its turn was stopped."
	cutText       = "a restart cut the answer."
	stoppedPrefix = "the answer was stopped"
)

// maxLimited is how far ahead a reset is believed (a monthly limit is weeks away); a further one is nonsense and the
// raw line is kept.
const maxLimited = 365 * 24 * time.Hour

var (
	// status429 is how pi starts a 429 after "Model call failed: " (pi-ai's formatProviderError): "429:", "429 {" and
	// "<provider> API error (429):".
	status429 = regexp.MustCompile(`^(?:Model call failed: )?(?:429[: ]|(?:\S+ )?API error \(429\):)`)
	// resetsAt is the gateway's 429 body (modelgateway.accountCoolingResponse): "resets_at" in Unix seconds.
	resetsAt = regexp.MustCompile(`"resets_at"\s*:\s*(\d+)`)
)

// limitedText says when a failed line of a 429 that names its reset ends; false when it names none, or one in the
// past or beyond maxLimited. The time is rounded up to the minute so that asking at it is not refused again.
func limitedText(failed string, now time.Time) (string, bool) {
	m := resetsAt.FindStringSubmatch(failed)
	if m == nil || !status429.MatchString(failed) {
		return "", false
	}

	secs, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || secs > now.Add(maxLimited).Unix() {
		return "", false
	}

	at := time.Unix(secs, 0).UTC()
	if !at.After(now) {
		return "", false
	}

	if t := at.Truncate(time.Minute); t.Before(at) {
		at = t.Add(time.Minute)
	}

	return "the model is limited until " + at.Format("2006-01-02 15:04") + " UTC; ask again after it.", true
}

// Store is what the follower keeps of the asks and their chats (orchestration.Service).
type Store interface {
	PendingBotAsks(ctx context.Context) ([]orchestration.BotAsk, error)
	BotAskProgress(ctx context.Context, ask orchestration.BotAsk) (orchestration.BotAskProgress, error)
	Undelivered(ctx context.Context, chatID string) ([]orchestration.ChatMessage, error)
	SettleBotAsk(ctx context.Context, id string, state orchestration.BotAskState, text string,
	) (orchestration.BotAsk, bool, error)
	Subscribe(ctx context.Context) <-chan struct{}
}

// Coordinator is the part of the supervisor of the Bots' pi the follower needs (routines.Coordinator).
type Coordinator interface {
	Enabled() bool
	Working(chatID string) bool
	// Idle reports that the chat's pi runs and works on no turn.
	Idle(chatID string) bool
	Abort(ctx context.Context, chatID string) error
}

// Config is what a Follower is made with.
type Config struct {
	Coordinator Coordinator
	Logger      *slog.Logger
	// Now is the clock the limit is read on; time.Now when nil.
	Now func() time.Time
}

// Follower settles the open asks.
type Follower struct {
	store Store
	cfg   Config
}

// New makes a follower.
func New(store Store, cfg Config) *Follower {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	return &Follower{store: store, cfg: cfg}
}

// Run follows the open asks after every commit and every TickEvery, until ctx ends.
func (f *Follower) Run(ctx context.Context) error {
	wake := f.store.Subscribe(ctx)
	tick := time.NewTicker(TickEvery)

	defer tick.Stop()

	for {
		f.Follow(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-wake:
		}
	}
}

// Follow looks at each open ask once.
func (f *Follower) Follow(ctx context.Context) {
	asks, err := f.store.PendingBotAsks(ctx)
	if err != nil {
		f.failed(ctx, "listing the open asks", "", err)

		return
	}

	for _, ask := range asks {
		if ctx.Err() != nil {
			return
		}

		if err := f.follow(ctx, ask); err != nil {
			f.failed(ctx, "following an ask", ask.ID, err)
		}
	}
}

func (f *Follower) failed(ctx context.Context, what, ask string, err error) {
	if ctx.Err() != nil {
		return
	}

	f.cfg.Logger.ErrorContext(ctx, what+" failed", slog.String("event", "botasks.failed"), slog.String("ask", ask),
		slog.Any("error", err))
}

// follow settles one ask when the asked Bot's turn is over, or its time is.
func (f *Follower) follow(ctx context.Context, ask orchestration.BotAsk) error {
	if f.cfg.Coordinator == nil || !f.cfg.Coordinator.Enabled() {
		return f.settle(ctx, ask, orchestration.AskFailed, orchestration.NoChatAnswersText)
	}

	overdue := f.cfg.Now().Sub(ask.CreatedAt) > Timeout

	progress, err := f.store.BotAskProgress(ctx, ask)
	if err != nil {
		return err
	}

	// (b) The work chat has no input pi has not had: a question not read yet, a redelivered one, a continued turn's line.
	waiting, err := f.store.Undelivered(ctx, ask.WorkChat)
	if err != nil {
		return err
	}

	if ready(progress, len(waiting)) {
		state, text := outcome(progress.Lines, f.cfg.Now())

		return f.settle(ctx, ask, state, text)
	}

	if !overdue {
		return nil
	}

	// The limit: stop pi if it still works on the turn, then fail the ask.
	var aborted error
	if f.cfg.Coordinator.Working(ask.WorkChat) {
		aborted = f.cfg.Coordinator.Abort(ctx, ask.WorkChat)
	}

	if err := f.settle(ctx, ask, orchestration.AskFailed, timedOutText); err != nil {
		return err
	}

	return aborted
}

// ready says whether the asked Bot's turn is over, by what the store holds and not by whether pi runs, which is false
// as well when no process exists. All must hold: (a) the question was given to pi, (b) nothing waits for pi in the
// chat, (c) no turn is open, which a half reply kept before a restart has, and (d) a failed, stopped or cut line follows
// the question, or the chat's last turn settled at or after the question was given (SettleChatTurn is the only writer
// of that time).
func ready(p orchestration.BotAskProgress, undelivered int) bool {
	if p.Delivered == nil || undelivered > 0 || p.TurnOpen {
		return false
	}

	if endLine(p.Lines) {
		return true
	}

	// delivered_at can be a millisecond above the clock (ChatDeliveryStamp); the ask then waits one more tick.
	return p.LastTurnAt != nil && !p.LastTurnAt.Before(*p.Delivered)
}

// endLine says a line after the question ends the turn without an answer.
func endLine(lines []orchestration.BotAskLine) bool {
	for _, l := range lines {
		if l.Kind == orchestration.ChatFailed || l.Kind == orchestration.ChatStopped || l.Kind == orchestration.ChatCut {
			return true
		}
	}

	return false
}

// outcome reads the lines after the question, skipping the lines that wake pi to continue a cut turn: a failed, stopped
// or cut line is a failed or stopped ask; else the last reply of the Bot is the answer; with no reply, no answer. A
// turn that ended without its final reply is failed (a pi that exited mid-turn writes a failed line, and an interim
// reply before it is never the answer).
func outcome(lines []orchestration.BotAskLine, now time.Time) (orchestration.BotAskState, string) {
	state, text, reply := orchestration.AskPending, "", ""

	for _, l := range lines {
		switch {
		case l.Kind == orchestration.ChatContinued:
			continue
		case l.Kind == orchestration.ChatStopped:
			state, text = orchestration.AskStopped, stoppedPrefix+"."
		case l.Kind == orchestration.ChatFailed:
			state, text = orchestration.AskFailed, l.Text
			if limited, ok := limitedText(l.Text, now); ok {
				text = limited
			}
		case l.Kind == orchestration.ChatCut:
			state, text = orchestration.AskFailed, cutText
		case l.Role == orchestration.ChatCoordinator && strings.TrimSpace(l.Text) != "":
			reply = l.Text
		}
	}

	switch {
	case state != orchestration.AskPending:
		return state, text
	case reply != "":
		return orchestration.AskAnswered, reply
	default:
		return orchestration.AskFailed, noAnswer
	}
}

func (f *Follower) settle(ctx context.Context, ask orchestration.BotAsk, state orchestration.BotAskState, text string,
) error {
	_, settled, err := f.store.SettleBotAsk(ctx, ask.ID, state, text)
	if err != nil {
		return fmt.Errorf("settling ask %s: %w", ask.ID, err)
	}

	if settled {
		f.cfg.Logger.InfoContext(ctx, "an ask ended", slog.String("event", "botasks.settled"), slog.String("ask", ask.ID),
			slog.String("state", string(state)))
	}

	return nil
}
