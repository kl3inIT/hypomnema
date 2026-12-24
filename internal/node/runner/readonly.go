package runner

import (
	"encoding/json"
	"strings"
)

// ReadOnlyDeniedCommands are the shell command prefixes denied for a fork's review on a public repository
// (issue #2477, rows 1 and 2): package managers, test runners, interpreters, shells, and git's code-running and
// push forms. Taken from anthropics/claude-code-action src/github/validation/untrusted-pr.ts:21-78 (commit d305b0f)
// plus "git push" (docs/security.md:118).
var ReadOnlyDeniedCommands = []string{
	// JavaScript
	"bun", "bunx", "deno", "jest", "node", "npm", "npx", "pnpm", "ts-node", "tsx", "vitest", "yarn",
	// Python
	"hatch", "nox", "pip", "pip3", "pipenv", "poetry", "pytest", "python", "python3", "tox", "uv", "uvx",
	// Other languages and build tools
	"bundle", "cargo", "cmake", "composer", "docker", "dotnet", "go", "gradle", "./gradlew", "java", "just",
	"make", "mvn", "./mvnw", "perl", "php", "rake", "rspec", "ruby", "task",
	// Shells
	"bash", "dash", "sh", "zsh",
	// Git code-running forms and push
	"git config", "git -c", "git push",
	// glab's plain writes on a merge request (issue #2930; owner, 2026-12-24). "note" covers `note list` too:
	// discussions are read with `glab api`. A prefix list is no boundary: another spelling is not denied.
	"glab mr approve", "glab mr merge", "glab mr accept", "glab mr note", "glab mr comment",
}

// ClaudeReadOnlyDisallowedTools returns the comma-separated --disallowedTools entries added for a read-only fork
// review on Claude Code: edit/write tools stay off, and each command in ReadOnlyDeniedCommands is denied as
// Bash(<cmd>:*) while keeping Bash itself available for gh and read-only inspection.
func ClaudeReadOnlyDisallowedTools() string {
	entries := make([]string, 0, 3+len(ReadOnlyDeniedCommands))
	entries = append(entries, "Edit", "Write", "NotebookEdit")

	for _, cmd := range ReadOnlyDeniedCommands {
		entries = append(entries, "Bash("+cmd+":*)")
	}

	return strings.Join(entries, ",")
}

// CodexReadOnlyRules returns the Starlark execpolicy rules written to $CODEX_HOME/rules/default.rules for a
// read-only fork review (openai/codex codex-rs/core/src/exec_policy.rs:749-773, codex-rs/core/src/tools/orchestrator.rs:195):
// every command in ReadOnlyDeniedCommands plus apply_patch is marked decision = "forbidden".
func CodexReadOnlyRules() string {
	var b strings.Builder

	writeRule := func(tokens []string) {
		raw, _ := json.Marshal(tokens) //nolint:errchkjson // []string always encodes.
		b.WriteString("prefix_rule(pattern = ")
		b.WriteString(strings.ReplaceAll(string(raw), ",", ", "))
		b.WriteString(`, decision = "forbidden")` + "\n")
	}

	for _, cmd := range ReadOnlyDeniedCommands {
		writeRule(strings.Fields(cmd))
	}

	writeRule([]string{"apply_patch"})

	return b.String()
}

// CodexReadOnlyHooks returns the $CODEX_HOME/hooks.json content that blocks Codex's built-in apply_patch/Edit tool
// via PreToolUse exit code 2 with a non-empty stderr reason (openai/codex
// codex-rs/core/src/tools/handlers/apply_patch.rs:373-378, codex-rs/hooks/src/events/pre_tool_use.rs:268-283:
// exit 2 with empty stderr is treated as a failed hook rather than a block).
func CodexReadOnlyHooks() string {
	return `{"hooks":{"PreToolUse":[{"matcher":"^(apply_patch|Edit)$",` +
		`"hooks":[{"type":"command","command":"echo edits are off for this read-only review >&2 && exit 2",` +
		`"timeout_sec":5}]}]}}` + "\n"
}
