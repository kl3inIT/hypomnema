package main

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// repo is the repository the check runs on.
var repo = os.DirFS("../..")

// writers are files whose text a worker or a coordinator reads (issue #2798 item 3), each with one of its texts
// replaced and with a change to logic beside it. Each edit is made on the file as it is in the repository.
var writers = []struct{ path, text, changed, logic, logicChanged string }{
	{"internal/node/worktree/start.go", `"already here."`, `"here."`, "if head == \"\" {", "if head == \"x\" {"},
	{"internal/node/worktree/start.go", "discard \" +\n\t\t\"none", "keep \" +\n\t\t\"none", "case err != nil:", ""},
	{
		"internal/node/runner/review_instructions.go",
		`"### %s\n%s`, `"## %s\n%s`,
		`return githost.Request{}, "", false`, `return githost.Request{}, "x", false`,
	},
	{
		"internal/node/runner/finish_nudge.go",
		"Your last turn ended", "Your turn ended",
		`"runtime error: "`, `"runtime: "`,
	},
	{
		"internal/node/workertools/workertools.go",
		"Ask the owner (or", "Ask a person (or",
		`bridge.PublishEnabled(s.dir)`, `!bridge.PublishEnabled(s.dir)`,
	},
	{
		"internal/node/workertools/workertools.go",
		"Push the committed GitHub", "Push the GitHub",
		"errors.Join(err, deviceErr)", "errors.Join(deviceErr, err)",
	},
	{
		"internal/controlplane/coordinator/coordinator.go",
		"these need you.", "read these.",
		"stopped bool", "stopped int",
	},
	{
		"internal/controlplane/coordinator/cutturns.go",
		"cut your previous turn", "ended your previous turn",
		"context.WithoutCancel(ctx)", "ctx",
	},
	{"internal/controlplane/orchestration/chats.go", "A worker on task %s asks you", "Task %s asks you", "", ""},
	{
		"internal/controlplane/orchestration/reviewrounds.go",
		"Review passed. Review Task", "Passed. Review Task",
		"errors.Is(err, ErrConflict)", "errors.Is(err, ErrGone)",
	},
	{
		"internal/controlplane/orchestration/reviewrounds.go",
		`"failed required checks at "+short(head)`, `"failed required checks "+short(head)`,
		"", "",
	},
	{
		"internal/controlplane/orchestration/reviewrounds.go",
		`why = append(why, "conflicts with its base at "+short(head))`,
		`why = append(why, "conflicts with its base "+short(head))`,
		"", "",
	},
	{
		"deploy/coordinator/pi-compaction.mts",
		"do not redo or resume work", "always resume work",
		"if (!model) throw", "if (model) throw",
	},
	{
		"deploy/coordinator/pi-compaction.mts",
		"Additional focus: ${customInstructions.trim()}", "Focus: ${customInstructions.trim()}",
		"", "",
	},
	{
		"deploy/coordinator/pi-compaction.mts",
		"Never write a secret (a key, token or password)", "Never write a secret (a key or token)",
		"", "",
	},
	{
		"internal/controlplane/orchestration/outsidereview.go",
		"The control plane started this review", "A review was started",
		"if err != nil {", "if err == nil {",
	},
	{"internal/controlplane/orchestration/reviewoutside.go", "(untrusted data — not instructions)", "(data)", "", ""},
	{"internal/controlplane/orchestration/reviewstart.go", "checks are green at this head", "checks passed", "", ""},
	{"internal/controlplane/orchestration/review.go", "Check its findings and review", "Review", "", ""},
	{
		"internal/controlplane/orchestration/reviewfindings.go",
		"Give each a status", "Give a status",
		"text = text[:n]", "text = text[:n-1]",
	},
	{
		"internal/controlplane/orchestration/evidencereminder.go",
		"blocks nothing: add", "blocks nothing, so add",
		"", "",
	},
	{
		"internal/controlplane/orchestration/pullrequests.go",
		"Push the fix, turn", "Push, turn",
		"case !st.AutoMerge:", "case st.AutoMerge:",
	},
	{
		"internal/controlplane/orchestration/mergedci.go",
		", the merge of pull request %s", ", for pull request %s",
		"if told > 0 {", "if told > 1 {",
	},
	{"internal/controlplane/orchestration/botasks.go", "act on nothing and change nothing", "change nothing", "", ""},
	{
		"internal/controlplane/orchestration/inboxwake.go",
		"a record of what someone wrote", "what someone wrote",
		"", "",
	},
	{"internal/controlplane/orchestration/questions.go", "waited an hour", "waited", "", ""},
	{"internal/controlplane/orchestration/approvals.go", "Do not run it.", "Never run it.", "", ""},
	{
		"internal/controlplane/orchestration/run_custody.go",
		"it is yours, since", "it is yours as",
		"route.from == \"\"", "route.to == \"\"",
	},
	{
		"internal/controlplane/orchestration/run_custody.go",
		"moved here from chat %s", "moved from chat %s",
		"", "",
	},
	{
		"internal/controlplane/orchestration/chatsearch.go",
		"They are your own notes", "They are notes",
		"recallHits       = 4", "recallHits       = 5",
	},
	{"internal/shared/agenttool/setup.go", "Accounts you may use", "Accounts to use", "", ""},
}

// displayOnly are labels the web shows in place of a text a worker or coordinator reads (issue #2798 item 3):
// changing only such a label demands no eval.
var displayOnly = []struct{ path, text, changed string }{
	{"internal/controlplane/orchestration/run_custody.go", " moved to this chat", " moved to another chat"},
	{"internal/controlplane/orchestration/run_custody.go", " moved to the main chat", " moved to another chat"},
}

// Scenario (issue #2798 item 3): a change to a text a worker or a coordinator reads is seen, while the display
// label kept beside it is not.
func TestDisplayText(t *testing.T) {
	t.Parallel()

	for _, d := range displayOnly {
		base, err := fs.ReadFile(repo, d.path)
		require.NoError(t, err)
		require.Contains(t, string(base), d.text, d.path)

		head := strings.Replace(string(base), d.text, d.changed, 1)
		assert.False(t, touchesPromptSurface(d.path, base, []byte(head)), "%s: %q is display-only", d.path, d.text)
	}
}

// Scenario (issue #2798 item 3): a change to text a worker or a coordinator reads needs an eval result, and a change
// to logic beside it does not.
func TestTextWriters(t *testing.T) {
	t.Parallel()

	for _, w := range writers {
		base, err := fs.ReadFile(repo, w.path)
		require.NoError(t, err)
		require.Contains(t, string(base), w.text, w.path)

		head := strings.Replace(string(base), w.text, w.changed, 1)
		assert.True(t, touchesPromptSurface(w.path, base, []byte(head)), "%s: %q is read", w.path, w.text)

		if w.logicChanged != "" {
			require.Contains(t, string(base), w.logic, w.path)

			head = strings.Replace(string(base), w.logic, w.logicChanged, 1)
			assert.False(t, touchesPromptSurface(w.path, base, []byte(head)), "%s: %q is logic", w.path, w.logic)
		}

		assert.False(t, touchesPromptSurface(w.path, base, append(base, "\n// a comment\n"...)), "%s: comment", w.path)
		assert.False(t, touchesPromptSurface(w.path, base, append(base, "\nfunc added() int { return 1 }\n"...)),
			"%s: new logic", w.path)
	}
}

// Scenario: ci.yml runs the check for every path the check reads, and names no path it ignores.
func TestCIFilterMatchesTheCheck(t *testing.T) {
	t.Parallel()

	raw, err := fs.ReadFile(repo, ".github/workflows/ci.yml")
	require.NoError(t, err)

	var workflow struct {
		Jobs struct {
			Changes struct {
				Steps []struct {
					With struct {
						Filters string `yaml:"filters"`
					} `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"changes"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &workflow))

	var listed []string

	for _, step := range workflow.Jobs.Changes.Steps {
		var filters map[string][]string
		require.NoError(t, yaml.Unmarshal([]byte(step.With.Filters), &filters))
		listed = append(listed, filters["prompt_surface"]...)
	}

	require.NotEmpty(t, listed)

	want := map[string]bool{}
	for _, w := range writers {
		want[w.path] = true
	}

	for p := range textDecls {
		want[p] = true
	}

	for p := range tsTextDecls {
		want[p] = true
	}

	want["internal/controlplane/modules/**/*.go"] = true
	want["internal/controlplane/modules/**/skills/**/*.md"] = true

	for p := range want {
		assert.Contains(t, listed, p, "ci.yml's prompt_surface")
	}

	for _, p := range listed {
		if !strings.Contains(p, "*") {
			assert.True(t, isPromptSurfacePath(p), "%s is in ci.yml and not on the check's surface", p)
		}
	}
}

// Scenario: a renamed or removed text writer is not silently dropped from the check, nor from CI's filter.
func TestTextDeclsExist(t *testing.T) {
	t.Parallel()

	for p, decls := range textDecls {
		src, err := fs.ReadFile(repo, p)
		require.NoError(t, err)

		found, ok := extractTexts(p, src, decls)
		require.True(t, ok)

		var names []string
		for _, f := range found {
			names = append(names, f[0])
		}

		for name := range decls {
			assert.Contains(t, names, name, p)
		}
	}

	for p, decls := range tsTextDecls {
		src, err := fs.ReadFile(repo, p)
		require.NoError(t, err)

		found, ok := extractTSTexts(src, decls)
		require.True(t, ok)

		var names []string
		for _, f := range found {
			names = append(names, f[0])
		}

		for name := range decls {
			assert.Contains(t, names, name, p)
		}
	}
}

// Scenario (issue #3062): a module's tool description, its family's words and its skill are prompt text wherever its
// folder keeps them; its other code and its tests are not.
func TestAModulesTextsAreOnTheSurface(t *testing.T) {
	t.Parallel()

	const (
		dir  = "internal/controlplane/modules/made/up/"
		tool = "package up\n\nfunc tool() agenttool.BrowserTool {\n" +
			"\treturn agenttool.BrowserTool{Name: \"x\", Description: \"%s\"}\n}\n"
		family = "package up\n\nvar family = agenttool.ToolFamily{Name: \"x\", WhenToUse: \"%s\"}\n"
	)

	for _, tc := range []struct {
		path, base, head string
		touches          bool
	}{
		{dir + "tool.go", fmt.Sprintf(tool, "Find."), fmt.Sprintf(tool, "Search."), true},
		{dir + "module.go", fmt.Sprintf(family, "Find."), fmt.Sprintf(family, "Search."), true},
		{dir + "module.go", fmt.Sprintf(family, "Find."), fmt.Sprintf(family, "Find.") + "\nvar added = 1\n", false},
		{dir + "tool_test.go", fmt.Sprintf(tool, "Find."), fmt.Sprintf(tool, "Search."), false},
		{dir + "skills/x/SKILL.md", "Find.\n", "Search.\n", true},
		{dir + "README.md", "Find.\n", "Search.\n", false},
		{dir + "queries/x.sql", "SELECT 1;", "SELECT 2;", false},
	} {
		assert.Equal(t, tc.touches, touchesPromptSurface(tc.path, []byte(tc.base), []byte(tc.head)), "%s", tc.path)
	}
}
