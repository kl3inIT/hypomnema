package texts_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
)

func names(tools []evalkit.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}

	return out
}

// Scenario: the evals read the repository's own texts: the worker prompt with the profile's instruction and the
// spec, the worker's tools from its MCP server, the coordinator skill as the CLI prints it, and the main Bot's
// rules, prompt and tools from an in-process control plane.
func TestTextsComeFromTheRepository(t *testing.T) {
	t.Parallel()

	o, err := texts.WorkerOffer("implementer", "Rename the setting.")
	require.NoError(t, err)

	prompt := texts.WorkerPrompt(o)
	assert.Contains(t, prompt, "Rename the setting.")
	assert.Contains(t, prompt, "Run the checks of what you changed, once")
	assert.Contains(t, prompt, "Stay within its scope", "the implementer profile's instruction")
	assert.Contains(t, prompt, "publish_branch")

	reviewer, err := texts.LoadProfile("reviewer")
	require.NoError(t, err)
	assert.Contains(t, reviewer.Instructions, "Verdict: correct")

	tools, err := texts.WorkerTools(t.Context(), t.TempDir())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ask", "finish", "publish_branch", "publish_pr_body"}, names(tools))

	guide, err := texts.Skill(t.Context(), t, "hypomnema-coordinator")
	require.NoError(t, err)
	assert.Contains(t, guide, "## Choosing a role and kind")

	refs, err := texts.References(t.Context(), t)
	require.NoError(t, err)
	assert.Contains(t, refs, "review")

	botPrompt, botTools, err := texts.MainBot(t, texts.Persona{Name: "Hypo", Instructions: "You coordinate."})
	require.NoError(t, err)
	assert.Contains(t, botPrompt, "# Hypomnema bot")
	assert.Contains(t, botPrompt, "You coordinate.")
	assert.Contains(t, botPrompt, "## Tools")
	assert.Contains(t, botPrompt, "## Bots and profiles", "the main Bot's part")
	assert.Subset(t, names(botTools), []string{"web_fetch", "web_search", "zalo_send", "whatsapp_send", "inbox_add",
		"inbox_done", "memory"})
}

// Scenario (review of PR #2493): a live run plays the main Bot's own instructions and memory, read as `hypomnema bots
// prompt --json` gives them, rendered by this checkout's clientcli.FormatBotPrompt with the in-process control
// plane's tools, so a change to the formatter is a change to the eval's input.
func TestMainBotWithItsOwnPersona(t *testing.T) {
	t.Parallel()

	own, err := texts.PersonaOf([]byte(`{"instructions":"You are Hypo, the owner's own.",` +
		`"memory_entries":["The owner's real memory."],"memory_limit":2200,"owner_memory_limit":1375}`))
	require.NoError(t, err)

	prompt, tools, err := texts.MainBot(t, own)
	require.NoError(t, err)

	assert.Contains(t, prompt, "You are Hypo, the owner's own.\n\n## Who is speaking", "rendered by the formatter")
	assert.Contains(t, prompt, "The owner's real memory.")
	assert.Contains(t, prompt, "## Tools", "the in-process control plane's tools")
	assert.Contains(t, prompt, "## Bots and profiles", "the main Bot's part")
	assert.NotContains(t, prompt, texts.Hypo.Instructions)
	assert.Contains(t, names(tools), "web_fetch")
}

// Scenario (review of PR #2493): the reviewer reads the coordinator's review reference with its review spec, so a
// change to references/review.md is a change to the reviewer eval's input.
func TestReviewReference(t *testing.T) {
	t.Parallel()

	ref, err := texts.ReviewReference(t.Context(), t)
	require.NoError(t, err)

	want, err := texts.Skill(t.Context(), t, "hypomnema-coordinator", "--reference", "review")
	require.NoError(t, err)
	assert.Contains(t, ref, want)
	assert.Contains(t, ref, "Copy an owner's acceptance condition into the spec word for word")
}
