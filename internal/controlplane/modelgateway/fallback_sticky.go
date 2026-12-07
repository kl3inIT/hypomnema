package modelgateway

import (
	"sync"
	"time"
)

// A Bot chat whose primary model refused for a rate or usage limit is pinned to the fallback that answered, so the
// next requests keep that fallback's prompt cache warm (issues #1930 and #2282). The pin ends 10 minutes after its
// last use or 30 minutes after it was made, whichever is first; using it never moves when it was made (OpenClaw
// src/agents/model-fallback-sticky.ts:12-13 IDLE_WINDOW_MS and HARD_CAP_MS, :100-107 stuckAtMs kept on reuse).
const (
	fallbackPinIdle = 10 * time.Minute
	fallbackPinCap  = 30 * time.Minute
)

type fallbackPinKey struct {
	keyID   string
	primary string
}

type fallbackPin struct {
	model string
	made  time.Time
	used  time.Time
}

func (p fallbackPin) live(now time.Time) bool {
	return now.Sub(p.used) <= fallbackPinIdle && now.Sub(p.made) <= fallbackPinCap
}

// fallbackPins remembers which fallback model a Bot chat was pinned to after its primary's limit.
type fallbackPins struct {
	mu   sync.Mutex
	pins map[fallbackPinKey]fallbackPin
}

func newFallbackPins() *fallbackPins {
	return &fallbackPins{pins: map[fallbackPinKey]fallbackPin{}}
}

// get returns the pinned fallback model while the pin is live, and forgets it once it is not.
func (f *fallbackPins) get(keyID, primary string, now time.Time) (string, bool) {
	if f == nil || keyID == "" || primary == "" {
		return "", false
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	k := fallbackPinKey{keyID: keyID, primary: primary}
	p, ok := f.pins[k]
	if !ok {
		return "", false
	}

	if !p.live(now) {
		delete(f.pins, k)

		return "", false
	}

	return p.model, true
}

// set pins (keyID, primary) to fallbackModel, made at now, and forgets pins that ended.
func (f *fallbackPins) set(keyID, primary, fallbackModel string, now time.Time) {
	if f == nil || keyID == "" || primary == "" || fallbackModel == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for k, p := range f.pins {
		if !p.live(now) {
			delete(f.pins, k)
		}
	}

	f.pins[fallbackPinKey{keyID: keyID, primary: primary}] = fallbackPin{model: fallbackModel, made: now, used: now}
}

// touch notes a use of the pin to fallbackModel at now; when it was made stays.
func (f *fallbackPins) touch(keyID, primary, fallbackModel string, now time.Time) {
	if f == nil || keyID == "" || primary == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	k := fallbackPinKey{keyID: keyID, primary: primary}
	if p, ok := f.pins[k]; ok && p.model == fallbackModel && p.live(now) {
		p.used = now
		f.pins[k] = p
	}
}

// clear removes any active pin for (keyID, primary).
func (f *fallbackPins) clear(keyID, primary string) {
	if f == nil || keyID == "" || primary == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.pins, fallbackPinKey{keyID: keyID, primary: primary})
}

// pinsFallback says a primary's failure pins the fallback that answered: a rate limit or a used-up allowance only
// (OpenClaw records a sticky fallback only after a `rate_limit` attempt, model-fallback-sticky.ts:89-98). Any other
// failure moves that request on without a pin, so the next request tries the primary again.
func pinsFallback(code CoolingCode) bool {
	return code == CoolingRateLimit || code == CoolingUsageLimit
}
