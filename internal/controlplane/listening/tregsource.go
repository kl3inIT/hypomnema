package listening

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
)

// BackendTreg reads a source through treg.to's free calls.
const BackendTreg = "treg"

const (
	tregHourCalls   = 50
	tregDayCalls    = 200
	tregSearchCalls = 10
)

// Treg is the control plane's client of treg.to (treg.Client).
type Treg interface {
	Call(ctx context.Context, req treg.CallRequest) (treg.Answer, error)
}

type tregSource struct{ id string }

var tregSources = map[string]tregSource{}

func tregCall(context.Context, Treg, string, tregSource, Request) (treg.Answer, error) {
	return treg.Answer{}, nil
}

// WithTreg is platforms with treg's backend.
func WithTreg(platforms []Platform, _ Treg) []Platform { return platforms }
