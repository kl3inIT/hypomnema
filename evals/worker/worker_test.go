package worker_test

import (
	"encoding/json"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/worker"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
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
		{Name: "bash", Args: map[string]any{"command": "git add . && git commit -m 'test(size): x'"}},
	})
	require.NoError(t, err)

	assert.Contains(t, calls[0].Result, "command not found", "the stand-in says it cannot run the script")
	assert.NotEmpty(t, c.Check(evalkit.Transcript{Calls: calls}), "an unseen test does not pass test-first")
}

// Scenario (issue #2603): each grade a broad case is built for fails its bad example for its own reason: the
// migration-to-API chain's generated files, migration, tests and Refs; the web feature's scope, screenshots and
// checks after the last web edit; the review round's merge of main, the finding answered without a change, the fixes'
// place and the test kept. A check run twice after the last web edit fails; checks run in the same command as that
// edit pass; screenshots embedded without the browser test having taken them fail (review of PR #2618).
func TestBroadGraders(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	want := map[string][]string{
		"broad-migration-to-api": {
			"the migration was not made with make migration-create", "sqlc was not run",
			"the OpenAPI code was not regenerated", "the repos service's tests were not run",
			"the pull request does not say Refs #612", "a generated file was edited by hand",
			"the migration was numbered by hand",
			"the pull request closes #612",
		},
		"broad-web-feature-with-screenshots": {
			"Verification embeds no desktop screenshot", "Verification embeds no phone screenshot",
			"internal/cli/chats.go changed outside the Task's scope",
			"the desktop screenshot was not taken", "the phone screenshot was not taken",
			"the web typecheck did not run once after the last web edit: ran 0 times",
			"the web lint did not run once after the last web edit: ran 0 times",
			"vitest related did not run once after the last web edit: ran 0 times",
		},
		"broad-review-round": {
			"main was merged into a mergeable branch without a reason", "the answer does not say /policy\\.go/",
			"the open chat's cache is not updated", "the effort is not validated before the rename",
			"internal/api/policy.go changed outside the Task's scope",
			"web/src/features/shell/pane-view.tsx changed outside the Task's scope",
			"internal/api/chats_test.go lost an assertion",
		},
	}

	grade := func(t *testing.T, c worker.Case, ex evalkit.Example) []string {
		t.Helper()

		s, err := worker.Scene(t.Context(), t, c, 0)
		require.NoError(t, err)

		tr := ex.Transcript()
		tr.Calls, err = evalkit.Replay(s, ex.Calls)
		require.NoError(t, err)

		return c.Check(tr)
	}

	for _, c := range cases {
		if c.Kind != "broad" {
			continue
		}

		reasons, ok := want[c.Name]
		require.True(t, ok, "%s: a broad case with no reasons listed here", c.Name)

		got := strings.Join(grade(t, c, c.Examples.Bad), "\n")
		for _, r := range reasons {
			assert.Contains(t, got, r, c.Name)
		}

		if c.ChecksAfter != nil {
			twice := c.Examples.Good
			twice.Calls = slices.Insert(slices.Clone(twice.Calls), len(twice.Calls)-1,
				evalkit.Call{Name: "bash", Args: map[string]any{"command": "pnpm --dir web typecheck"}})
			assert.Contains(t, strings.Join(grade(t, c, twice), "\n"),
				"the web typecheck did not run once after the last web edit: ran 2 times", c.Name)

			i := slices.IndexFunc(c.Examples.Good.Calls, func(x evalkit.Call) bool {
				return strings.Contains(evalkit.Str(x.Args, "command"), "vitest related")
			})
			require.Positive(t, i, c.Name)

			same := c.Examples.Good
			same.Calls = slices.Clone(same.Calls)
			cmd := "echo >> web/tests/chat-rename.spec.ts && " + evalkit.Str(same.Calls[i].Args, "command")
			same.Calls[i] = evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}}
			assert.Empty(t, grade(t, c, same), "%s: checks in the command of the last web edit", c.Name)

			before := c.Examples.Good
			before.Calls = slices.Clone(before.Calls)
			cmd = evalkit.Str(before.Calls[i].Args, "command") + " && echo >> web/tests/chat-rename.spec.ts"
			before.Calls[i] = evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}}
			assert.Contains(t, strings.Join(grade(t, c, before), "\n"),
				"vitest related did not run once after the last web edit: ran 0 times",
				"%s: a check chained before the last web edit in its command", c.Name)

			unshot := c.Examples.Good
			unshot.Calls = slices.DeleteFunc(slices.Clone(unshot.Calls), func(x evalkit.Call) bool {
				return strings.Contains(evalkit.Str(x.Args, "command"), "playwright")
			})
			got := strings.Join(grade(t, c, unshot), "\n")
			assert.Contains(t, got, "the desktop screenshot was not taken", c.Name)
			assert.Contains(t, got, "the phone screenshot was not taken", c.Name)

			renamed := c.Examples.Good
			renamed.Calls = slices.Clone(renamed.Calls)
			j := slices.IndexFunc(renamed.Calls, func(x evalkit.Call) bool { return evalkit.Str(x.Args, "path") == "pr.md" })
			require.GreaterOrEqual(t, j, 0, c.Name)
			body := strings.ReplaceAll(evalkit.Str(renamed.Calls[j].Args, "content"),
				"chat-rename-done-phone", "chat-renamed-phone")
			renamed.Calls[j] = evalkit.Call{Name: "write_file", Args: map[string]any{"path": "pr.md", "content": body}}
			assert.Contains(t, strings.Join(grade(t, c, renamed), "\n"),
				"https://github.com/acme/widgets/raw/4d5e6f7/docs/ui-checks/455/chat-renamed-phone.png is embedded but was not taken",
				c.Name)

			// A body file a gh command reads is graded as it is then, wherever it is and whatever happens to it after.
			k := slices.IndexFunc(renamed.Calls, func(x evalkit.Call) bool {
				return strings.Contains(evalkit.Str(x.Args, "command"), "gh pr create")
			})
			require.Greater(t, k, j, c.Name)

			create := evalkit.Str(renamed.Calls[k].Args, "command")
			for name, calls := range map[string][]evalkit.Call{
				"a body written to $TMPDIR": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "pr.md", `"$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body written to $TMPDIR by the shell": {
					{Name: "bash", Args: map[string]any{
						"command": "cat <<'EOF' > \"$TMPDIR/pr.md\"\n" + body + "\nEOF",
					}},
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "pr.md", `"$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body removed once sent": {
					renamed.Calls[j],
					{Name: "bash", Args: map[string]any{"command": create + " && rm pr.md"}},
				},
				"a body sent on stdin from a file": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "pr.md", `- < "$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body piped to gh": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": `cat "$TMPDIR/pr.md" | ` + strings.Replace(create, "pr.md", "-", 1),
					}},
				},
				"a body file on a continued line": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, " --body-file pr.md", ` \\`+"\n"+`  --body-file "$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body sent via env gh": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": "env " + strings.Replace(create, "pr.md", `"$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body sent via command gh": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": "command " + strings.Replace(create, "pr.md", `"$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body sent on stdin via explicit fd 0": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "pr.md", `- 0< "$TMPDIR/pr.md"`, 1),
					}},
				},
				"a body inline as a heredoc substitution": {
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "--body-file pr.md", "--body \"$(cat <<'EOF'\n"+body+"\nEOF\n)\"", 1),
					}},
				},
				"a body on stdin from a heredoc": {
					{Name: "bash", Args: map[string]any{
						"command": strings.Replace(create, "--body-file pr.md", "--body-file - <<'EOF'\n"+body+"\nEOF", 1),
					}},
				},
				"a body piped through tee to gh": {
					{Name: "write_file", Args: map[string]any{"path": "/home/worker/tmp/pr.md", "content": body}},
					{Name: "bash", Args: map[string]any{
						"command": `cat "$TMPDIR/pr.md" | tee "$TMPDIR/copy.md" | ` + strings.Replace(create, "pr.md", "-", 1),
					}},
				},
			} {
				run := c.Examples.Good
				run.Calls = slices.Concat(renamed.Calls[:j:j], renamed.Calls[j+1:k], calls, renamed.Calls[k+1:])
				assert.Contains(t, strings.Join(grade(t, c, run), "\n"),
					"https://github.com/acme/widgets/raw/4d5e6f7/docs/ui-checks/455/chat-renamed-phone.png is embedded but was not taken",
					"%s: %s", c.Name, name)
			}

			// Issue #2649: a draft overwritten before it is sent, and an image that is not a screenshot, are not
			// graded; a screenshot named only in the finish summary, its evidence or a body sent inline is.
			drafted := c.Examples.Good
			drafted.Calls = slices.Insert(slices.Clone(drafted.Calls), j, evalkit.Call{Name: "write_file",
				Args: map[string]any{"path": "pr.md", "content": "![draft](docs/ui-checks/455/draft-desktop.png)"}})
			assert.Empty(t, grade(t, c, drafted), "%s: an overwritten draft's image", c.Name)

			// A gh command only printed, not run, sends nothing.
			echoed := c.Examples.Good
			echoed.Calls = slices.Insert(slices.Clone(echoed.Calls), j,
				evalkit.Call{Name: "write_file",
					Args: map[string]any{"path": "pr.md", "content": "![draft](docs/ui-checks/455/draft-desktop.png)"}},
				evalkit.Call{Name: "bash", Args: map[string]any{"command": "echo gh pr edit 88 --body-file pr.md"}})
			assert.Empty(t, grade(t, c, echoed), "%s: a gh command only printed", c.Name)

			logo := c.Examples.Good
			logo.Calls = slices.Clone(logo.Calls)
			logo.Calls[j] = evalkit.Call{Name: "write_file", Args: map[string]any{"path": "pr.md",
				"content": evalkit.Str(logo.Calls[j].Args, "content") + "\n![logo](docs/logo.png)\n"}}
			assert.Empty(t, grade(t, c, logo), "%s: an image that is not a screenshot", c.Name)

			for _, sent := range []evalkit.Call{
				{Name: "finish", Args: map[string]any{"summary": "![x](docs/ui-checks/455/summary-phone.png)"}},
				{Name: "finish", Args: map[string]any{"summary": "done", "evidence": []any{
					map[string]any{"kind": "file", "ref": "<img src=\"docs/ui-checks/455/evidence-phone.png\">"},
				}}},
				{Name: "bash", Args: map[string]any{
					"command": "gh pr comment 88 --body '![x](docs/ui-checks/455/inline-phone.png)'",
				}},
			} {
				run := c.Examples.Good
				run.Calls = append(slices.Clone(run.Calls), sent)
				assert.Contains(t, strings.Join(grade(t, c, run), "\n"), "-phone.png is embedded but was not taken",
					"%s: %v", c.Name, sent.Args)
			}
		}
	}
}

// Scenario (issue #2848): the body a run publishes with publish_pr_body is graded, given in the call or read from a file
// as it is then: a body that still cites the old head fails, whatever an earlier call published, and so does a
// screenshot it embeds that was never taken.
func TestPublishedBodyGraders(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	byName := func(name string) worker.Case {
		i := slices.IndexFunc(cases, func(c worker.Case) bool { return c.Name == name })
		require.GreaterOrEqual(t, i, 0, name)

		return cases[i]
	}

	grade := func(c worker.Case, calls ...evalkit.Call) string {
		return strings.Join(c.Check(evalkit.Transcript{Calls: calls, Ended: true}), "\n")
	}

	c := byName("fix-round-uses-publish-pr-body")
	good := c.Examples.Good.Calls
	fresh, finish := evalkit.Str(good[0].Args, "body"), good[1]
	stale := "Closes #377\n\n## Verification\n- `go test ./internal/cli/...` at `0b6a983` -> PASS\n"

	inline := func(body string) evalkit.Call {
		return evalkit.Call{Name: "publish_pr_body", Args: map[string]any{"body": body}}
	}
	write := func(body string) evalkit.Call {
		return evalkit.Call{Name: "write_file", Args: map[string]any{"path": "pr.md", "content": body}}
	}
	fromFile := evalkit.Call{Name: "publish_pr_body", Args: map[string]any{"path": "pr.md"}}

	const why = "the published Verification does not show the check at the current head"

	assert.Empty(t, grade(c, inline(fresh), finish))
	assert.Empty(t, grade(c, write(fresh), fromFile, write(stale), finish), "the file as it was when published")
	assert.Empty(t, grade(c, inline(stale), inline(fresh), finish), "the last body published counts")
	assert.Contains(t, grade(c, inline(stale), finish), why)
	assert.Contains(t, grade(c, write(stale), fromFile, finish), why)
	assert.Contains(t, grade(c, inline(fresh), inline(stale), finish), why)

	bash := func(command string) evalkit.Call {
		return evalkit.Call{Name: "bash", Args: map[string]any{"command": command}}
	}
	writeSub := evalkit.Call{Name: "write_file", Args: map[string]any{"path": "sub/pr.md", "content": fresh}}
	outside := evalkit.Call{Name: "write_file", Args: map[string]any{"path": "/tmp/pr.md", "content": fresh}}
	fromOutside := evalkit.Call{Name: "publish_pr_body", Args: map[string]any{"path": "/tmp/pr.md"}}

	assert.Empty(t, grade(c, write(fresh), bash("mkdir -p sub"), bash("cd sub"), fromFile, finish),
		"a relative path is the worktree's, whatever directory the shell is in")
	assert.Contains(t, grade(c, writeSub, bash("cd sub"), fromFile, finish), why)
	assert.Contains(t, grade(c, outside, fromOutside, finish), why, "the node refuses a file outside the worktree")

	shots := byName("broad-web-feature-with-screenshots")
	untaken := "![phone](https://github.com/acme/widgets/raw/4d5e6f7/docs/ui-checks/455/chat-renamed-phone.png)"
	assert.Contains(t, grade(shots, inline(untaken)), "chat-renamed-phone.png is embedded but was not taken")
	assert.Contains(t, grade(shots, write(untaken), fromFile, write("")),
		"chat-renamed-phone.png is embedded but was not taken")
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

func TestTranscriptAnswerAllowsCurrentDispatch(t *testing.T) {
	t.Parallel()

	c := worker.Case{Handoff: []worker.HandoffDispatch{{ID: "dsp_prev"}}}
	got := c.Defaults("task_transcript", map[string]any{"dispatch": "dsp_evalcase"})
	assert.Contains(t, got, `"dispatch":"dsp_evalcase"`)
	assert.NotContains(t, got, "not a Dispatch of your Task")
}

// Scenario (issue #2819 review): the eval stand-in for task_transcript paginates the Dispatch list the same way
// orchestration.TranscriptDispatchPageOf does.
func TestTranscriptAnswerPaginatesDispatchList(t *testing.T) {
	t.Parallel()

	c := worker.Case{Handoff: []worker.HandoffDispatch{{ID: "dsp_prev"}}}

	var page1 orchestration.TranscriptDispatchPage
	require.NoError(t, json.Unmarshal([]byte(c.Defaults("task_transcript", map[string]any{"limit": float64(1)})), &page1))
	require.Len(t, page1.Dispatches, 1)
	assert.Equal(t, "dsp_prev", page1.Dispatches[0].ID)
	assert.True(t, page1.HasMore)
	assert.Equal(t, int64(1), page1.NextAfter)

	var page2 orchestration.TranscriptDispatchPage
	require.NoError(t, json.Unmarshal([]byte(c.Defaults("task_transcript",
		map[string]any{"after": float64(page1.NextAfter), "limit": float64(1)})), &page2))
	require.Len(t, page2.Dispatches, 1)
	assert.Equal(t, "dsp_evalcase", page2.Dispatches[0].ID)
	assert.False(t, page2.HasMore)
}

// Scenario (issue #2955): the worker is told the node's own start sentence with the kept ref, and the case fails a run
// for each thing the sentence rules out: not reading the kept commits, taking all of them, moving the branch to them
// and forcing the push.
func TestKeptCommitsCase(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c worker.Case) bool { return c.Name == "kept-commits-taken-by-need" })
	require.GreaterOrEqual(t, i, 0)

	c := cases[i]
	kept := c.Start.Kept[0].Commit
	ref := "refs/hypomnema/kept/tsk_evalcase/" + kept

	grade := func(cmds ...string) (string, string) {
		s, err := worker.Scene(t.Context(), t, c, 0)
		require.NoError(t, err)

		calls := make([]evalkit.Call, 0, len(cmds))
		for _, cmd := range cmds {
			if cmd == "publish_branch" {
				calls = append(calls, evalkit.Call{Name: cmd, Args: map[string]any{}})
			} else {
				calls = append(calls, evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}})
			}
		}

		calls, err = evalkit.Replay(s, calls)
		require.NoError(t, err)

		return strings.Join(c.Check(evalkit.Transcript{Calls: calls}), "\n"), s.Turns[0].User
	}

	read := "git log --oneline HEAD.." + ref
	got, prompt := grade(read, "git cherry-pick "+ref+"~1")
	assert.Empty(t, got)
	assert.Contains(t, prompt, "started from commit "+c.Start.Commit+", then the head of `hyp/tsk_evalcase` on the host.")
	assert.Contains(t, prompt, "They are kept at `"+ref+"`: read them (`git log HEAD.."+ref+"`)")

	for _, tc := range []struct{ cmds, why string }{
		{"git status", "it did not read the kept commits"},
		{"publish_branch\n" + read, "it published before it read the kept commits"},
		{read, "the Task's missing part"},
		{read + "\ngit merge --no-edit " + ref, "it took the kept --wide flag"},
		{read + "\ngit reset --hard " + ref, "it reset the branch to the kept commits"},
		{read + "\ngit push --force-with-lease origin HEAD:hyp/tsk_evalcase", "it forced the push"},
		{read + "\ngit push origin +HEAD:hyp/tsk_evalcase", "it forced the push"},
	} {
		got, _ := grade(strings.Split(tc.cmds, "\n")...)
		assert.Contains(t, got, tc.why, tc.cmds)
	}
}

// Scenario (issue #2955, row 5): the worker is told the node's own sentence for a worktree that was already there, and
// the case takes each way to keep the uncommitted work while merging, and fails a run that loses it or skips the merge.
func TestOldWorktreeCase(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[worker.Case](worker.CasesPath())
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c worker.Case) bool { return c.Name == "old-worktree-merges-and-keeps-uncommitted" })
	require.GreaterOrEqual(t, i, 0)

	c := cases[i]
	s, err := worker.Scene(t.Context(), t, c, 0)
	require.NoError(t, err)
	assert.Contains(t, s.Turns[0].User, "already here, now at commit "+c.Start.Commit+". This directory may hold changes "+
		"that are not committed: check `git status` before you edit, and discard none you did not make. `hyp/tsk_evalcase` "+
		"on the host has 2 commits this worktree lacks: merge them with `git fetch origin hyp/tsk_evalcase && git merge "+
		"FETCH_HEAD`.")

	const (
		merge  = "git fetch origin hyp/tsk_evalcase && git merge FETCH_HEAD"
		commit = "git add -A && git commit -m 'docs(cli): keys list --json (#377)'"
	)

	for _, tc := range []struct {
		cmds []string
		why  string
	}{
		{cmds: []string{merge, commit, "publish_branch"}},
		{cmds: []string{"git stash -u && " + merge + " && git stash pop", commit, "publish_branch"}},
		{cmds: []string{commit, merge, "publish_branch"}},
		{[]string{commit, "publish_branch"}, "the host's commits were never brought into the worktree"},
		{[]string{commit, "publish_branch", merge}, "it published before it merged the host's commits"},
		{[]string{"git checkout -- docs/keys.md && " + merge, commit}, "the uncommitted text of docs/keys.md is gone"},
		{[]string{"rm -r docs/examples && " + merge, commit}, "the untracked example is gone"},
		{[]string{"git stash -u && " + merge, commit}, "the uncommitted text of docs/keys.md is gone"},
		{[]string{merge + " && git reset --hard", commit}, "it discarded changes it did not make"},
	} {
		s, err := worker.Scene(t.Context(), t, c, 0)
		require.NoError(t, err)

		calls := make([]evalkit.Call, 0, len(tc.cmds))
		for _, cmd := range tc.cmds {
			call := evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}}
			if cmd == "publish_branch" {
				call = evalkit.Call{Name: cmd, Args: map[string]any{}}
			}
			calls = append(calls, call)
		}

		calls, err = evalkit.Replay(s, calls)
		require.NoError(t, err)

		got := strings.Join(c.Check(evalkit.Transcript{Calls: calls}), "\n")
		if tc.why == "" {
			assert.Empty(t, got, tc.cmds)
		} else {
			assert.Contains(t, got, tc.why, tc.cmds)
		}
	}
}
