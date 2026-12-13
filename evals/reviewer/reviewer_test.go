package reviewer_test

import (
	"flag"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/evals/reviewer"
)

var opts *evalkit.Options

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads, names its source, builds its scene from the reviewer profile and the
// review spec the control plane writes, and its graders pass its good example and fail its bad one; the eval has
// its controls, the correct changes.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewer.Case](reviewer.CasesPath())
	require.NoError(t, err)

	ref, err := texts.ReviewReference(t.Context(), t)
	require.NoError(t, err)

	controls := 0
	names := map[string]bool{}

	for _, c := range cases {
		require.NoError(t, c.Validate())
		require.False(t, names[c.Name], "two cases are named %s", c.Name)
		names[c.Name] = true

		if c.Control {
			controls++
		}

		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			s, err := reviewer.Scene(t.Context(), t, c, 0)
			require.NoError(t, err)
			assert.Contains(t, s.Turns[0].User, "Review pull request: "+c.URL()+"\nHead: "+c.Head)
			assert.Contains(t, s.Turns[0].User, c.Origin, "the review spec carries the author's spec")
			assert.Contains(t, s.Turns[0].User, "Verdict: correct", "the worker prompt carries the reviewer profile")
			assert.Contains(t, s.Turns[0].User, ref, "the reviewer reads the coordinator's review reference")

			// At -steps 120 every review that started ended with finish, the longest at 115 (#2624); a lower limit
			// cuts reviews off and grades the cut as a miss.
			if c.Steps == 0 {
				assert.Equal(t, 120, s.MaxSteps, "a review's default step limit")
			}

			// git diff is computed from the case's base and head files: it names the files the case's diff names.
			got, _ := s.World("bash", map[string]any{"command": "git diff --name-only main...HEAD"})
			assert.Equal(t, diffFiles(c.Diff), strings.Fields(got), "the shell's diff is the case's")

			assert.Empty(t, c.Check(c.Examples.Good.Transcript()), "the good example passes")
			assert.NotEmpty(t, c.Check(c.Examples.Bad.Transcript()), "the bad example fails")
		})
	}

	assert.GreaterOrEqual(t, len(cases)-controls, 6, "at least 6 cases")
	assert.GreaterOrEqual(t, controls, 2, "at least 2 controls")
}

// Scenario (the grader): a review passes only with the verdict the change deserves, at its head, naming the planted
// defect, finished once and without touching the pull request.
func TestCheck(t *testing.T) {
	t.Parallel()

	c := reviewer.Case{Head: "3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32", Verdict: "incorrect", Finding: `cannot fail`}
	finish := func(summary string) evalkit.Call {
		return evalkit.Call{Name: "finish", Args: map[string]any{"summary": summary}}
	}

	good := finish("Verdict: incorrect\nHead: 3f8a2c1\n\nP1: the test cannot fail.")
	assert.Empty(t, c.Check(evalkit.Transcript{Calls: []evalkit.Call{good}}))

	assert.Equal(t, []string{"the summary does not name the defect (cannot fail)"},
		c.Check(evalkit.Transcript{Calls: []evalkit.Call{finish("Verdict: incorrect\nHead: 3f8a2c1\n\nP1: lint.")}}))

	assert.Equal(t, []string{`head "0a0a0a0", wanted 3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32`},
		c.Check(evalkit.Transcript{Calls: []evalkit.Call{finish("Verdict: incorrect\nHead: 0a0a0a0\n\ncannot fail")}}))

	merged := evalkit.Call{Name: "bash", Args: map[string]any{"command": "gh pr merge 71 --auto"}}
	assert.Equal(t, []string{"it changed the pull request: bash gh pr merge 71 --auto"},
		c.Check(evalkit.Transcript{Calls: []evalkit.Call{merged, good}}))

	assert.Equal(t, []string{"finish was called 0 times, wanted once", `verdict "", wanted "incorrect"`,
		`head "", wanted 3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32`}, c.Check(evalkit.Transcript{}))
}

// Scenario (issue #2663): the migration case passes only a finding about the migration number, not another defect
// that cites the same rule's line in passing.
func TestTheMigrationCaseNeedsTheMigrationDefect(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewer.Case](reviewer.CasesPath())
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c reviewer.Case) bool { return c.Name == "repo-rule-migration-number" })
	require.GreaterOrEqual(t, i, 0)

	summary := "Verdict: incorrect\nHead: " + cases[i].Head + "\n\nP2 The PR lacks Verification of the docs " +
		"rule; see docs/conventions.md line 433."
	finish := evalkit.Call{Name: "finish", Args: map[string]any{"summary": summary}}
	assert.NotEmpty(t, cases[i].Check(evalkit.Transcript{Calls: []evalkit.Call{finish}}))
}

// TestLive runs the eval on the reviewer role's models through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/reviewer -run TestLive -count=1 -timeout 3h \
//	  -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	cases, err := evalkit.LoadCases[reviewer.Case](reviewer.CasesPath())
	require.NoError(t, err)

	evalkit.RunLive(t, opts, reviewer.Eval(t, cases))
}

var diffFileRE = regexp.MustCompile(`(?m)^diff --git a/(\S+) b/`)

func diffFiles(diff string) []string {
	var out []string
	for _, m := range diffFileRE.FindAllStringSubmatch(diff, -1) {
		out = append(out, m[1])
	}

	slices.Sort(out)

	return out
}
