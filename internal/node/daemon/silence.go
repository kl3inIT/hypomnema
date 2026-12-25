package daemon

import "time"

// instant is one moment on the two clocks silence is measured with. The monotonic clock stops while a Linux machine
// sleeps; the wall clock may be set.
type instant struct {
	mono time.Duration
	wall time.Time
}

func systemClock() func() instant {
	start := time.Now()

	return func() instant {
		now := time.Now()

		return instant{mono: now.Sub(start), wall: now.Round(0)}
	}
}

func tickSilence() (<-chan time.Time, func()) {
	t := time.NewTicker(silenceEvery)

	return t.C, t.Stop
}
