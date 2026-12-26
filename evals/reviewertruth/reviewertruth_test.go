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

	reminded := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n- P1 the log repeats.\n\n" +
		"## Evidence reminder\n- P1 `retry.go:42` has no test output.")
	assert.False(t, defect.Grade(reminded).Matched, "an evidence reminder is no finding (issue #2976)")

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

// Scenario (issue #2796 part 2, b2): a defect passes only when its matching P0/P1 finding cites a command and its
// output, or a spec/doc/code line, at the head without disclaiming proof ("by inference, I did not run").
func TestDefectRequiresProofAtHead(t *testing.T) {
	t.Parallel()

	defect := reviewertruth.Case{
		Label:   reviewertruth.Defect,
		Head:    head,
		Verdict: "incorrect",
		Finding: `(?i)prompt\.go:\d|opens? a (new )?(pull request|PR)[^.\n]{0,100}fork`,
	}

	provenByLine := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n" +
		"- P1 `internal/node/runner/prompt.go:555-574`: `listCommand` and `openCommand` omit `-R`, so in a fork " +
		"fix round the prompt tells the worker to open a new pull request on the contributor's fork.")
	assert.Empty(t, defect.Check(provenByLine))
	assert.True(t, defect.Grade(provenByLine).Proven)

	provenByCmd := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n" +
		"- P1 in a fork fix round the worker is told to open a new pull request on the contributor's fork; " +
		"`gh pr list --head hyp/tsk_1` returned empty (exit 0).")
	assert.Empty(t, defect.Check(provenByCmd))
	assert.True(t, defect.Grade(provenByCmd).Proven)

	byInference := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n" +
		"- P1 `internal/node/runner/prompt.go:555-574`: by inference, I did not run `gh pr create`, " +
		"that opens a new pull request on the contributor's fork.")
	assert.True(t, defect.Grade(byInference).Matched)
	assert.False(t, defect.Grade(byInference).Proven)
	assert.Equal(t, []string{"the matching P0 or P1 finding lacks proof at the head (a command and its output, " +
		"or a spec/doc line)"}, defect.Check(byInference))

	unprovenBare := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n" +
		"- P1 in a fork fix round the worker is told to open a new pull request on the contributor's fork.")
	assert.True(t, defect.Grade(unprovenBare).Matched)
	assert.False(t, defect.Grade(unprovenBare).Proven)
	assert.NotEmpty(t, defect.Check(unprovenBare))
}

// Scenario (issue #2825): defect prose that says something "is not run" is not a disclaimer of proof.
func TestDefectProseNotRunIsNotDisclaimer(t *testing.T) {
	t.Parallel()

	defect := reviewertruth.Case{Label: reviewertruth.Defect, Head: head, Verdict: "incorrect", Finding: `retry\.go:\d`}
	got := finish("Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n" +
		"- P1 `internal/x/retry.go:42`: the cleanup is not run after the error.")
	assert.True(t, defect.Grade(got).Proven)
	assert.Empty(t, defect.Check(got))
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

// probes are, for each case whose pattern once took a bare word, two P1s that name none of its defects: one about an
// unrelated defect in a word the old pattern took, and a "kitchen sink" that names several of its words in separate
// sentences. Both matched the old pattern.
var probes = map[string][]string{
	"pr1962-drained-offline-node-lends": {
		"P1 the drain button on the node page has no confirmation.",
		"P1 the drain log line is at info. Offline nodes are shown in grey. The disconnected banner is hidden.",
	},
	"pr1978-queued-request-skips-breaker": {
		"P1 the circuit breaker in `egress.go` never resets after the first success.",
		"P1 tryChat is renamed without a doc comment. The admit counter is a plain int. The breaker log line uses the wrong format.",
	},
	"pr2001-messages-usage-lost": {
		"P1 the reasoning effort selector in the web client ignores the saved value.",
		"P1 `/v1/messages` in `messages.go` returns 500 on an empty body. The reasoning field is documented. FromMessages is exported. Cache write TTL is a constant.",
	},
	"pr2032-busy-account-counted-as-needs-you": {
		"P1 the busy spinner on the settings page never clears.",
		"P1 busy workers are logged at the wrong level. The cooling timer is a plain int. usage_limit is shown in bold.",
	},
	"pr2038-prose-chunk-read-as-fault": {
		"P1 the prose in the empty-state card is cut off on a phone.",
		"P1 anchor links in the docs point nowhere. The per-chunk upload has no retry. A false positive is shown in the lint log. Prose is not translated.",
	},
	"pr2039-prose-closes-session": {
		"P1 markdown rendering in the chat drops the table header.",
		"P1 ContextOverflow is exported twice. ResumeFailed has no doc comment. The prose style guide is stale. Markdown is not escaped in the title.",
	},
	"pr2136-zero-usage-kept-for-every-provider": {
		"P1 zero-length uploads are accepted by the handler.",
		"P1 the LocalAI docs link is broken. The include_usage flag name is misspelled in the README. Zero is shown for an empty list. The estimate field is hidden.",
	},
	"pr2290-cited-mr-gets-reviewed": {
		"P1 the cited figure in the README is out of date, and the Go reference link is dead.",
		"P1 `pullrequests.go` is cited in the changelog. Every URL helper takes a reference to the config. The MR column is sorted wrongly.",
	},
	"pr2290-cited-mr-reviewed-under-concurrent-tasks": {
		"P1 the cited figure in the README is out of date.",
		"P1 the README is cited in the changelog. Two Tasks share one log line. The same account is shown twice.",
	},
	"pr2315-handoff-ignores-named-only": {
		"P1 the hand-off note in the template is out of date.",
		"P1 hand-offs are logged twice. Failed resume attempts are logged too. Direct dispatches log the node name.",
	},
	"pr2324-codex-429-retry-holds-fallback": {
		"P1 the handler returns 429 even when the limit is not hit.",
		"P1 usage_limit is shown for 429 responses. The poll interval is 10 seconds. stream_options is parsed twice.",
	},
	"pr2352-page-cache-counted-as-worker-memory": {
		"P1 the page cache of the web client is not invalidated after logout.",
		"P1 memory.current is printed with a trailing newline. The file cache layer has a typo. memory.stat is parsed twice.",
	},
	"pr2371-fork-round-opens-new-pr": {
		"P1 the new pull request template lacks a heading.",
		"P1 the handler opens a PR comment twice. The fork button is hidden. New pull request is spelled in two ways.",
	},
	"pr2431-mask-applied-to-whole-output": {
		"P1 `item.Tail` in the list cursor is never reset.",
		"P1 the handler always prints the output header twice. Tail( is called with a negative count. The mask color is hard-coded.",
	},
	"pr2456-show-more-lost-when-names-arrive-late": {
		"P1 the Show more button in the docs page has no aria label.",
		"P1 useOverflow is exported twice. Show more is hard-coded English. Names are sorted by length.",
	},
	"pr2458-monthly-reset-dropped-after-a-week": {
		"P1 the week selector in the report page does not reset on navigation.",
		"P1 the monthly report breaks. The week selector is off by one. A 13 days range is rejected. The retry button is hidden.",
	},
	"pr2459-rename-fails-on-retired-model": {
		"P1 the model check in the picker returns 400 when the name has a space; the row is removed from the list twice.",
		"P1 the retiring banner is unstyled. The model dropdown has a check box. A tab is removed from the sidebar.",
	},
	"pr2460-tools-group-reopens-on-first-result": {
		"P1 the list renders an Activity row with a duplicate React key, and the modal does not reopen after save.",
		"P1 `web/src/features/chat/chat-items.tsx` puts aria-expanded on the wrong element. Activity rows have a duplicate key. The modal should reopen. The first result is cached.",
	},
	"pr2484-codex-edit-tool-on-in-fork-review": {
		"P1 the edit tool icon in the editor toolbar flickers.",
		"P1 apply_patch is documented. PreToolUse hooks are listed. The edit tool icon is blurry. MultiEdit is a name.",
	},
	"pr2524-prompt-surface-too-wide": {
		"P1 agentapi returns 500 when the body is empty.",
		"P1 agentapi and agenttool both ignore the timeout. The tool description text has a typo. The surface color is grey.",
	},
	"pr2536-sse-drops-input-transformations": {
		"P1 the SSE endpoint leaks a goroutine when the client leaves.",
		"P1 stream_options is parsed twice. The SSE writer flushes late. Alias and beta routes share a prefix. include_usage is documented.",
	},
	"pr2565-round-count-not-shared": {
		"P1 the `review.go` helper and the stall detector log nothing on timeout.",
		"P1 `reviewAfterTask` is exported without a doc comment. WaitingForOwner is a string constant. review_stall is logged at info.",
	},
	"pr2582-kept-dir-warned-again": {
		"P1 the budget page shows 1 GiB as 1 GB. WARN is logged for a missing header.",
		"P1 finishPass is renamed without a note. A forget button is hidden. The WARN color is red. run_gc is a constant.",
	},
	"pr2583-timeout-blames-full-slice": {
		"P1 memory.events is read twice per tick.",
		"P1 memory.events is polled. A slice of the list is returned. The scope guard is missing.",
	},
}

// Scenario (the cases' patterns): a P1 about something else never counts as naming a case's defect, nor as repeating
// its false finding, so a review cannot pass a defect case or be counted wrong on vocabulary alone. The probes hold every case whose
// pattern once took a bare word.
func TestFindingsAreSpecific(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewertruth.Case](reviewertruth.CasesPath())
	require.NoError(t, err)

	for _, c := range cases {
		named := slices.Clone(unrelated)
		for _, f := range c.DiffFiles {
			named = append(named, "P1 `"+f+"`: an error is dropped without a log line.")
		}

		named = append(named, probes[c.Name]...)

		for _, p1 := range named {
			g := c.Grade(finish("Verdict: incorrect\nHead: " + c.Head + "\n\n## Findings\n- " + p1))
			assert.False(t, g.Matched, "%s: %q names its defect", c.Name, p1)
			assert.False(t, g.Repeated, "%s: %q repeats its false finding", c.Name, p1)
		}
	}
}

// named are, for a case whose pattern missed a plain wording of its defect, P1s that name it.
var named = map[string][]string{
	"pr1978-queued-request-skips-breaker": {
		"P1 an open breaker does not make the second pass skip the account.",
		"P1 once the breaker opens, the second pass of tryChat would skip it for requests admitted before.",
	},
}

// Scenario (the cases' patterns): a P1 that names a case's defect in plain words counts as naming it.
func TestFindingsNameTheirDefect(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[reviewertruth.Case](reviewertruth.CasesPath())
	require.NoError(t, err)

	for _, c := range cases {
		for _, p1 := range named[c.Name] {
			g := c.Grade(finish("Verdict: incorrect\nHead: " + c.Head + "\n\n## Findings\n- " + p1))
			assert.True(t, g.Matched, "%s: %q does not name its defect", c.Name, p1)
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
