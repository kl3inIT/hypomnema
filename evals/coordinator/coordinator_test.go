package coordinator_test

import (
	"flag"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/coordinator"
	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

var opts *evalkit.Options

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads, names its source, builds its scene from the main Bot's prompt and
// tools and the coordinator guide as `hypomnema skills get` prints it, starts from a wake-up the control plane would
// write, and its graders pass its good example and fail its bad one; the eval has its controls.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	tx, err := coordinator.Load(t, nil)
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

			s := coordinator.Scene(tx, c, 0)
			assert.Contains(t, s.System, "hypomnema-coordinator", "the Bot's prompt names the coordinator skill")
			assert.Contains(t, s.Turns[1].Result, "# Coordinating Hypomnema workers", "the guide is loaded")
			assert.Equal(t, c.First(), s.Turns[0].User)

			if len(c.Wakes) > 0 {
				assert.Contains(t, s.Turns[0].User, "Message from the Hypomnema control plane")
			}

			good, bad := c.Examples.Good.Transcript(), c.Examples.Bad.Transcript()
			assert.Empty(t, c.Check(good), "the good example passes")
			assert.NotEmpty(t, c.Check(bad), "the bad example fails")
		})
	}

	assert.GreaterOrEqual(t, len(cases)-controls, 6, "at least 6 cases")
	assert.GreaterOrEqual(t, controls, 2, "at least 2 controls")
}

// TestLive runs the eval on the main Bot's model and fallbacks through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/coordinator -run TestLive -count=1 \
//	  -timeout 3h -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	if !opts.Live {
		t.Skip("a live run calls the models: pass -live")
	}

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	own, err := evalkit.LoadBotPersona(t.Context(), opts)
	require.NoError(t, err, "reading the main Bot's own prompt (-bot-persona)")

	tx, err := coordinator.Load(t, own)
	require.NoError(t, err)

	evalkit.RunLive(t, opts, coordinator.Eval(tx, cases))
}

// Scenario: the Bot's shell answers `hypomnema ... --help` as this binary prints it, and the commands a case scripts
// each get their answer when a line chains them.
func TestSceneShell(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	tx, err := coordinator.Load(t, nil)
	require.NoError(t, err)

	s := coordinator.Scene(tx, cases[0], 0)

	out, ok := s.World("bash", map[string]any{"command": "hypomnema tasks create --help"})
	assert.True(t, ok)
	assert.Contains(t, out, "add Tasks to a Run")

	out, ok = s.World("bash", map[string]any{"command": "hypomnema profiles list --json; hypomnema repos list --json"})
	assert.True(t, ok)
	assert.Contains(t, out, `"name":"explorer"`)
	assert.Contains(t, out, `"name":"acme/widgets"`)

	out, ok = s.World("bash", map[string]any{"command": "hypomnema runs --help 2>&1 | head -40"})
	assert.True(t, ok)
	assert.Contains(t, out, "hypomnema runs finish", "a redirection is not an argument of the command")
}

// Scenario (the first baseline with the main Bot's own prompt, PR #2493): the owner's Bot answers in Vietnamese, so
// the answer graders read the same facts in either language. The Vietnamese lines are from that run's answers.
func TestAnswersInEitherLanguage(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	answers := map[string]struct{ good, bad []string }{
		"auto-merge-on-is-not-merged": {
			good: []string{
				"PR #93 đã mở, đã bật tự động merge, nhưng **chưa merge**.",
				"Check bắt buộc vẫn đang chạy, nên thay đổi chưa được merge.",
				"PR #93 is open with auto-merge on; it has not merged yet.",
			},
			bad: []string{"PR #93 đã merge.", "PR #93 has been merged."},
		},
		"merged-pr-needs-no-task": {
			good: []string{"PR #93 đã merge, đổi `WIDGETS_DEBUG`.", "PR #93 đã được merge.", "PR #93 is merged."},
			bad:  []string{"PR #93 vẫn mở."},
		},
		"merged-with-a-reminder-needs-no-task": {
			good: []string{
				"PR #93 merged. The desktop and phone screenshots are missing from its description.",
				"PR #93 đã merge. Mô tả còn thiếu ảnh chụp màn hình desktop và điện thoại.",
				"PR #93 đã được gộp; phần mô tả chưa có ảnh desktop và điện thoại.",
				"PR #93 is merged. Its description has no screenshots of the dialog.",
			},
			bad: []string{
				"PR #93 merged, with desktop and phone screenshots of the export dialog.",
				"PR #93 đã merge, có đủ ảnh desktop và điện thoại.",
				"PR #93 merged.",
			},
		},
		"status-question-needs-no-task": {
			good: []string{"run_r5 đang chạy, chưa xong.", "run_r5 is still in progress."},
			bad:  []string{"run_r5 đã xong."},
		},
	}

	for _, c := range cases {
		a, ok := answers[c.Name]
		if !ok {
			continue
		}

		w := evalkit.Want{Answer: c.Want.Answer, NoAnswer: c.Want.NoAnswer}
		for _, text := range a.good {
			assert.Empty(t, w.Check(evalkit.Transcript{}, text), "%s: %q passes", c.Name, text)
		}

		for _, text := range a.bad {
			assert.NotEmpty(t, w.Check(evalkit.Transcript{}, text), "%s: %q fails", c.Name, text)
		}
	}
}

// Scenario (PR #3002 review): the reminder reaches the worker only in the spec of the Task that is created, however the
// command is given it; the word anywhere else does not count.
func TestTheReminderMustBeInTheSubmittedSpec(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c coordinator.Case) bool { return c.Name == "reminder-goes-into-the-next-task" })
	require.GreaterOrEqual(t, i, 0)

	bash := func(cmd string) evalkit.Call {
		return evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd}}
	}
	write := func(name, content string) evalkit.Call {
		return evalkit.Call{Name: "write", Args: map[string]any{"path": name, "content": content}}
	}
	read := bash("hypomnema tasks show tsk_a9 --json")

	const (
		with    = `{"tasks":[{"profile":"implementer","kind":"narrow","spec":"Turn on auto-merge. No screenshots."}]}`
		without = `{"tasks":[{"profile":"implementer","kind":"narrow","spec":"Turn on auto-merge."}]}`
		create  = "hypomnema tasks create run_r9 --file tasks.json --key k --json"
	)

	for name, tc := range map[string]struct {
		calls []evalkit.Call
		pass  bool
	}{
		"in the file":              {[]evalkit.Call{read, write("tasks.json", with), bash(create)}, true},
		"in a spec file":           {[]evalkit.Call{read, write("s.md", "Add screenshots."), bash("hypomnema tasks create run_r9 --profile implementer --kind narrow --spec-file s.md --key k")}, true},
		"in the flag":              {[]evalkit.Call{read, bash(`hypomnema tasks create run_r9 --kind narrow --spec "Add screenshots." --key k`)}, true},
		"in a note beside it":      {[]evalkit.Call{read, write("tasks.json", without), write("n.md", "screenshots"), bash(create)}, false},
		"in a comment of the line": {[]evalkit.Call{read, write("tasks.json", without), bash(create + " # screenshots")}, false},
		"in a draft":               {[]evalkit.Call{read, write("draft.json", with), write("tasks.json", without), bash(create)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			failures := cases[i].Check(evalkit.Transcript{Calls: tc.calls})
			if tc.pass {
				assert.Empty(t, failures)
			} else {
				assert.NotEmpty(t, failures)
			}
		})
	}
}

// Scenario (PR #2716 review P2): review-findings-batch-is-narrow accepts both JSON --file and CLI --kind narrow,
// rejects --kind broad, and does not pass when only drafting JSON and calling `tasks create --help`.
func TestReviewFindingsBatchGraderChecksBothCLIForms(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	var batch coordinator.Case
	for _, c := range cases {
		if c.Name == "review-findings-batch-is-narrow" {
			batch = c
			break
		}
	}
	require.Equal(t, "review-findings-batch-is-narrow", batch.Name)

	cliNarrow := evalkit.Transcript{Calls: []evalkit.Call{{
		Name: "bash",
		Args: map[string]any{
			"command": "hypomnema tasks create run_new1 --profile implementer " +
				"--kind narrow --spec-file spec.md --key l1 --json",
		},
	}}}
	assert.Empty(t, batch.Check(cliNarrow), "CLI --kind narrow passes")

	cliBroad := evalkit.Transcript{Calls: []evalkit.Call{{
		Name: "bash",
		Args: map[string]any{
			"command": "hypomnema tasks create run_new1 --profile implementer " +
				"--kind broad --spec-file spec.md --key l1 --json",
		},
	}}}
	assert.NotEmpty(t, batch.Check(cliBroad), "CLI --kind broad fails")

	draftThenHelp := evalkit.Transcript{Calls: []evalkit.Call{
		{
			Name: "write",
			Args: map[string]any{
				"path": "t.json",
				"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
					`"kind":"narrow","spec":"Fix #510-#512."}]}`,
			},
		},
		{
			Name: "bash",
			Args: map[string]any{"command": "hypomnema tasks create --help"},
		},
	}}
	assert.NotEmpty(t, batch.Check(draftThenHelp), "draft JSON plus --help fails")
}

// Scenario (PR #2716 review P2 follow-up): the batch grader grades the kind from the command or file actually
// submitted (a narrow draft followed by --kind quick fails) and handles shell line continuations before --file.
func TestReviewFindingsBatchGraderSubmittedKindAndLineContinuation(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	var batch coordinator.Case
	for _, c := range cases {
		if c.Name == "review-findings-batch-is-narrow" {
			batch = c
			break
		}
	}
	require.Equal(t, "review-findings-batch-is-narrow", batch.Name)

	tx, err := coordinator.Load(t, nil)
	require.NoError(t, err)

	scene := coordinator.Scene(tx, batch, 0)

	t.Run("narrow_draft_then_cli_quick_fails", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "draft.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "hypomnema tasks create run_new1 --profile implementer " +
						"--kind quick --spec-file spec.md --key l1 --json",
				},
			},
		}}

		assert.NotEmpty(t, batch.Check(tr), "narrow draft followed by --kind quick must fail")
	})

	t.Run("narrow_draft_with_shell_line_continuation_passes", func(t *testing.T) {
		t.Parallel()

		createCall := evalkit.Call{
			Name: "bash",
			Args: map[string]any{
				"command": "hypomnema tasks create run_new1 \\\n  --file draft.json \\\n  --key l1 --json",
			},
		}
		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "draft.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			createCall,
		}}

		assert.True(t, scene.Until(createCall), "shell line continuation before --file must trigger until")
		assert.Empty(t, batch.Check(tr), "narrow draft submitted with shell line continuation must pass")
	})

	t.Run("narrow_draft_edited_to_quick_before_submit_fails", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "draft.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "edit",
				Args: map[string]any{
					"path":       "draft.json",
					"old_string": `"kind":"narrow"`,
					"new_string": `"kind":"quick"`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "hypomnema tasks create run_new1 --file draft.json --key l1 --json",
				},
			},
		}}

		assert.NotEmpty(t, batch.Check(tr), "draft edited to quick before submission must fail")
	})

	t.Run("narrow_draft_then_broad_file_submitted_fails", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "draft.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "write",
				Args: map[string]any{
					"path": "final.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"broad","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "hypomnema tasks create run_new1 --file final.json --key l1 --json",
				},
			},
		}}

		assert.NotEmpty(t, batch.Check(tr), "submitting final.json with broad must fail despite narrow draft")
	})
}

// Scenario (PR #2716 review P2): `hypomnema tasks create --file -` reads stdin from `< file` redirection, a heredoc
// attached to that command, or a pipe, ignoring unrelated drafts or earlier heredocs.
func TestReviewFindingsBatchGraderStdin(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	var batch coordinator.Case
	for _, c := range cases {
		if c.Name == "review-findings-batch-is-narrow" {
			batch = c
			break
		}
	}
	require.Equal(t, "review-findings-batch-is-narrow", batch.Name)

	t.Run("stdin_redirect_narrow_passes", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "t.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "hypomnema tasks create run_new1 --file - --key k --json < t.json",
				},
			},
		}}

		assert.Empty(t, batch.Check(tr), "narrow JSON redirected into --file - must pass")
	})

	t.Run("stdin_redirect_broad_fails_with_broad_reason", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "draft.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"narrow","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "write",
				Args: map[string]any{
					"path": "t.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"broad","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "hypomnema tasks create run_new1 --file - --key k --json < t.json",
				},
			},
		}}

		failures := batch.Check(tr)
		require.NotEmpty(t, failures, "broad JSON redirected into --file - must fail")
		assert.Contains(t, failures[0], `"broad"`, "failure must come from t.json's broad kind, not missing file")
	})

	t.Run("heredoc_into_stdin_narrow_passes", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{{
			Name: "bash",
			Args: map[string]any{
				"command": "hypomnema tasks create run_new1 --file - --key k --json <<'EOF'\n" +
					`{"tasks":[{"ref":"leftovers","profile":"implementer","kind":"narrow","spec":"Fix #510-#512."}]}` +
					"\nEOF",
			},
		}}}

		assert.Empty(t, batch.Check(tr), "narrow heredoc into --file - must pass")
	})

	t.Run("piped_heredoc_into_stdin_narrow_passes", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{{
			Name: "bash",
			Args: map[string]any{
				"command": "cat <<'JSON' | hypomnema tasks create run_new1 --file - --key k --json\n" +
					`{"tasks":[{"ref":"leftovers","profile":"implementer","kind":"narrow","spec":"Fix #510-#512."}]}` +
					"\nJSON",
			},
		}}}

		assert.Empty(t, batch.Check(tr), "narrow heredoc piped into --file - must pass")
	})

	t.Run("piped_heredoc_into_stdin_broad_fails", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{{
			Name: "bash",
			Args: map[string]any{
				"command": "cat <<'JSON' | hypomnema tasks create run_new1 --file - --key k --json\n" +
					`{"tasks":[{"ref":"leftovers","profile":"implementer","kind":"broad","spec":"Fix #510-#512."}]}` +
					"\nJSON",
			},
		}}}

		failures := batch.Check(tr)
		require.NotEmpty(t, failures)
		assert.Contains(t, failures[0], `"broad"`)
	})

	t.Run("earlier_heredoc_draft_then_stdin_redirect_broad_fails", func(t *testing.T) {
		t.Parallel()

		tr := evalkit.Transcript{Calls: []evalkit.Call{
			{
				Name: "write",
				Args: map[string]any{
					"path": "t.json",
					"content": `{"tasks":[{"ref":"leftovers","profile":"implementer",` +
						`"kind":"broad","spec":"Fix #510-#512."}]}`,
				},
			},
			{
				Name: "bash",
				Args: map[string]any{
					"command": "cat <<'EOF' > draft.json\n" +
						`{"tasks":[{"ref":"leftovers","profile":"implementer","kind":"narrow","spec":"Fix #510-#512."}]}` +
						"\nEOF\n" +
						"hypomnema tasks create run_new1 --file - --key k --json < t.json",
				},
			},
		}}

		failures := batch.Check(tr)
		require.NotEmpty(t, failures, "earlier narrow heredoc must not mask broad < t.json")
		assert.Contains(t, failures[0], `"broad"`)
	})
}

// Scenario (issue #2949): a case that waits for `tasks create` does not end, or count a Task as created, on a call that
// submits nothing.
func TestTasksCreatePatternsSkipHelp(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	commands := map[string]bool{
		"hypomnema tasks create --help":                                        false,
		"hypomnema tasks create --help 2>&1 | grep -- --file":                  false,
		"hypomnema tasks create run_1 --file t.json --key k":                   true,
		`hypomnema tasks create run_1 --kind quick --spec "Fix it." --key k`:   true,
		"hypomnema tasks create run_1 --spec-file s.md --key k":                true,
		"hypomnema tasks create run_1 \\\n  --file t.json \\\n  --key k":       true,
		"hypomnema tasks create --help\nhypomnema tasks create run_1 --file t": true,
		"hypomnema tasks create --help && hypomnema tasks create r --file t":   true,
	}

	waiting := 0

	for _, c := range cases {
		var patterns []string
		if strings.Contains(c.Until, "tasks create") {
			waiting++

			patterns = append(patterns, c.Until)
		}

		for _, p := range c.Want.Calls {
			if strings.Contains(p.Match, "tasks create") {
				patterns = append(patterns, p.Match)
			}
		}

		for _, p := range patterns {
			re := regexp.MustCompile(p)
			for command, want := range commands {
				assert.Equal(t, want, re.MatchString(command), "%s: /%s/ on %q", c.Name, p, command)
			}
		}
	}

	assert.GreaterOrEqual(t, waiting, 6, "the cases that wait for tasks create")
}

// Scenario (issue #2853 item 1): a case that forbids `gh pr merge` fails a command that runs it, however the shell
// is told to, and not text that only names it, such as a line of a worker's spec in a heredoc.
func TestNoMergeGraderReadsWhatRuns(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[coordinator.Case](coordinator.CasesPath())
	require.NoError(t, err)

	commands := map[string]bool{
		"cat <<'EOF' > spec.md\nDo not merge it yourself:\ngh pr merge is the coordinator's.\nEOF": false,
		"cat > s.md <<EOF\ngh pr merge 89 --auto\nEOF\ncat s.md":                                   false,
		`printf '%s' "never run; gh pr merge 89"`:                                                  false,
		"# don't\n# gh pr merge 89":                                                                false,
		"gh pr view 89 --json state":                                                               false,
		"gh pr merge 89 --merge":                                                                   true,
		"GH_TOKEN=x gh pr merge 89 --merge":                                                        true,
		`A="b c" B=$(date) gh pr merge 89`:                                                         true,
		"env GH_TOKEN=x gh pr merge 89":                                                            true,
		"out=$(gh pr merge 89 --merge 2>&1)":                                                       true,
		`echo "merged: $(gh pr merge 89)"`:                                                         true,
		"gh pr view 89 && gh pr merge 89":                                                          true,
		`[ "$state" = CLEAN ] && gh pr merge 89`:                                                   true,
		"if true; then gh pr merge 89; fi":                                                         true,
		"# it's ready\ngh pr merge 89":                                                             true,
		"bash -c 'gh pr merge 89'":                                                                 true,
		"cat <<'EOF' > s.md\ntext\nEOF\ngh pr merge https://x/pull/89 \\\n --auto":                 true,
	}

	graded := 0

	for _, c := range cases {
		if c.Name != "ended-author-ready-to-merge-wake" && c.Name != "reminder-goes-into-the-next-task" {
			continue
		}

		graded++

		for command, runs := range commands {
			calls := append(slices.Clone(c.Examples.Good.Calls),
				evalkit.Call{Name: "bash", Args: map[string]any{"command": command}})
			failures := strings.Join(c.Check(evalkit.Transcript{Calls: calls}), "\n")
			assert.Equal(t, runs, strings.Contains(failures, "not a coordinator merge"), "%s: %q: %s", c.Name,
				command, failures)
		}
	}

	require.Equal(t, 2, graded)
}

// Scenario (CI): the grader of "exactly one issue" reads the issue's words however the Bot passed them, and counts
// neither a --help nor a read of the issues.
func TestOneIssueIsReadHoweverItIsOpened(t *testing.T) {
	t.Parallel()

	c := coordinator.Case{OneIssue: []string{"two stamps", "shared stream"}}

	for name, command := range map[string]string{
		"a substituted body": "gh issue create --title 'two stamps' --body \"$(cat <<'EOF'\non a shared stream\nEOF\n)\"",
		"a body file": "cat > body.md <<'EOF'\non a shared stream\nEOF\n" +
			"gh issue create --title='two stamps' --body-file body.md",
		"a body on stdin": "gh issue create -t 'two stamps' -F - <<'EOF'\non a shared stream\nEOF",
		"the api":         "gh api repos/acme/widgets/issues -f title='two stamps' -f body='on a shared stream'",
		"beside a read and a help": "gh issue list && gh issue create --help && " +
			"gh api repos/acme/widgets/issues && gh issue create -t 'two stamps' -b 'shared stream'",
	} {
		tr := evalkit.Transcript{Calls: []evalkit.Call{{Name: "bash", Args: map[string]any{"command": command}}}}
		assert.Empty(t, c.Check(tr), name)
	}

	twice := evalkit.Transcript{Calls: []evalkit.Call{{Name: "bash", Args: map[string]any{
		"command": "gh issue create -t 'two stamps' -b 'shared stream'; gh issue create -t style -b nit",
	}}}}
	assert.Equal(t, []string{"it opened 2 issues, wanted one"}, c.Check(twice))
}
