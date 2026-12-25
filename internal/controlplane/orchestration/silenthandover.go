package orchestration

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// silentNodes is what this control-plane process knows of silent nodes.
type silentNodes struct {
	on bool
	// mono is the monotonic time since this process's start.
	mono func() time.Duration
}

func newSilentNodes(clock platform.Clock) *silentNodes {
	start := clock.Now()

	return &silentNodes{mono: func() time.Duration { return clock.Now().Sub(start) }}
}

// PermitReleases computes which live Dispatches a silent node may release.
func (s *Service) PermitReleases(context.Context) error { return nil }

// Why a Task on a silent node stays there, as the hand-over's notice says it.
const (
	stayNamed   = "it names this node"
	stayRequest = "a request of its worker to a service waits for an answer or was approved"
)
