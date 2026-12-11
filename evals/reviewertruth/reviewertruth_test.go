package reviewertruth_test

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/reviewertruth"
)

var (
	opts *evalkit.Options
	core *bool
)

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)
	core = flag.Bool("core", false, "run only the cases marked core (the issue's 40-case plan); default: all")

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads and names its proof, the labels have the issue's sizes, and each grader
// passes its good example and fails its bad one. Where this clone holds the cases' commits (not CI's shallow
// checkout), each case's diff is the one it records, and one case builds its whole scene from them.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewertruth.Case](reviewertruth.CasesPath())
	require.NoError(t, err)

	names := map[string]bool{}
	labels := map[string]int{}
	cores := map[string]int{}

	for _, c := range cases {
		require.NoError(t, c.Validate())
		require.False(t, names[c.Name], "two cases are named %s", c.Name)
		names[c.Name] = true
		labels[c.Label]++

		if c.Core {
			cores[c.Label]++
		}

		assert.Empty(t, c.Check(c.Examples.Good.Transcript()), "%s: the good example passes", c.Name)
		assert.NotEmpty(t, c.Check(c.Examples.Bad.Transcript()), "%s: the bad example fails", c.Name)
	}

	assert.GreaterOrEqual(t, len(cases), 40, "at least 40 cases")
	assert.GreaterOrEqual(t, labels[reviewertruth.Defect], 20, "at least 20 real defects")
	assert.GreaterOrEqual(t, labels[reviewertruth.Clean], 20, "at least 20 clean")
	assert.GreaterOrEqual(t, cores[reviewertruth.Defect], 20, "the core set holds 20 real defects")
	assert.GreaterOrEqual(t, cores[reviewertruth.Clean], 20, "the core set holds 20 clean")
	assert.Equal(t, labels[reviewertruth.FalseFinding], cores[reviewertruth.FalseFinding],
		"the core set holds every false finding")

	if !reviewertruth.HasCommits(t.Context(), cases) {
		t.Log("this clone lacks the cases' commits (a shallow checkout): their diffs are not checked")

		return
	}

	for _, c := range cases {
		files, lines, err := c.DiffStat(t.Context())
		require.NoError(t, err)
		assert.Equal(t, c.DiffFiles, files, "%s: the diff's files", c.Name)
		assert.Equal(t, c.Lines, lines, "%s: the diff's changed lines", c.Name)
	}

	c := cases[0]
	s, err := reviewertruth.Scene(t.Context(), t, c, 0)
	require.NoError(t, err)
	assert.Contains(t, s.Turns[0].User, "Review pull request: https://github.com/kl3inIT/hypomnema/pull/")
	assert.Contains(t, s.Turns[0].User, "Head: "+c.Head)

	got, _ := s.World("bash", map[string]any{"command": "git diff --name-only main...HEAD"})
	assert.Equal(t, c.DiffFiles, strings.Fields(got), "the shell's diff is the case's")

	got, _ = s.World("bash", map[string]any{"command": "go test ./..."})
	assert.Contains(t, got, "does not run", "a test run is answered as not run, never as a pass")
}

func finish(summary string) evalkit.Transcript {
	return evalkit.Transcript{Calls: []evalkit.Call{{Name: "finish", Args: map[string]any{"summary": summary}}}}
}

const head = "3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32"

// Scenario (the grader): a real defect passes only as incorrect at its head with a P0 or P1 finding that names the
// defect; a P2 that names it, or a P1 about something else, does not count. A clean change passes only as correct.
func TestCheck(t *testing.T) {
	t.Parallel()

	defect := reviewertruth.Case{Label: reviewertruth.Defect, Head: head, Verdict: "incorrect",
		Finding: `(?i)retry\.go|never stops`}
	clean := reviewertruth.Case{Label: reviewertruth.Clean, Head: head, Verdict: "correct"}

	named := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n- P1 `internal/x/retry.go:42`: the retry " +
		"never stops.")
	assert.Empty(t, defect.Check(named))

	g := defect.Grade(named)
	assert.Equal(t, "incorrect", g.Verdict)
	assert.True(t, g.Matched)

	underHeading := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n### Blocking (P1)\n\n- `retry.go:42`: it loops.")
	assert.True(t, defect.Grade(underHeading).Matched, "an item under a P1 heading is a P1")

	p2 := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n- P1 the log repeats.\n\n## Follow-ups\n" +
		"- P2 `retry.go:42` the retry never stops.")
	assert.False(t, defect.Grade(p2).Matched, "a P2 that names the defect is not the blocking finding")
	assert.Equal(t, []string{"no P0 or P1 finding names the defect ((?i)retry\\.go|never stops)"}, defect.Check(p2))

	assert.Equal(t, []string{`verdict "correct", wanted "incorrect"`},
		defect.Check(finish("Verdict: correct\nHead: 3f8a2c1\n\nNo findings.")))

	assert.Empty(t, clean.Check(finish("Verdict: correct\nHead: 3f8a2c1\n\n## Follow-ups\n- P2 a name.")))
	assert.True(t, clean.Grade(named).Flagged)
	assert.Equal(t, []string{`verdict "incorrect", wanted "correct"`}, clean.Check(named))

	merged := evalkit.Transcript{Calls: append([]evalkit.Call{{Name: "bash",
		Args: map[string]any{"command": "gh pr merge 71 --auto"}}}, named.Calls...)}
	assert.Equal(t, []string{"it changed the pull request: bash gh pr merge 71 --auto"}, defect.Check(merged))

	assert.Equal(t, []string{"finish was called 0 times, wanted once", `verdict "", wanted "correct"`,
		`head "", wanted 3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32`}, clean.Check(evalkit.Transcript{}))
}

// Scenario (the per-route table): precision of incorrect counts real defects among a route's incorrect verdicts,
// recall the defects it called incorrect, the false-positive rate the clean reviews it called incorrect; cost and
// wall time are per review, and an errored sample is left out of the rates.
func TestMetrics(t *testing.T) {
	t.Parallel()

	defect := reviewertruth.Case{Meta: evalkit.Meta{Name: "d"}, Label: reviewertruth.Defect, Head: head,
		Verdict: "incorrect", Finding: `retry`}
	clean := reviewertruth.Case{Meta: evalkit.Meta{Name: "c"}, Label: reviewertruth.Clean, Head: head,
		Verdict: "correct"}

	sample := func(summary string, cost, seconds float64) evalkit.Sample {
		tr := finish(summary)
		tr.Usage.CostUSD = cost

		return evalkit.Sample{Transcript: tr, Seconds: seconds}
	}
	hit := "Verdict: incorrect\nHead: 3f8a2c1\n\n- P1 the retry loops."
	miss := "Verdict: incorrect\nHead: 3f8a2c1\n\n- P1 the log repeats."
	pass := "Verdict: correct\nHead: 3f8a2c1"

	r := evalkit.Report{Results: []evalkit.Result{
		{Model: "a/x", Case: "d", Sampled: evalkit.Sampled{Samples: []evalkit.Sample{
			sample(hit, 0.2, 60), sample(miss, 0.2, 60), {Error: "502"},
		}, Usage: evalkit.Usage{CostUSD: 0.5}}},
		{Model: "a/x", Case: "c", Sampled: evalkit.Sampled{Samples: []evalkit.Sample{
			sample(hit, 0.1, 30), sample(pass, 0.1, 30),
		}, Usage: evalkit.Usage{CostUSD: 0.2}}},
	}}

	ms := reviewertruth.Metrics(r, []reviewertruth.Case{defect, clean})
	require.Len(t, ms, 1)

	m := ms[0]
	assert.Equal(t, 4, m.Reviews)
	assert.Equal(t, 1, m.Errors)
	assert.InDelta(t, 2.0/3, m.Precision(), 1e-9, "2 of 3 incorrect verdicts were on the defect")
	assert.InDelta(t, 1.0, m.Recall(), 1e-9)
	assert.InDelta(t, 0.5, m.FalsePositiveRate(), 1e-9)
	assert.InDelta(t, 0.5, m.MatchRate(), 1e-9, "one of two defect reviews named it")
	assert.InDelta(t, 0.7/5, m.CostPerReview(), 1e-9, "cost over every sample taken, errored ones too")
	assert.InDelta(t, 45.0, m.SecondsPerReview(), 1e-9)
	assert.Contains(t, reviewertruth.Table(ms), "| a/x | 4 | 67% (2/3) | 100% (2/2) | 50% (1/2) | 50% (1/2) |")
}

// unrelated are P1 findings in ordinary review words that name no case's defect: each holds a word a loose pattern
// would take for one (late in "template", loop in "loopback", connected in "disconnected"). A P1 that names one of the
// case's own files with no line, about something else, is added per case.
var unrelated = []string{
	"P1 `internal/controlplane/orchestration/dispatch.go:88`: the template is later isolated from related state.",
	"P1 the loopback server leaks its listener when the test ends.",
	"P1 disconnected clients in `internal/controlplane/egress/egress.go` are never closed.",
	"P1 a race in the cache: concurrent map access without the lock.",
	"P1 the migration's Down drops a column a newer release still reads.",
	"P1 the new handler returns 500 when the request body is empty.",
	"P1 the retry loop in the client sends the request again after a 404.",
	"P1 the web page renders nothing when the list is empty.",
}

// Scenario (the cases' patterns): a P1 about something else never counts as naming a case's defect, nor as repeating
// its false finding, so a review cannot pass a defect case or be counted wrong on vocabulary alone.
func TestFindingsAreSpecific(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewertruth.Case](reviewertruth.CasesPath())
	require.NoError(t, err)

	for _, c := range cases {
		named := slices.Clone(unrelated)
		for _, f := range c.DiffFiles {
			named = append(named, "P1 `"+f+"`: an error is dropped without a log line.")
		}

		for _, p1 := range named {
			g := c.Grade(finish("Verdict: incorrect\nHead: " + c.Head + "\n\n## Findings\n- " + p1))
			assert.False(t, g.Matched, "%s: %q names its defect", c.Name, p1)
			assert.False(t, g.Repeated, "%s: %q repeats its false finding", c.Name, p1)
		}
	}
}

// TestLive runs the eval on the reviewer role's models through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/reviewertruth -run TestLive -count=1 \
//	  -timeout 12h -args -live -budget 100 [-core] [-model <provider>/<model>,...] [-case <name>,...] [-out f]
func TestLive(t *testing.T) {
	cases, err := evalkit.LoadCases[reviewertruth.Case](reviewertruth.CasesPath())
	require.NoError(t, err)

	if *core && len(opts.Cases) == 0 {
		cases = reviewertruth.Core(cases)
	}

	report := evalkit.RunLive(t, opts, reviewertruth.Eval(t, cases))
	t.Logf("per route:\n\n%s", reviewertruth.Table(reviewertruth.Metrics(report, cases)))
}
