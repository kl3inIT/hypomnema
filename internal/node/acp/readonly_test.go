package acp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Scenario (issue #2262, acceptance 4): a fork's review is offered to an ACP agent. omp and opencode run every tool
// they are given without asking, so none can be held to reading: the node refuses the offer before any agent runs.
func TestAnACPAgentRefusesAReadOnlyReview(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")

	for _, runtime := range []string{"omp", "opencode"} {
		d := g.dispatch(runtime, "")
		d.Offer.ReadOnly = true

		_, err := g.rt.Prepare(t.Context(), d)
		require.ErrorContains(t, err, "cannot run a read-only review", runtime)
	}
}
