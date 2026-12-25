package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// A node the control plane has not answered for SilenceLimit releases the workers it was permitted to, and no other
// (issue #2929, row 4; Nomad's stop_on_client_after, client/heartbeatstop.go). The permission is kept with the
// Dispatch in statedb, for the epoch held, so it outlives a restart of the daemon; the count does not.

// errReleaseDue ends a connection, or the wait for the next one, because the limit passed: what the control plane
// hears next is a hello with what the node still holds.
var errReleaseDue = errors.New("the control plane left the node without an answer for its limit")

// instant is one moment on the two clocks silence is measured with. The monotonic clock stops while a Linux machine
// sleeps; the wall clock may be set.
type instant struct {
	mono time.Duration
	wall time.Time
}

// since is the time from earlier to t, on the clock that shows more.
func (t instant) since(earlier instant) time.Duration {
	return max(t.mono-earlier.mono, t.wall.Sub(earlier.wall))
}

// SilenceClocks are the clocks silence is measured with and the ticks it is measured at.
type SilenceClocks struct {
	Now   func() (mono time.Duration, wall time.Time)
	Ticks func() (ticks <-chan time.Time, stop func())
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

// answered records that the control plane answered a heartbeat sent at sent.
func (d *Daemon) answered(sent instant) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if sent.mono >= d.answeredAt.mono {
		d.answeredAt = sent
	}
}

// heartbeatAcked records the answer to the oldest heartbeat of the session that has none: the control plane answers
// them one by one, in the order sent, and the answer does not name its heartbeat.
func (d *Daemon) heartbeatAcked() {
	d.mu.Lock()
	if len(d.unanswered) == 0 {
		d.mu.Unlock()

		return
	}

	sent := d.unanswered[0]
	d.unanswered = d.unanswered[1:]
	d.mu.Unlock()

	d.answered(sent)
}

func (d *Daemon) silence() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.clock().since(d.answeredAt)
}

// permittedNow lists the Dispatches to release now: none before the limit, and then those with a permission whose
// worker has not ended.
func (d *Daemon) permittedNow(ctx context.Context) ([]statedb.Dispatch, time.Duration, error) {
	silence := d.silence()
	if silence < SilenceLimit {
		return nil, silence, nil
	}

	held, err := d.db.List(ctx)
	if err != nil {
		return nil, silence, err
	}

	var out []statedb.Dispatch
	for _, h := range held {
		if h.State == statedb.StateAccepted && h.ReleasePermitted {
			out = append(out, h)
		}
	}

	return out, silence, nil
}

func (d *Daemon) releaseDue(ctx context.Context) bool {
	permitted, _, err := d.permittedNow(ctx)

	return err == nil && len(permitted) > 0
}

// untilReleaseDue runs do, whose context is canceled once a release is due; one due already keeps do from running.
func (d *Daemon) untilReleaseDue(ctx context.Context, do func(ctx context.Context)) {
	if d.releaseDue(ctx) {
		return
	}

	ctx, cancel := context.WithCancelCause(ctx)
	ticks, stop := d.silenceTicks()

	var watch sync.WaitGroup
	watch.Go(func() {
		defer stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				if d.releaseDue(ctx) {
					cancel(errReleaseDue)

					return
				}
			}
		}
	})

	do(ctx)
	cancel(nil)
	watch.Wait()
}

// releasePermitted releases the workers whose release is due, as a release at hello does, and forgets their
// Dispatches. It runs between connections, so no answer to a hello can take one back meanwhile. A Dispatch whose
// worker ended stays held until its final report is answered. A release does not prove that a worker stopped.
func (d *Daemon) releasePermitted(ctx context.Context) error {
	permitted, silence, err := d.permittedNow(ctx)
	if err != nil || len(permitted) == 0 {
		return err
	}

	// Together, as one release may take seconds and the control plane's limit is 2 minutes after the node's.
	gone, errs := make([]bool, len(permitted)), make([]error, len(permitted))

	var releases sync.WaitGroup
	for i, h := range permitted {
		releases.Go(func() {
			d.releaseWorker(h.ID)
			gone[i], errs[i] = d.db.RemoveUnlessEnded(context.WithoutCancel(ctx), h.ID)
		})
	}
	releases.Wait()

	var ids []string
	for i, h := range permitted {
		if gone[i] {
			ids = append(ids, h.ID)
		}
	}

	if len(ids) > 0 {
		d.logger.WarnContext(ctx, "no answer from the control plane for the node's limit; released the workers it had "+
			"permitted, without proof that they stopped",
			slog.String("event", "node.silence_released"), slog.Any("dispatch_ids", ids),
			slog.Duration("silence", silence))
	}

	return errors.Join(errs...)
}

// permission keeps what a committed answer to the lease beat r said of releasing its Dispatch's worker.
func (d *Daemon) permission(ctx context.Context, r nodeproto.Report, said string) error {
	var err error
	if said == nodeproto.SilentReleaseOff {
		err = d.db.WithdrawReleases(ctx, r.DispatchID, r.Epoch)
	} else {
		err = d.db.PermitRelease(ctx, r.DispatchID, r.Epoch, said == nodeproto.SilentReleasePermitted)
	}

	if err != nil {
		return fmt.Errorf("keeping the release permission of %s: %w", r.DispatchID, err)
	}

	return nil
}
