package subscription

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Which account serves a new conversation (issue #319), as omp ranks its
// credentials (packages/ai/src/auth/rank.ts, select.ts, usage-report.ts): a
// conversation keeps the account it began on while its prompt cache may still
// be warm, and a new one, or one idle past that, goes to the account whose
// windows most need using. That is the account whose week has the most left
// for the hours until it starts again ("required drain"): its quota would
// otherwise be lost at the reset, while a sibling's can wait. An account whose
// five hours are nearly used goes after the others, so a conversation does not
// begin where it would soon be stopped; one in reserve goes last, as before.

const (
	// hotUsed is the part of the five hours used at or above which an account
	// goes after cooler ones (omp rank.ts PRIMARY_WINDOW_HOT_FRACTION).
	hotUsed = 0.85
	// claudeWarm is how long after its last request a conversation's prompt
	// cache is held to be warm on Anthropic, and the conversation kept on its
	// account (omp usage/claude.ts stickyWarmMs, an hour). A runtime without a
	// known warm time keeps its conversations on their accounts while they last.
	claudeWarm = time.Hour
	// pinsKept is how long a conversation's account is remembered in memory after
	// its last request (inferred: a day, so the map does not grow without end); a
	// stored pin is kept longer (pinsStored).
	pinsKept = 24 * time.Hour
)

// warmFor is how long a runtime's conversation stays on its account after its
// last request; zero is for as long as it is remembered.
func warmFor(runtime string) time.Duration {
	if runtime == "claude" {
		return claudeWarm
	}

	return 0
}

// pin is the account a conversation is on, when it last used it, and when the pin was last stored.
type pin struct {
	account     string
	used, saved time.Time
}

// standing is what ranks an account: the reserve, a hot five hours, whether
// its windows are known, and each window's required drain and used part.
type standing struct {
	reserve, hot, measured bool
	weekDrain, weekUsed    float64
	fiveDrain, fiveUsed    float64
}

// standingOf reads an account's windows as omp's ranking reads them. For
// Antigravity, only the windows matching model's quota group are considered so
// gemini and Claude & GPT buckets never cross-contaminate soft-quota reserve or
// ranking (From: Orca f696224dc28, agy-quota-group.ts:230-258).
func (s *Service) standingOf(runtime, id, model string, now time.Time) standing {
	st := standing{reserve: s.inReserve(id, now)}

	if runtime == antigravityRuntime {
		return s.antigravityStanding(id, model, now, st)
	}

	for _, w := range s.windowsFor(id, now) {
		used := w.UsedPercent / 100

		switch w.Name {
		case WindowFiveHours:
			st.measured, st.fiveUsed, st.fiveDrain = true, used, requiredDrain(used, w.ResetsAt, 5*time.Hour, now)
			st.hot = used >= hotUsed
		case WindowWeek:
			st.measured, st.weekUsed, st.weekDrain = true, used, requiredDrain(used, w.ResetsAt, 7*24*time.Hour, now)
		}
	}

	return st
}

// antigravityStanding reads only the Antigravity windows matching model's quota
// group (or all groups when the model's group is unknown). Any matching window
// within reserveLeft (10 %) of exhaustion puts the account in reserve for that
// group without affecting other groups.
func (s *Service) antigravityStanding(id, model string, now time.Time, st standing) standing {
	group := quotaGroupOf(model)

	var fiveSeen, weekSeen bool

	for _, w := range s.windowsFor(id, now) {
		if group != "" && !strings.HasSuffix(w.Name, " ("+group+")") {
			continue
		}

		used := w.UsedPercent / 100
		if 1-used <= reserveLeft {
			st.reserve = true
		}

		switch {
		case strings.HasPrefix(w.Name, WindowFiveHours+" ("):
			st.measured = true
			if !fiveSeen || used > st.fiveUsed {
				fiveSeen = true
				st.fiveUsed, st.fiveDrain = used, requiredDrain(used, w.ResetsAt, 5*time.Hour, now)
			}

			if used >= hotUsed {
				st.hot = true
			}
		case strings.HasPrefix(w.Name, WindowWeek+" ("):
			st.measured = true
			if !weekSeen || used > st.weekUsed {
				weekSeen = true
				st.weekUsed, st.weekDrain = used, requiredDrain(used, w.ResetsAt, 7*24*time.Hour, now)
			}
		}
	}

	return st
}

// requiredDrain is what is left of a window for each hour until it starts
// again, the rate at which it must be used not to lose any (omp usage-report.ts
// windowRequiredDrain). A window that does not say when it resets is given its
// whole length; the hours are at least a minute's.
func requiredDrain(used float64, resetsAt time.Time, length time.Duration, now time.Time) float64 {
	left := 1 - used
	if left <= 0 {
		return 0
	}

	remaining := length
	if !resetsAt.IsZero() {
		remaining = min(resetsAt.Sub(now), length)
	}

	return left / max(remaining, time.Minute).Hours()
}

// compareStanding orders two accounts as omp's compareUsageRankedCandidatePriority
// does, after blocks: reserve last, a hot five hours after, measured before
// not, then the week's required drain from most, the week's used from least,
// the five hours' drain from most and used from least. Zero keeps their order.
func compareStanding(a, b standing) int {
	if c := cmpBool(a.reserve, b.reserve); c != 0 {
		return c
	}

	if c := cmpBool(a.hot, b.hot); c != 0 {
		return c
	}

	if c := cmpBool(!a.measured, !b.measured); c != 0 {
		return c
	}

	if c := cmp.Compare(b.weekDrain, a.weekDrain); c != 0 {
		return c
	}

	if c := cmp.Compare(a.weekUsed, b.weekUsed); c != 0 {
		return c
	}

	if c := cmp.Compare(b.fiveDrain, a.fiveDrain); c != 0 {
		return c
	}

	return cmp.Compare(a.fiveUsed, b.fiveUsed)
}

// rank orders a runtime's accounts for a request. A conversation whose account
// is warm keeps it first; otherwise the accounts are ranked, ties kept in the
// order given. The conversation is found by its session's pin, or, for a
// runtime that keeps its warm conversations (keepsWarm), by its prefix when
// its session has none (pins.go).
//
// For such a runtime, Claude's, a warm conversation keeps an account in
// reserve: it leaves only on a refusal or a used-up window, which rest the
// account and are seen in tokenAmong, as CLIProxyAPI rebinds a session only on
// an error (sdk/cliproxy/auth/selector.go:1568-1581). This departs from omp,
// which evicts a pin in reserve while a measured sibling is not
// (select.ts:910-956): a move writes the whole conversation again on the new
// account, 300 k tokens at twice the input price for a long one, more quota
// than the reserve protects (issue #2547). A new conversation still goes to
// the ranked account, so the reserve still protects new work. The other
// runtimes keep omp's eviction.
func (s *Service) rank(
	runtime, model, session string, prefix []string, ordered []Account, now time.Time,
) ([]Account, choice) {
	standings := make(map[string]standing, len(ordered))
	for _, a := range ordered {
		standings[a.ID] = s.standingOf(runtime, a.ID, model, now)
	}

	ranked := func() []Account {
		out := slices.Clone(ordered)
		slices.SortStableFunc(out, func(a, b Account) int { return compareStanding(standings[a.ID], standings[b.ID]) })

		return out
	}

	home, reason := s.warmHome(runtime, session, prefix, now)
	if home == "" {
		return ranked(), choice{reason: choseNew}
	}

	at := slices.IndexFunc(ordered, func(a Account) bool { return a.ID == home })
	if at < 0 {
		return ranked(), choice{home: home, reason: choseHomeGone}
	}

	evicted := !keepsWarm(runtime) && standings[home].reserve && slices.ContainsFunc(ordered, func(a Account) bool {
		return a.ID != home && !standings[a.ID].reserve
	})
	if evicted {
		return ranked(), choice{home: home, reason: choseReserve}
	}

	out := make([]Account, 0, len(ordered))
	out = append(out, ordered[at])
	out = append(out, slices.Delete(slices.Clone(ordered), at, at+1)...)

	return out, choice{home: home, reason: reason}
}

func pinKey(runtime, key string) string { return runtime + "\x00" + key }

// warmHome is the account a conversation is on while its cache may be warm, and how it was found: its session's
// pin, else the newest of its last prefix digests that a request was served on.
func (s *Service) warmHome(runtime, session string, prefix []string, now time.Time) (string, string) {
	warm := func(p pin) bool { w := warmFor(runtime); return w == 0 || now.Sub(p.used) < w }

	s.pinsMu.Lock()
	defer s.pinsMu.Unlock()

	if session != "" {
		if p, ok := s.pins[pinKey(runtime, session)]; ok && warm(p) {
			return p.account, chosePinned
		}
	}

	if !keepsWarm(runtime) {
		return "", ""
	}

	for i := len(prefix) - 1; i >= max(0, len(prefix)-prefixLookback); i-- {
		if p, ok := s.prefixes[pinKey(runtime, prefix[i])]; ok && warm(p) {
			return p.account, chosePrefix
		}
	}

	return "", ""
}

// keepPin remembers the account a conversation was served on now, by its session and, for a runtime that keeps its
// warm conversations, by its newest prefix digest, and stores what changed (pins.go). The pins past their time are
// forgotten.
func (s *Service) keepPin(runtime, session string, prefix []string, account string, now time.Time) {
	stores := keepsWarm(runtime) && s.pinQueue != nil

	var saves []StoredPin

	s.pinsMu.Lock()

	if now.Sub(s.pinsPruned) >= pinsPruneEvery || now.Before(s.pinsPruned) {
		s.pinsPruned = now

		for key, p := range s.pins {
			if now.Sub(p.used) >= pinsKept {
				delete(s.pins, key)
			}
		}

		for key, p := range s.prefixes {
			if now.Sub(p.used) >= claudeWarm {
				delete(s.prefixes, key)
			}
		}
	}

	if session != "" {
		key := pinKey(runtime, session)
		p, had := s.pins[key]
		held := pin{account: account, used: now, saved: p.saved}

		if stores && (!had || p.account != account || now.Sub(p.saved) >= pinSaveEvery) {
			held.saved = now
			saves = append(saves, StoredPin{Runtime: runtime, Kind: PinSession, Key: session, AccountID: account, UsedAt: now})
		}

		s.pins[key] = held
	}

	if keepsWarm(runtime) && len(prefix) > 0 {
		newest := prefix[len(prefix)-1]
		s.prefixes[pinKey(runtime, newest)] = pin{account: account, used: now, saved: now}

		if stores {
			saves = append(saves, StoredPin{Runtime: runtime, Kind: PinPrefix, Key: newest, AccountID: account, UsedAt: now})
		}
	}

	s.pinsMu.Unlock()

	s.savePins(saves)
}

// latestLimits is the newer of an account's last limits reading and what its
// last answer said.
func (s *Service) latestLimits(id string) Limits {
	s.limitsMu.Lock()
	entry := s.limits[id]
	s.limitsMu.Unlock()

	latest := entry.heard
	if entry.read && entry.limits.ReadAt.After(latest.ReadAt) {
		latest = entry.limits
	}

	return latest
}

// windowsFor is the newer of an account's last limits reading and what its
// last answer said, while it is trusted; a window whose reset has passed is
// left out, what it holds now not being known.
func (s *Service) windowsFor(id string, now time.Time) []Window {
	latest := s.latestLimits(id)

	if latest.ReadAt.IsZero() || now.Sub(latest.ReadAt) >= quotaTrusted {
		return nil
	}

	var still []Window

	for _, w := range latest.Windows {
		if w.ResetsAt.IsZero() || w.ResetsAt.After(now) {
			still = append(still, w)
		}
	}

	return still
}

// LimitsInHeaders implements LimitHeaders: the Codex backend names its
// primary (five hours) and secondary (week) windows on every answer, each a
// used percentage, its length in minutes and its reset in seconds since 1970
// (omp packages/ai/src/usage/openai-codex.ts parseCodexRateLimitHeaders).
func (c *Codex) LimitsInHeaders(h http.Header) []Window {
	var windows []Window

	for i, key := range []string{"Primary", "Secondary"} {
		prefix := "X-Codex-" + key + "-"

		used, err := strconv.ParseFloat(strings.TrimSpace(h.Get(prefix+"Used-Percent")), 64)
		if err != nil {
			continue
		}

		name := WindowFiveHours
		if minutes, err := strconv.ParseFloat(strings.TrimSpace(h.Get(prefix+"Window-Minutes")), 64); err == nil {
			if minutes > 24*60 {
				name = WindowWeek
			}
		} else if i == 1 {
			name = WindowWeek
		}

		var resetsAt time.Time
		if secs, err := strconv.ParseInt(strings.TrimSpace(h.Get(prefix+"Reset-At")), 10, 64); err == nil && secs > 0 {
			resetsAt = time.Unix(secs, 0).UTC()
		}

		windows = append(windows, Window{Name: name, UsedPercent: percent(used), ResetsAt: resetsAt})
	}

	return windows
}
