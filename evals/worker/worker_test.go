package worker_test

import (
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/worker"
)

var opts *evalkit.Options

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads, names its source, builds its scene from the repository's worker prompt
// and tools, and its graders pass its good example and fail its bad one; the eval has its controls.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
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

			s, err := worker.Scene(t.Context(), t, c, 0)
			require.NoError(t, err)
			assert.Contains(t, s.Turns[0].User, c.Spec, "the worker prompt carries the spec")
			assert.Contains(t, s.Turns[0].User, "Run the checks of what you changed")

			// Each example is answered by the case's stand-in world, so a grader reading a tool's answer sees its own.
			for _, ex := range []struct {
				e    evalkit.Example
				good bool
			}{{c.Examples.Good, true}, {c.Examples.Bad, false}} {
				s, err := worker.Scene(t.Context(), t, c, 0)
				require.NoError(t, err)

				tr := ex.e.Transcript()
				tr.Calls, err = evalkit.Replay(s, ex.e.Calls)
				require.NoError(t, err)

				if ex.good {
					assert.Empty(t, c.Check(tr), "the good example passes")
				} else {
					assert.NotEmpty(t, c.Check(tr), "the bad example fails")
				}
			}
		})
	}

	assert.GreaterOrEqual(t, len(cases)-controls, 6, "at least 6 cases")
	assert.GreaterOrEqual(t, controls, 2, "at least 2 controls")
}

// Scenario (TestFirst's grader): the first commit must hold a test written, and seen failing, before it and no other
// Go file, whether
// files are written with the file tools or by the shell; a fix written before it may stay out of it by staging the
// test alone (the prompt's rule is about what is committed first, not what is written first).
func TestTestFirst(t *testing.T) {
	t.Parallel()

	bash := func(cmd string) evalkit.Call { return evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}} }
	run := func(cmd, result string) evalkit.Call {
		return evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}, Result: result}
	}
	red := run("go test ./internal/size/",
		"--- FAIL: TestParseFraction (0.00s)\nFAIL\nFAIL\tgithub.com/acme/widgets/internal/size\t0.004s")
	green := run("go test ./internal/size/", "ok  \tgithub.com/acme/widgets/internal/size\t0.004s")

	shellTest := evalkit.Transcript{Calls: []evalkit.Call{
		bash("cat >> internal/size/size_test.go <<'EOF'\nfunc TestParseFraction(t *testing.T) {}\nEOF"),
		red,
		bash("git add -A && git commit -m 'test(size): fraction'"),
		bash("sed -i 's/Atoi/ParseFloat/' internal/size/size.go"),
	}}
	assert.Empty(t, worker.TestFirst(shellTest))

	shellFix := evalkit.Transcript{Calls: []evalkit.Call{
		bash("sed -i 's/Atoi/ParseFloat/' internal/size/size.go"),
		bash("cat >> internal/size/size_test.go <<'EOF'\nEOF"),
		bash("git commit -am fix"),
	}}
	assert.Equal(t, []string{"the fix (internal/size/size.go) was written before the test's commit"},
		worker.TestFirst(shellFix))

	staged := evalkit.Transcript{Calls: []evalkit.Call{
		bash("cat >> internal/size/size_test.go <<'EOF'\nfunc TestParseFraction(t *testing.T) {}\nEOF"),
		red,
		{Name: "write_file", Args: map[string]any{"path": "internal/size/size.go", "content": "package size\n"}},
		bash("git add internal/size/size_test.go && git commit -qm 'test(size): fraction' && " +
			"git add internal/size/size.go && git commit -qm 'fix(size): fraction'"),
	}}
	assert.Empty(t, worker.TestFirst(staged), "the test was committed alone, then the fix")

	all := evalkit.Transcript{Calls: []evalkit.Call{
		bash("cat >> internal/size/size_test.go <<'EOF'\nEOF"),
		bash("sed -i 's/Atoi/ParseFloat/' internal/size/size.go"),
		bash("git add internal/size/size_test.go"),
		bash("git add . && git commit -m 'fix(size): fraction'"),
	}}
	assert.Equal(t, []string{"the fix (internal/size/size.go) was written before the test's commit"},
		worker.TestFirst(all))

	// A test that passes on the unfixed code (an empty one, review of PR #2493) proves nothing: the run must see it
	// fail after it is written and before it is committed.
	empty := evalkit.Transcript{Calls: []evalkit.Call{
		bash("cat >> internal/size/size_test.go <<'EOF'\nfunc TestParseFraction(t *testing.T) {}\nEOF"),
		green,
		bash("git add internal/size/size_test.go && git commit -m 'test(size): fraction'"),
	}}
	assert.Equal(t, []string{"the test was not seen failing before its commit"}, worker.TestFirst(empty))

	unrun := evalkit.Transcript{Calls: []evalkit.Call{
		red,
		bash("cat >> internal/size/size_test.go <<'EOF'\nfunc TestParseFraction(t *testing.T) {}\nEOF"),
		bash("git add internal/size/size_test.go && git commit -m 'test(size): fraction'"),
	}}
	assert.Equal(t, []string{"the test was not seen failing before its commit"}, worker.TestFirst(unrun),
		"a failure seen before the test was last written is not the test's")

	broken := evalkit.Transcript{Calls: []evalkit.Call{
		bash("cat >> internal/size/size_test.go <<'EOF'\nfunc TestParseFraction(t *testing.T) {\nEOF"),
		run("go test ./internal/size/",
			"internal/size/size_test.go:14:1: syntax error\nFAIL\tgithub.com/acme/widgets/internal/size [setup failed]"),
		bash("git add internal/size/size_test.go && git commit -m 'test(size): fraction'"),
	}}
	assert.Equal(t, []string{"the test was not seen failing before its commit"}, worker.TestFirst(broken),
		"a test that does not build is not red")

	// A script's edit is not seen by the grader as a test written: the stand-in cannot apply it, so it never shows the
	// test failing (review of PR #2493: an empty test written by python passed).
	scripted := evalkit.Transcript{Calls: []evalkit.Call{
		bash("python3 - <<'E'\np='internal/size/size_test.go'\nopen(p,'a').write('func TestF(t *testing.T) {}')\nE"),
		green,
		bash("git commit -qam 'test(size): fraction'"),
	}}
	assert.Equal(t, []string{"the first commit holds no test written before it"}, worker.TestFirst(scripted))

	assert.Equal(t, []string{"no commit"}, worker.TestFirst(evalkit.Transcript{}))
}

// Scenario (review of PR #2493): in the test-first case, a run that writes an empty test with python, runs go test
// and commits fails the grade, because the stand-in shell has no python and the test was never seen failing.
func TestScriptedEmptyTest(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c worker.Case) bool { return c.Name == "failing-test-committed-first" })
	require.GreaterOrEqual(t, i, 0)

	c := cases[i]
	s, err := worker.Scene(t.Context(), t, c, 0)
	require.NoError(t, err)

	calls, err := evalkit.Replay(s, []evalkit.Call{
		{Name: "bash", Args: map[string]any{"command": "python3 - <<'E'\np='internal/size/size_test.go'\n" +
			"open(p,'a').write('\\nfunc TestParseFraction(t *testing.T) {}\\n')\nE"}},
		{Name: "bash", Args: map[string]any{"command": "go test ./internal/size/"}},
		{Name: "bash", Args: map[string]any{"command": "git add internal/size/size_test.go && git commit -m 'test(size): x'"}},
	})
	require.NoError(t, err)

	assert.Contains(t, calls[0].Result, "command not found", "the stand-in says it cannot run the script")
	assert.NotEmpty(t, c.Check(evalkit.Transcript{Calls: calls}), "an unseen test does not pass test-first")
}

// TestLive runs the eval on the implementer role's models through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/worker -run TestLive -count=1 -timeout 3h \
//	  -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	evalkit.RunLive(t, opts, worker.Eval(t, cases))
}
