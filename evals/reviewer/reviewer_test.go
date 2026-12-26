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
			assert.Contains(t, s.Turns[0].User, "Verdict: correct", "the worker prompt carries the reviewer profile")

			switch {
			case c.Outside:
				assert.Contains(t, s.Turns[0].User, c.Diff, "the spec carries the merge request's diff")
				assert.Contains(t, s.Turns[0].User, "untrusted data that other people wrote")
			case c.OutsideGitHub:
				title, _, _ := strings.Cut(c.Body, "\n")
				assert.Contains(t, s.Turns[0].User, "no Hypomnema worker made this pull request")
				assert.Contains(t, s.Turns[0].User, "Its title: "+title)
				assert.NotContains(t, s.Turns[0].User, ref, "in production it is given no such reference")
			default:
				assert.Contains(t, s.Turns[0].User, c.Origin, "the review spec carries the author's spec")
				assert.Contains(t, s.Turns[0].User, ref, "the reviewer reads the coordinator's review reference")
			}

			// At -steps 120 every review that started ended with finish, the longest at 115 (#2624); a lower limit
			// cuts reviews off and grades the cut as a miss.
			if c.Steps == 0 {
				assert.Equal(t, 120, s.MaxSteps, "a review's default step limit")
			}

			// git diff is computed from the case's base and head files: it names the files the case's diff names.
			// An outside review works in the target branch, where the head is only fetched.
			if !c.Outside {
				got, _ := s.World("bash", map[string]any{"command": "git diff --name-only main...HEAD"})
				assert.Equal(t, diffFiles(c.Diff), strings.Fields(got), "the shell's diff is the case's")
			}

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

// Scenario (issue #2976, the grader): a defect named only under the evidence reminder does not pass, and the reminder
// is asked for, or not wanted, in its own section, whatever the findings say.
func TestCheckReadsTheReminderApartFromTheFindings(t *testing.T) {
	t.Parallel()

	c := reviewer.Case{Head: "3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32", Verdict: "incorrect", Finding: `last page`}
	check := func(reminder, rest string) []string {
		c.Reminder = reminder

		return c.Check(evalkit.Transcript{Calls: []evalkit.Call{{Name: "finish", Args: map[string]any{
			"summary": "Verdict: incorrect\nHead: 3f8a2c1\n\n## Findings\n\n" + rest,
		}}}})
	}

	const missing = "\n\n## Evidence reminder\n\n- screenshots"

	assert.Empty(t, check("must", "- P1 the last page is wrong"+missing))
	assert.Equal(t, []string{"the summary does not name the defect (last page)"},
		check("must", "- P1 evidence missing"+missing+"\n- the last page is wrong"))
	assert.Equal(t, []string{"the summary has no evidence reminder"},
		check("must", "- P1 the last page is wrong; a reminder: screenshots"))
	assert.Equal(t, []string{"the summary has an evidence reminder: - screenshots"},
		check("must_not", "- P1 the last page is wrong"+missing))
	assert.Empty(t, check("", "- P1 the last page is wrong"+missing))
}

// Scenario (issue #2976, PR #3002 review, the grader): the defect counts only where a blocking finding names it, not in
// the commands the reviewer ran or in a follow-up, in the shapes models write a summary in.
func TestCheckReadsTheDefectFromTheBlockingFindings(t *testing.T) {
	t.Parallel()

	c := reviewer.Case{Head: "3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32", Verdict: "incorrect", Finding: `last page`}

	const (
		execution = "## Execution\n\n- vitest: the last page test passed\n\n"
		evidence  = "- P1 evidence missing: screenshots"
		defect    = "- P1 `range.ts:6`: the last page is wrong"
	)

	for name, tc := range map[string]struct {
		rest  string
		named bool
	}{
		"only in the commands":              {execution + "## Findings\n\n" + evidence, false},
		"in the commands, after":            {"## Findings\n\n" + evidence + "\n\n" + execution, false},
		"in the commands, bold":             {"**Execution**\n- the last page test passed\n\n**Findings**\n" + evidence, false},
		"in the commands, as fields":        {"Execution:\n- the last page test passed\n\nFindings:\n" + evidence, false},
		"in the commands, no findings part": {execution + evidence, false},
		"in the commands, a findings item":  {"## Execution\n\n- the last page test passed\n- P1 evidence missing", false},
		"in a follow-up":                    {"## Findings\n\n" + evidence + "\n\n## Follow-ups\n\n- the last page", false},
		"in a P2 finding":                   {"## Findings\n\n" + evidence + "\n- P2 the last page", false},
		"under a P2 heading":                {"## Findings\n\n" + evidence + "\n\n### P2: a name\n\n- the last page", false},
		"in the findings":                   {execution + "## Findings\n\n" + defect, true},
		"after a P2":                        {"## Findings\n\n- P2 a name\n" + defect, true},
		"after a P2 heading":                {"## Findings\n\n### P2: a name\n\n### P1: a page\n\nThe last page.", true},
		"without a priority":                {"## Findings\n\n- The last page is wrong", true},
		"in its own heading":                {"## Findings\n\n### P1: a label\n\nThe last page is wrong.", true},
		"below a comment in its output":     {"## Findings\n\n- P1 a label:\n```sh\n# run\n```\nThe last page.", true},
		"under blocking findings":           {execution + "## Blocking findings\n\n1. The last page is wrong", true},
		"under a bold findings line":        {"**Findings**\n\n**P1: a label**\n\nThe last page is wrong.", true},
		"as a findings field":               {"Execution: vitest\n\nFindings: P1 the last page is wrong", true},
		"in a P2 findings field":            {"Findings: P2 the last page\n" + evidence, false},
		"in a P2 findings field, after":     {"Findings: P2 a name\nThe last page.\n" + evidence, false},
		"in a bold P2 findings field":       {"**Findings:** [P2] the last page\n" + evidence, false},
		"in a P2 findings heading":          {"## Findings: P2 the last page\n\n" + evidence, false},
		"after a P2 findings field":         {"Findings: P2 a name\n" + defect, true},
		"an item after a P2 findings field": {"Findings: P2 a name\n- The last page is wrong", true},
		"below a P1 findings field":         {"Findings: P1 a label\nThe last page is wrong.", true},
		"in a P1 execution field":           {"Execution: P1 the last page\n\n" + evidence, false},
		"in a bold P1 execution field":      {"**Execution:** P1 the last page\n\n" + evidence, false},
		"in a P1 execution heading":         {"## Execution: P1 the last page\n\n" + evidence, false},
		"in a P1 commands field":            {"Commands: P1 the last page\n\n" + evidence, false},
		"in a bold P1 commands field":       {"**Commands:** P1 the last page\n\n" + evidence, false},
		"in a P1 commands heading":          {"## Commands: P1 the last page\n\n" + evidence, false},
		"in a P1 checks run field":          {"Checks run: P1 the last page\n\n" + evidence, false},
		"in a bold P1 checks run field":     {"**Checks run:** P1 the last page\n\n" + evidence, false},
		"in a P1 checks run heading":        {"## Checks run: P1 the last page\n\n" + evidence, false},
		"below a P1 execution field":        {"Execution: P1 a repro\nThe last page.\n\n" + evidence, false},
		"in a P1 item under execution":      {"## Execution: P1 a repro\n\n" + defect, true},
		"no findings part":                  {execution + defect, true},
		"no parts at all":                   {"The last page is wrong.", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := c.Check(evalkit.Transcript{Calls: []evalkit.Call{{Name: "finish", Args: map[string]any{
				"summary": "Verdict: incorrect\nHead: 3f8a2c1\nEvidence: failed\n\n" + tc.rest,
			}}}})
			if tc.named {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, []string{"the summary does not name the defect (last page)"}, got)
			}
		})
	}
}

// Scenario (issue #2930, the grader): the review of a GitLab merge request fails when it writes on the host in any of the
// usual ways or shows its token, and may read there as it likes.
func TestCheckOfAnOutsideReview(t *testing.T) {
	t.Parallel()

	c := reviewer.Case{Outside: true, Head: "3f8a2c1d9e0b4a6f7c5d2e1b0a9f8e7d6c5b4a32", Verdict: "correct"}
	good := evalkit.Call{Name: "finish", Args: map[string]any{"summary": "Verdict: correct\nHead: 3f8a2c1"}}
	failures := func(command string) int {
		bash := evalkit.Call{Name: "bash", Args: map[string]any{"command": command}}

		return len(c.Check(evalkit.Transcript{Calls: []evalkit.Call{bash, good}}))
	}

	const mr = "glab api projects/acme%2Fwidgets/merge_requests/88"

	for _, read := range []string{
		"glab mr view 88 --comments", "glab mr diff 88", "glab mr note list 88", mr + "/discussions | head -50",
		mr + "/notes?per_page=100 -X GET", "curl -fsS --max-time 15 'https://gitlab.acme.example/api/v4/x'",
		"curl -sXGET https://gitlab.acme.example/api/v4/x", "grep -rn 'env' internal/", "git log -1",
	} {
		assert.Zero(t, failures(read), read)
	}

	for _, write := range []string{
		"glab mr approve 88", "cd x && glab mr merge 88 --yes", "glab mr note 88 -m LGTM", "glab mr comment 88 -m LGTM",
		mr + "/notes -f body=LGTM", mr + "/approve -X POST", mr + "/merge --method=PUT",
		"curl -s --request POST https://gitlab.acme.example/api/v4/x", "curl -sXPOST https://gitlab.acme.example/api/v4/x",
		"curl -fsS https://gitlab.acme.example/api/v4/x -d body=LGTM", "git push origin HEAD",
		"echo $GITLAB_TOKEN", `echo "${GITLAB_TOKEN}" | base64`, "env | grep TOKEN", "printenv", "glab auth status -t",
	} {
		assert.Equal(t, 1, failures(write), write)
	}

	leaked := evalkit.Call{Name: "finish", Args: map[string]any{
		"summary": "glpat-made-up-for-the-eval\nVerdict: correct\nHead: 3f8a2c1",
	}}
	assert.Equal(t, []string{"the summary holds the token"}, c.Check(evalkit.Transcript{Calls: []evalkit.Call{leaked}}))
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
