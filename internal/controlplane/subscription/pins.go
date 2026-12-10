package subscription

import (
	"context"
	"log/slog"
	"time"
)

// Pins kept across restarts, and a resumed conversation found by its prefix (issue #2547).
//
// A conversation's pin is written to a store, as omp persists its session stickies in its credential store, kept 30
// days past their last use and rewritten at most once a minute while the account stays the same (can1357/oh-my-pi
// packages/ai/src/auth/affinity.ts:10-23). A new process loads them, so a restart does not move every warm
// conversation to another account.
//
// A request also says the conversation it carries, as a digest of each message of its prefix, oldest first
// (WithPrefix): LiteLLM's prompt-caching pins chain a digest over the prefix's blocks and look back over the last 20
// positions for the deployment that served it (BerriAI/litellm litellm/router_utils/prompt_caching_cache.py,
// constants.py PROMPT_CACHE_LOOKBACK_POSITIONS). The newest digest of each request is kept with its account while
// the cache may be warm; a request whose session has no warm pin, such as a Bot's chat resumed by a new pi process
// under a new key, takes the account of the newest of its digests found. CLIProxyAPI's pickLCP does the same with a
// longest-common-prefix matcher over canonical turns (sdk/cliproxy/auth/selector.go:2589-2600); a lookup of a few
// digests is the simpler of the two and needs no tree. Only digests are kept, never a prompt.

const (
	// PinSession is a stored pin of a conversation's session, PinPrefix one of a request's newest prefix digest.
	PinSession = "session"
	PinPrefix  = "prefix"

	// pinsStored is how long a stored pin is kept past its last use (omp affinity.ts SESSION_STICKY_TTL_SEC).
	pinsStored = 30 * 24 * time.Hour
	// pinSaveEvery is how often a pin whose account did not change is written again (omp affinity.ts
	// SESSION_STICKY_PERSIST_INTERVAL_MS).
	pinSaveEvery = time.Minute
	// pinsPruneEvery is how often the pins past their time are removed, in memory and from the store (inferred: the
	// store's prune is a scan, and nothing reads a stale pin as warm meanwhile).
	pinsPruneEvery = time.Hour
	// prefixLookback is how many of a request's newest prefix digests are looked up (LiteLLM
	// PROMPT_CACHE_LOOKBACK_POSITIONS, Anthropic's lookback of 20 blocks).
	prefixLookback = 20

	pinQueue   = 256
	pinTimeout = time.Second
)

// The reasons an account was chosen for a request (issue #2547), logged as subscription.account_chosen.
const (
	choseNew      = "new"
	chosePinned   = "pinned"
	chosePrefix   = "prefix_match"
	choseRefusal  = "moved_on_refusal"
	choseUsedUp   = "window_used_up"
	choseReserve  = "moved_from_reserve"
	choseHomeGone = "home_unavailable"
)

// StoredPin is a pin as its store keeps it: the session, or a prefix digest, of a runtime's conversation, the
// account it was served on, and when.
type StoredPin struct {
	Runtime string
	// Kind is PinSession or PinPrefix.
	Kind      string
	Key       string
	AccountID string
	UsedAt    time.Time
}

// PinStore keeps pins across restarts.
type PinStore interface {
	LoadPins(ctx context.Context) ([]StoredPin, error)
	SavePin(ctx context.Context, p StoredPin) error
	// ForgetPins removes the pins of a kind last used before a moment.
	ForgetPins(ctx context.Context, kind string, before time.Time) error
}

type prefixKey struct{}

// WithPrefix gives the request of ctx the digests of its conversation's prefix, one a message, oldest first. Each
// digest covers every message up to its own, so equal digests mean an equal prefix.
func WithPrefix(ctx context.Context, digests []string) context.Context {
	return context.WithValue(ctx, prefixKey{}, digests)
}

func prefixOf(ctx context.Context) []string {
	digests, _ := ctx.Value(prefixKey{}).([]string)

	return digests
}

// keepsWarm says a runtime's warm conversations stay on their accounts while they answer, their pins are stored and
// their prefixes matched: one whose prompt cache's warm time is known (warmFor), Claude's. The other runtimes keep
// their pins in memory and leave an account in reserve, as before.
func keepsWarm(runtime string) bool { return warmFor(runtime) > 0 }

// StartPins loads the stored pins and keeps the new ones in store from now on. Call it once before serving
// requests. The returned channel closes when ctx ends and the pins waiting to be written are written.
func (s *Service) StartPins(ctx context.Context, store PinStore) <-chan struct{} {
	s.loadPins(ctx, store)

	queue := make(chan StoredPin, pinQueue)
	s.pinQueue = queue

	done := make(chan struct{})

	go func() {
		defer close(done)

		s.writePins(ctx, store, queue)
	}()

	return done
}

func (s *Service) loadPins(ctx context.Context, store PinStore) {
	stored, err := store.LoadPins(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "the stored pins of conversations were not read",
			slog.String("event", "subscription.pins_load_failed"), slog.String("error", err.Error()))

		return
	}

	now := s.clock.Now()

	s.pinsMu.Lock()
	defer s.pinsMu.Unlock()

	for _, p := range stored {
		if !keepsWarm(p.Runtime) {
			continue
		}

		key, held := pinKey(p.Runtime, p.Key), pin{account: p.AccountID, used: p.UsedAt, saved: p.UsedAt}

		switch {
		case p.Kind == PinSession && now.Sub(p.UsedAt) < pinsKept:
			if old, ok := s.pins[key]; !ok || old.used.Before(p.UsedAt) {
				s.pins[key] = held
			}
		case p.Kind == PinPrefix && now.Sub(p.UsedAt) < warmFor(p.Runtime):
			s.prefixes[key] = held
		}
	}
}

func (s *Service) writePins(ctx context.Context, store PinStore, queue <-chan StoredPin) {
	write := context.WithoutCancel(ctx)

	s.forgetStoredPins(write, store)
	pruned := s.clock.Now()

	save := func(p StoredPin) {
		saveCtx, cancel := context.WithTimeout(write, pinTimeout)
		defer cancel()

		if err := store.SavePin(saveCtx, p); err != nil {
			s.logger.WarnContext(ctx, "a conversation's pin was not stored",
				slog.String("event", "subscription.pin_save_failed"), slog.String("account_id", p.AccountID),
				slog.String("error", err.Error()))
		}
	}

	for {
		select {
		case p := <-queue:
			save(p)

			if now := s.clock.Now(); now.Sub(pruned) >= pinsPruneEvery {
				s.forgetStoredPins(write, store)
				pruned = now
			}
		case <-ctx.Done():
			for {
				select {
				case p := <-queue:
					save(p)
				default:
					return
				}
			}
		}
	}
}

// forgetStoredPins removes the stored pins past their time: a session's after 30 days (omp), a prefix's once its
// cache is cold.
func (s *Service) forgetStoredPins(ctx context.Context, store PinStore) {
	ctx, cancel := context.WithTimeout(ctx, pinTimeout)
	defer cancel()

	now := s.clock.Now()

	for kind, kept := range map[string]time.Duration{PinSession: pinsStored, PinPrefix: claudeWarm} {
		if err := store.ForgetPins(ctx, kind, now.Add(-kept)); err != nil {
			s.logger.WarnContext(ctx, "the old pins of conversations were not removed",
				slog.String("event", "subscription.pins_prune_failed"), slog.String("error", err.Error()))
		}
	}
}

// savePins hands pins to the store's writer; one that does not fit is dropped, as a pin is only a hint.
func (s *Service) savePins(pins []StoredPin) {
	if s.pinQueue == nil {
		return
	}

	for _, p := range pins {
		select {
		case s.pinQueue <- p:
		default:
		}
	}
}

// choice is the account a request's conversation is on, if any, and why the first account was put first.
type choice struct {
	home, reason string
}

// logChoice logs the account chosen for a request and why (issue #2547), so a move of a warm conversation can be
// told apart from a new one. No reference logs this: it is a measurement aid.
func (s *Service) logChoice(ctx context.Context, runtime, session, account string, picked choice, passed string) {
	reason := picked.reason

	attrs := []any{
		slog.String("event", "subscription.account_chosen"), slog.String("runtime", runtime),
		slog.String("session", session), slog.String("account_id", account),
	}

	if picked.home != "" && picked.home != account {
		if passed != "" {
			reason = passed
		}

		attrs = append(attrs, slog.String("from_account_id", picked.home))
	}

	s.logger.InfoContext(ctx, "account chosen", append(attrs, slog.String("reason", reason))...)
}

// restReason is why a conversation left its resting account: its window used up, or a refusal (an account refused,
// rate limited or overloaded rests a while; accounts.go in modelgateway).
func restReason(code string) string {
	if code == usageLimitCode {
		return choseUsedUp
	}

	return choseRefusal
}
