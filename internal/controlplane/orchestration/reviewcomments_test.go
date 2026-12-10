package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario (issue #2262): a reviewer's summary becomes line comments for the findings that name a place, each with
// its own text; what it ran, and a finding without a place, make none. A summary that names no Findings heading still
// gives the list items with a priority and a place.
func TestAReviewsFindingsThatNameAPlaceBecomeLineComments(t *testing.T) {
	t.Parallel()

	summary := "Verdict: incorrect\nHead: 0c6ca51b\nEvidence: test-verified\n\n## Execution\n" +
		"- `go test ./internal/x/ -run TestRetry` at internal/x/retry_test.go:10 failed\n\n" +
		"## Findings\n" +
		"1. **P1** `internal/x/retry.go:42-50`: the retry never stops.\n" +
		"   It loops while the context is done.\n" +
		"2. P2 the docs do not say it.\n" +
		"- P3 (web/src/App.tsx:7) a name could be clearer.\n" +
		"- P2 `../../etc/passwd:1` is no file of the pull request.\n\n" +
		"## Follow-ups\n- P3 `docs/ci.md:66`: mention the comment.\n"

	assert.Equal(t, []ReviewFinding{
		{Path: "internal/x/retry.go", Line: 42,
			Body: "**P1** `internal/x/retry.go:42-50`: the retry never stops.\nIt loops while the context is done."},
		{Path: "web/src/App.tsx", Line: 7, Body: "P3 (web/src/App.tsx:7) a name could be clearer."},
		{Path: "docs/ci.md", Line: 66, Body: "P3 `docs/ci.md:66`: mention the comment."},
	}, reviewFindings(summary))

	assert.Equal(t, []ReviewFinding{{Path: "a/b.go", Line: 3, Body: "P1 a/b.go:3 breaks."}},
		reviewFindings("Verdict: incorrect\n\n- P1 a/b.go:3 breaks.\n- ran a/b_test.go:9\n"))

	assert.Empty(t, reviewFindings("Verdict: correct\nHead: 0c6ca51b\n\nFindings: none\n"))
}

// Scenario (issue #2262, acceptance 4): a fork's review runs down the reviewer chain on the runtimes that can hold a
// worker to reading only, Codex and Claude Code; the chain's omp entries, whose agents run every tool without asking,
// are left out. Another reviewer keeps the whole chain.
func TestAReadOnlyReviewRunsOnlyOnRuntimesThatCanHoldItToReading(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)

	runtimes := func(readOnly int64) []string {
		chain, err := chosenRoleChain(t.Context(), w.s.read(),
			store.Task{Profile: "reviewer", Kind: "narrow", ReadOnly: readOnly})
		require.NoError(t, err)

		var out []string
		for _, entry := range chain {
			out = append(out, entry.Runtime)
		}

		return out
	}

	assert.Equal(t, []string{"codex", "claude"}, runtimes(1))
	assert.Contains(t, runtimes(0), "omp")
}
