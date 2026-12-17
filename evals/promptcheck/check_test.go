package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsPromptSurfacePath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path string
		want bool
	}{
		// On the prompt surface.
		{"internal/node/runner/prompt.go", true},
		{"internal/controlplane/orchestration/handoff.go", true},
		{"deploy/profiles/reviewer.yaml", true},
		{"deploy/profiles/implementer.yaml", true},
		{"deploy/coordinator/AGENTS.md", true},
		{"internal/controlplane/clientcli/skills/hypomnema-coordinator/SKILL.md", true},
		{"internal/controlplane/clientcli/skills/hypomnema-coordinator/guide.md", true},
		{"internal/controlplane/clientcli/skills/hypomnema-coordinator/references/review.md", true},
		{"internal/shared/agenttool/catalog.go", true},
		{"internal/shared/agenttool/guide.go", true},
		{"internal/shared/agenttool/serverguide.go", true},
		{"internal/shared/agenttool/switches.go", true},
		{"internal/shared/agenttool/memory.go", true},
		{"internal/controlplane/agentapi/artifacts.go", true},
		{"internal/controlplane/agentapi/inbox.go", true},
		{"internal/controlplane/clientcli/bots.go", true},

		// Not on the prompt surface.
		{"deploy/profiles/files.go", false},
		{"internal/node/runner/prompt_test.go", false},
		{"internal/node/runner/runner.go", false},
		{"internal/controlplane/orchestration/handoff_test.go", false},
		{"internal/controlplane/orchestration/tasktranscript.go", false},
		{"internal/shared/agenttool/exec_ca.go", false},
		{"internal/shared/agenttool/switches_test.go", false},
		{"internal/controlplane/agentapi/artifacts_test.go", false},
		{"internal/controlplane/clientcli/bots_test.go", false},
		{"internal/controlplane/clientcli/runs.go", false},
		{"deploy/coordinator/setup-box.sh", false},
		{"docs/ci.md", false},
		{"AGENTS.md", false},
		{"evals/reviewer/cases.json", false},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, isPromptSurfacePath(tc.path), "path %q", tc.path)
	}
}

func TestTouchesPromptSurface(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		path string
		base string
		head string
		want bool
	}{
		{
			name: "go comment-only change is exempt",
			path: "internal/node/runner/prompt.go",
			base: "package runner\n\n// old comment\nconst prompt = \"hello\"\n",
			head: "package runner\n\n// new comment\n/* block comment */\nconst prompt = \"hello\"\n",
			want: false,
		},
		{
			name: "go string literal containing slashes is not a comment",
			path: "internal/node/runner/prompt.go",
			base: "package runner\n\nconst prompt = \"// old\"\n",
			head: "package runner\n\nconst prompt = \"// new\"\n",
			want: true,
		},
		{
			name: "the hand-off's text is prompt surface (issue #689)",
			path: "internal/controlplane/orchestration/handoff.go",
			base: "package orchestration\n\nconst handoffIntro = \"Another worker began this task.\"\n",
			head: "package orchestration\n\nconst handoffIntro = \"Another worker began this task; read it.\"\n",
			want: true,
		},
		{
			name: "a comment of the hand-off's text is exempt",
			path: "internal/controlplane/orchestration/handoff.go",
			base: "package orchestration\n\n// old\nconst handoffIntro = \"x\"\n",
			head: "package orchestration\n\n// new\nconst handoffIntro = \"x\"\n",
			want: false,
		},
		{
			name: "go new prompt-surface file with tool description triggers",
			path: "internal/controlplane/agentapi/newtool.go",
			base: "",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func newTool() agenttool.BrowserTool { return agenttool.BrowserTool{Name: \"x\", Description: \"new tool\"} }\n",
			want: true,
		},
		{
			name: "go new agentapi helper file without tool descriptions is exempt",
			path: "internal/controlplane/agentapi/helper.go",
			base: "",
			head: "package agentapi\n\nfunc helper() int { return 1 }\n",
			want: false,
		},
		{
			name: "agentapi file without BrowserTool logic change is exempt",
			path: "internal/controlplane/agentapi/gitssh.go",
			base: "package agentapi\n\nfunc gitSSH() string { return \"a\" }\n",
			head: "package agentapi\n\nfunc gitSSH() string { return \"b\" }\n",
			want: false,
		},
		{
			name: "agentapi handler change outside BrowserTool definition is exempt",
			path: "internal/controlplane/agentapi/secrets.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func readsSecrets(a bool) bool { return a }\n" +
				"func secretTools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"secret_list\", Description: \"List secrets.\"}}\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func readsSecrets(a, ro bool) bool { return a && !ro }\n" +
				"func secretTools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"secret_list\", Description: \"List secrets.\"}}\n}\n",
			want: false,
		},
		{
			name: "agentapi passthrough BrowserTool with handler change is exempt",
			path: "internal/controlplane/agentapi/mcp.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type Server struct{}\n" +
				"func (s *Server) mcpToolList(ts []agenttool.BrowserTool) []agenttool.BrowserTool {\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tfor _, t := range ts {\n" +
				"\t\tout = append(out, agenttool.BrowserTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})\n" +
				"\t}\n\treturn out\n}\n" +
				"func (s *Server) mcpInput() string { return \"old\" }\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type Server struct{}\n" +
				"func (s *Server) mcpToolList(ts []agenttool.BrowserTool) []agenttool.BrowserTool {\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tfor _, t := range ts {\n" +
				"\t\tout = append(out, agenttool.BrowserTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})\n" +
				"\t}\n\treturn out\n}\n" +
				"func (s *Server) mcpInput() string { return \"new\" }\n",
			want: false,
		},
		{
			name: "agentapi passthrough BrowserTool with shadowed local t change is exempt",
			path: "internal/controlplane/agentapi/tools.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type Server struct{}\n" +
				"func (s *Server) toolList(ts []agenttool.BrowserTool) []agenttool.BrowserTool {\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tfor _, t := range ts {\n" +
				"\t\tout = append(out, agenttool.BrowserTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})\n" +
				"\t}\n\treturn out\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type Server struct{}\n" +
				"func (s *Server) toolList(ts []agenttool.BrowserTool, extra func() (agenttool.BrowserTool, bool)) []agenttool.BrowserTool {\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tif t, ok := extra(); ok { out = append(out, t) }\n" +
				"\tfor _, t := range ts {\n" +
				"\t\tout = append(out, agenttool.BrowserTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})\n" +
				"\t}\n\treturn out\n}\n",
			want: false,
		},
		{
			name: "agentapi direct Description change triggers",
			path: "internal/controlplane/agentapi/secrets.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func secretTools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"secret_list\", Description: \"Old desc.\"}}\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func secretTools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"secret_list\", Description: \"New desc.\"}}\n}\n",
			want: true,
		},
		{
			name: "agentapi indirect local var in Description triggers",
			path: "internal/controlplane/agentapi/artifacts.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func artifactTool() agenttool.BrowserTool {\n" +
				"\twhere := \"in this chat\"\n" +
				"\treturn agenttool.BrowserTool{Name: \"show_artifact\", Description: \"Show \" + where}\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func artifactTool() agenttool.BrowserTool {\n" +
				"\twhere := \"in the chat\"\n" +
				"\treturn agenttool.BrowserTool{Name: \"show_artifact\", Description: \"Show \" + where}\n}\n",
			want: true,
		},
		{
			name: "agentapi InputSchema parameter description change triggers",
			path: "internal/controlplane/agentapi/artifacts.go",
			base: "package agentapi\n\nimport (\"encoding/json\"; \"example/agenttool\")\n\n" +
				"func artifactTool() agenttool.BrowserTool {\n" +
				"\traw, _ := json.Marshal(map[string]any{\"properties\": map[string]any{\"title\": map[string]any{\"description\": \"Old title.\"}}})\n" +
				"\treturn agenttool.BrowserTool{Name: \"show_artifact\", Description: \"Show\", InputSchema: raw}\n}\n",
			head: "package agentapi\n\nimport (\"encoding/json\"; \"example/agenttool\")\n\n" +
				"func artifactTool() agenttool.BrowserTool {\n" +
				"\traw, _ := json.Marshal(map[string]any{\"properties\": map[string]any{\"title\": map[string]any{\"description\": \"New title.\"}}})\n" +
				"\treturn agenttool.BrowserTool{Name: \"show_artifact\", Description: \"Show\", InputSchema: raw}\n}\n",
			want: true,
		},
		{
			name: "agentapi range over local tool table triggers",
			path: "internal/controlplane/agentapi/inbox.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func inboxTools() []agenttool.BrowserTool {\n" +
				"\ttools := []struct{ name, about string }{{\"inbox_add\", \"Old inbox.\"}}\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tfor _, t := range tools { out = append(out, agenttool.BrowserTool{Name: t.name, Description: t.about}) }\n" +
				"\treturn out\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"func inboxTools() []agenttool.BrowserTool {\n" +
				"\ttools := []struct{ name, about string }{{\"inbox_add\", \"New inbox.\"}}\n" +
				"\tvar out []agenttool.BrowserTool\n" +
				"\tfor _, t := range tools { out = append(out, agenttool.BrowserTool{Name: t.name, Description: t.about}) }\n" +
				"\treturn out\n}\n",
			want: true,
		},
		{
			name: "agentapi receiver package var description change triggers",
			path: "internal/controlplane/agentapi/messaging_tools.go",
			base: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type svc struct{ historyAbout string }\n" +
				"var svcs = []svc{{historyAbout: \"Old history.\"}}\n" +
				"func (m svc) tools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"wa_history\", Description: m.historyAbout + \" Use it.\"}}\n}\n",
			head: "package agentapi\n\nimport \"example/agenttool\"\n\n" +
				"type svc struct{ historyAbout string }\n" +
				"var svcs = []svc{{historyAbout: \"New history.\"}}\n" +
				"func (m svc) tools() []agenttool.BrowserTool {\n" +
				"\treturn []agenttool.BrowserTool{{Name: \"wa_history\", Description: m.historyAbout + \" Use it.\"}}\n}\n",
			want: true,
		},
		{
			name: "agenttool catalog.go version bump outside WhenToUse is exempt",
			path: "internal/shared/agenttool/catalog.go",
			base: "package agenttool\n\ntype Def struct{ Version, WhenToUse string }\n" +
				"func GH() Def { return Def{Version: \"1.0.0\", WhenToUse: \"Use gh.\"} }\n",
			head: "package agenttool\n\ntype Def struct{ Version, WhenToUse string }\n" +
				"func GH() Def { return Def{Version: \"1.1.0\", WhenToUse: \"Use gh.\"} }\n",
			want: false,
		},
		{
			name: "agenttool catalog.go WhenToUse change triggers",
			path: "internal/shared/agenttool/catalog.go",
			base: "package agenttool\n\ntype Def struct{ Version, WhenToUse string }\n" +
				"func GH() Def { return Def{Version: \"1.0.0\", WhenToUse: \"Use gh.\"} }\n",
			head: "package agenttool\n\ntype Def struct{ Version, WhenToUse string }\n" +
				"func GH() Def { return Def{Version: \"1.0.0\", WhenToUse: \"Load github skill.\"} }\n",
			want: true,
		},
		{
			name: "agenttool switches.go logic and UI Description outside WhenToUse is exempt",
			path: "internal/shared/agenttool/switches.go",
			base: "package agenttool\n\nconst ToolA = \"a\"\ntype ToolFamily struct{ Name, Description, WhenToUse string }\n" +
				"var ToolFamilies = []ToolFamily{{Name: \"web\", Description: \"Old UI\", WhenToUse: \"Use web.\"}}\n" +
				"func Allows(s string) bool { return s == ToolA }\n",
			head: "package agenttool\n\nconst ToolA = \"a\"\nconst ToolB = \"b\"\n" +
				"type ToolFamily struct{ Name, Description, WhenToUse string }\n" +
				"var ToolFamilies = []ToolFamily{{Name: \"web\", Description: \"New UI\", WhenToUse: \"Use web.\"}}\n" +
				"func Allows(s string) bool { return s == ToolA || s == ToolB }\n",
			want: false,
		},
		{
			name: "agenttool switches.go WhenToUse change triggers",
			path: "internal/shared/agenttool/switches.go",
			base: "package agenttool\n\ntype ToolFamily struct{ Name, WhenToUse string }\n" +
				"var ToolFamilies = []ToolFamily{{Name: \"web\", WhenToUse: \"Old guide.\"}}\n",
			head: "package agenttool\n\ntype ToolFamily struct{ Name, WhenToUse string }\n" +
				"var ToolFamilies = []ToolFamily{{Name: \"web\", WhenToUse: \"New guide.\"}}\n",
			want: true,
		},
		{
			name: "agenttool memory.go helper change outside MemoryDates and MemoryUsage is exempt",
			path: "internal/shared/agenttool/memory.go",
			base: "package agenttool\n\nconst MemoryDates = \"dates\"\nfunc MemoryUsage(u, l int) string { return \"ok\" }\n" +
				"func HumanSize(n int) string { return \"1B\" }\n",
			head: "package agenttool\n\nconst MemoryDates = \"dates\"\nfunc MemoryUsage(u, l int) string { return \"ok\" }\n" +
				"func HumanSize(n int) string { return \"2B\" }\n",
			want: false,
		},
		{
			name: "agenttool memory.go MemoryDates change triggers",
			path: "internal/shared/agenttool/memory.go",
			base: "package agenttool\n\nconst MemoryDates = \"old dates\"\n",
			head: "package agenttool\n\nconst MemoryDates = \"new dates\"\n",
			want: true,
		},
		{
			name: "yaml comment-only change is exempt",
			path: "deploy/profiles/reviewer.yaml",
			base: "# old provenance\nname: reviewer\ninstructions: |\n  Rule one.\n",
			head: "# new provenance\n# another comment\nname: reviewer\ninstructions: |\n  Rule one.\n",
			want: false,
		},
		{
			name: "yaml hash inside block scalar is prompt text not comment",
			path: "deploy/profiles/reviewer.yaml",
			base: "name: reviewer\ninstructions: |\n  Rule one.\n",
			head: "name: reviewer\ninstructions: |\n  # Heading\n  Rule one.\n",
			want: true,
		},
		{
			name: "markdown html comment-only change is exempt",
			path: "deploy/coordinator/AGENTS.md",
			base: "<!-- old note -->\n# Rules\n\nKeep it short.\n",
			head: "<!-- updated\nmultiline note -->\n# Rules\n\nKeep it short.\n",
			want: false,
		},
		{
			name: "markdown visible text change triggers",
			path: "internal/controlplane/clientcli/skills/hypomnema-coordinator/guide.md",
			base: "# Guide\n\nRule one.\n",
			head: "# Guide\n\nRule one, updated.\n",
			want: true,
		},
		{
			name: "markdown html comment inside fenced code block triggers",
			path: "internal/controlplane/clientcli/skills/hypomnema-coordinator/references/review.md",
			base: "```html\n<!-- marker-a -->\n```\n",
			head: "```html\n<!-- marker-b -->\n```\n",
			want: true,
		},
		{
			name: "bots.go change outside FormatBotPrompt is exempt",
			path: "internal/controlplane/clientcli/bots.go",
			base: "package clientcli\n\nconst whoSpeaks = \"hi\"\n" +
				"func FormatBotPrompt() string { return whoSpeaks }\nfunc botsList() int { return 1 }\n",
			head: "package clientcli\n\nconst whoSpeaks = \"hi\"\n" +
				"func FormatBotPrompt() string { return whoSpeaks }\nfunc botsList() int { return 2 }\n",
			want: false,
		},
		{
			name: "bots.go comment-only change inside FormatBotPrompt is exempt",
			path: "internal/controlplane/clientcli/bots.go",
			base: "package clientcli\n\nfunc FormatBotPrompt() string {\n\t// old\n\treturn \"hi\"\n}\n",
			head: "package clientcli\n\nfunc FormatBotPrompt() string {\n\t// new\n\treturn \"hi\"\n}\n",
			want: false,
		},
		{
			name: "bots.go change inside FormatBotPrompt triggers",
			path: "internal/controlplane/clientcli/bots.go",
			base: "package clientcli\n\nfunc FormatBotPrompt() string { return \"old\" }\n",
			head: "package clientcli\n\nfunc FormatBotPrompt() string { return \"new\" }\n",
			want: true,
		},
		{
			name: "bots.go change to whoSpeaks helper const triggers",
			path: "internal/controlplane/clientcli/bots.go",
			base: "package clientcli\n\nconst whoSpeaks = \"old\"\nfunc FormatBotPrompt() string { return whoSpeaks }\n",
			head: "package clientcli\n\nconst whoSpeaks = \"new\"\nfunc FormatBotPrompt() string { return whoSpeaks }\n",
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, touchesPromptSurface(tc.path, []byte(tc.base), []byte(tc.head)))
		})
	}
}

func TestHasEvalResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "results file under evals in Verification",
			body: "## Why\nFix prompt.\n\n## Verification\n- Ran worker eval: `evals/results/worker-2026-12-09.json`\n",
			want: true,
		},
		{
			name: "before/after table in Verification",
			body: "## Verification\n\n| Eval | Model | Before | After |\n|---|---|---|---|\n| reviewer | Opus | 8/9 | 9/9 |\n",
			want: true,
		},
		{
			name: "baseline/after table under subheading in Verification",
			body: "## Verification\n\n### Eval\n\n" +
				"| Eval | Model | Baseline | After |\n|---|---|---|---|\n| reviewer | Opus | 7/8 | 8/8 |\n",
			want: true,
		},
		{
			name: "shell comments inside fenced blocks do not end Verification",
			body: "## Verification\n\n```sh\n# claude-subscription/claude-opus-5-5\n" +
				"go test ./evals/worker -args -live\n```\n\n" +
				"~~~\n# codex-subscription/gpt-6.2-sol\n~~~\n\n" +
				"| Eval | Model | Before | After |\n|---|---|---|---|\n| reviewer | Opus | 8/9 | 9/9 |\n",
			want: true,
		},
		{
			name: "heading inside a fence does not start Verification",
			body: "## Why\n\n```md\n## Verification\n```\n\n" +
				"| Eval | Model | Before | After |\n|---|---|---|---|\n| reviewer | Opus | 8/9 | 9/9 |\n",
			want: false,
		},
		{
			name: "inline triple-backtick code span before Verification does not open a fence",
			body: "## Why\n\n```inline `code` ```\n\n## Verification\n\n" +
				"| Eval | Model | Before | After |\n|---|---|---|---|\n| reviewer | Opus | 8/9 | 9/9 |\n",
			want: true,
		},
		{
			name: "inline triple-backtick code span inside Verification does not swallow Risks",
			body: "## Verification\n\n```inline `code` ```\n\n## Risks\n" +
				"See `evals/results/worker-2026-12-09.json`.\n",
			want: false,
		},
		{
			name: "missing Verification section fails",
			body: "## Why\nChanged prompt.\n\n## What changed\n" +
				"| Eval | Model | Before | After |\n|---|---|---|---|\n| reviewer | Opus | 8/9 | 9/9 |\n",
			want: false,
		},
		{
			name: "eval result only in Risks section fails",
			body: "## Verification\n- `go test ./...`: pass\n\n## Risks\nSee `evals/results/worker-2026-12-09.json`.\n",
			want: false,
		},
		{
			name: "template placeholder path fails",
			body: "## Verification\n- Will run `evals/results/<eval>-<time>.json`.\n",
			want: false,
		},
		{
			name: "html comment inside Verification does not count",
			body: "## Verification\n<!-- evals/results/worker-2026-12-09.json -->\n- `go test ./...`: pass\n",
			want: false,
		},
		{
			name: "non-eval table without before/after fails",
			body: "## Verification\n\n| Check | Result |\n|---|---|\n| make lint | pass |\n",
			want: false,
		},
		{
			name: "contract-test before/after table without eval or model fails",
			body: "## Verification\n\n| Test | Before | After |\n|---|---|---|\n| TestX | fail | pass |\n",
			want: false,
		},
		{
			name: "before/after table with model but no eval fails",
			body: "## Verification\n\n| Model | Before | After |\n|---|---|---|\n| Opus | 8/9 | 9/9 |\n",
			want: false,
		},
		{
			name: "before/after table with eval but no model fails",
			body: "## Verification\n\n| Eval | Before | After |\n|---|---|---|\n| reviewer | 8/9 | 9/9 |\n",
			want: false,
		},
		{
			name: "prose mentioning before and after without table fails",
			body: "## Verification\n- Ran before and after checks, all good.\n",
			want: false,
		},
		{
			name: "small prompt change with go test ./evals/... ok output",
			body: "## Verification\n- " + smallChangePhrase + "\n\n```\n$ go test ./evals/...\n" +
				"ok  \tgithub.com/kl3inIT/hypomnema/evals/promptcheck\t0.123s\n```\n",
			want: true,
		},
		{
			name: "small prompt change with inline go test ./evals/... pass line",
			body: "## Verification\n- `" + smallChangePhrase + "`\n" +
				"- `go test -count=1 ./evals/...`: PASS\n",
			want: true,
		},
		{
			name: "small prompt change phrase without contract test result fails",
			body: "## Verification\n- " + smallChangePhrase + "\n",
			want: false,
		},
		{
			name: "small prompt change phrase with command only and no pass line fails",
			body: "## Verification\n- " + smallChangePhrase + "\n" +
				"- `go test ./evals/...`\n- `make lint`: pass\n",
			want: false,
		},
		{
			name: "small prompt change phrase with failing evals test fails",
			body: "## Verification\n- " + smallChangePhrase + "\n" +
				"- `go test ./evals/...`\nFAIL\tgithub.com/kl3inIT/hypomnema/evals/promptcheck\t0.123s\n",
			want: false,
		},
		{
			name: "small prompt change phrase with non-evals go test fails",
			body: "## Verification\n- " + smallChangePhrase + "\n- `go test ./...`: pass\n",
			want: false,
		},
		{
			name: "contract test result without small prompt change phrase fails",
			body: "## Verification\n- `go test ./evals/...`: PASS\n",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, hasEvalResult(tc.body))
		})
	}
}

func TestCheckRepoEndToEnd(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		// #nosec G204 -- test helper invoking git with fixed test arguments
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}

	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}

	runGit("init", "-b", "main")
	write("deploy/profiles/reviewer.yaml", "# base comment\nname: reviewer\ninstructions: |\n  Rule one.\n")
	write("internal/node/runner/prompt.go", "package runner\n\nconst p = \"base\"\n")
	runGit("add", ".")
	runGit("commit", "-m", "base")

	// Comment-only commit on prompt surface should pass without eval result.
	runGit("checkout", "-b", "comment-only")
	write("deploy/profiles/reviewer.yaml", "# updated comment\nname: reviewer\ninstructions: |\n  Rule one.\n")
	write("internal/node/runner/prompt.go", "package runner\n\n// comment\nconst p = \"base\"\n")
	runGit("add", ".")
	runGit("commit", "-m", "comment only")

	res, err := checkRepo(t.Context(), dir, "main", "HEAD", "## Verification\n- `go test ./...`: pass\n")
	require.NoError(t, err)
	assert.True(t, res.OK, "comment-only diff should pass: %s", res.Message)

	// Real prompt-surface change: fails without eval result, passes with one.
	runGit("checkout", "-b", "prompt-change", "main")
	write("deploy/profiles/reviewer.yaml", "# base comment\nname: reviewer\ninstructions: |\n  Rule one, changed.\n")
	runGit("add", ".")
	runGit("commit", "-m", "change reviewer instructions")

	res, err = checkRepo(t.Context(), dir, "main", "HEAD", "## Verification\n- `go test ./...`: pass\n")
	require.NoError(t, err)
	assert.False(t, res.OK, "prompt-surface change without eval result must fail")
	assert.Contains(t, res.Touched, "deploy/profiles/reviewer.yaml")

	withTable := "## Verification\n\n| Eval | Model | Before | After |\n|---|---|---|---|\n" +
		"| reviewer | Opus | 7/8 | 8/8 |\n"
	res, err = checkRepo(t.Context(), dir, "main", "HEAD", withTable)
	require.NoError(t, err)
	assert.True(t, res.OK, "prompt-surface change with before/after table must pass: %s", res.Message)

	smallNoTest := "## Verification\n- " + smallChangePhrase + "\n"
	res, err = checkRepo(t.Context(), dir, "main", "HEAD", smallNoTest)
	require.NoError(t, err)
	assert.False(t, res.OK, "small prompt change without contract-test result must fail")

	smallWithTest := "## Verification\n- " + smallChangePhrase + "\n" +
		"- `go test ./evals/...`\nok  \tgithub.com/kl3inIT/hypomnema/evals/promptcheck\t0.100s\n"
	res, err = checkRepo(t.Context(), dir, "main", "HEAD", smallWithTest)
	require.NoError(t, err)
	assert.True(t, res.OK, "small prompt change with contract-test result must pass: %s", res.Message)
}

func TestCheckRepoIgnoresPromptChangesOnlyOnBase(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		// #nosec G204 -- test helper invoking git with fixed test arguments
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}

	runGit("init", "-b", "main")
	write("internal/node/runner/prompt.go", "package runner\n\nconst p = \"base\"\n")
	write("other.txt", "a\n")
	runGit("add", ".")
	runGit("commit", "-m", "base")

	runGit("checkout", "-b", "branch")
	write("other.txt", "b\n")
	runGit("add", ".")
	runGit("commit", "-m", "branch work")

	runGit("checkout", "main")
	write("internal/node/runner/prompt.go", "package runner\n\nconst p = \"changed on main\"\n")
	runGit("add", ".")
	runGit("commit", "-m", "main changes prompt")
	runGit("checkout", "branch")

	res, err := checkRepo(t.Context(), dir, "main", "HEAD", "## Verification\n- `go test ./...`: pass\n")
	require.NoError(t, err)
	assert.True(t, res.OK, "a prompt change that is only on main must not count against the branch: %s", res.Message)
	assert.Empty(t, res.Touched)
}

func TestCheckRepoFailureMessageNamesEvalAndModel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		// #nosec G204 -- test helper invoking git with fixed test arguments
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}

	promptFile := filepath.Join(dir, "internal/node/runner/prompt.go")
	writePrompt := func(content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(promptFile, []byte(content), 0o600))
	}

	runGit("init", "-b", "main")
	require.NoError(t, os.MkdirAll(filepath.Dir(promptFile), 0o750))
	writePrompt("package runner\n\nconst p = \"a\"\n")
	runGit("add", ".")
	runGit("commit", "-m", "base")
	runGit("checkout", "-b", "change")
	writePrompt("package runner\n\nconst p = \"b\"\n")
	runGit("commit", "-am", "change")

	res, err := checkRepo(t.Context(), dir, "main", "HEAD", "## Verification\n- ok\n")
	require.NoError(t, err)
	require.False(t, res.OK)
	assert.Contains(t, res.Message, "must name an eval and a model")
}
