package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #1336): the role routing is a role's, not a profile's. `hypomnema roles routing` prints it,
// `roles routing-apply` replaces it, and `roles metrics` summarizes settled attempts.
func TestRolesRoutingFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "roles", "routing")
	require.NoError(t, err)
	assert.Contains(t, out, "implementer:")
	assert.Contains(t, out, "architect:")
	assert.Contains(t, out, "reviewer:")

	// On a fresh DB before any routing-apply, --chains agrees with `roles routing` on the effective default chains.
	defaultChains, err := w.cmd(t, "roles", "routing", "--chains")
	require.NoError(t, err)
	assert.Contains(t, defaultChains, "implementer/broad\t#1\tclaude\tclaude-subscription/claude-opus-5-5\t")
	assert.Contains(t, defaultChains, "architect/broad\t#1\tclaude\tclaude-subscription/claude-fable-5-2\t")
	assert.Contains(t, defaultChains, "implementer/quick\t#2\tomp\topencode-go/DeepSeek V4.1 Flash 1017\t")
	assert.Contains(t, defaultChains, "reviewer/quick\t#1\tcodex\tcodex-subscription/gpt-6.2-sol\t")

	// Reverse: once a custom mapping is stored via routing-apply, --chains prints the saved chains, not the default.
	storedYAML := `implementer:
  broad: &chain
    - {runtime: codex, provider: codex-subscription, model: gpt-6.1-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
  narrow: *chain
  quick: *chain
architect: {broad: *chain, narrow: *chain, quick: *chain}
explorer: {broad: *chain, narrow: *chain, quick: *chain}
reviewer: {broad: *chain, narrow: *chain, quick: *chain}
`
	_, err = w.cmdIn(t, storedYAML, "roles", "routing-apply", "-")
	require.NoError(t, err)

	chains, err := w.cmd(t, "roles", "routing", "--chains")
	require.NoError(t, err)
	assert.Contains(t, chains, "implementer/broad\t#1\tcodex\tcodex-subscription/gpt-6.1-sol\t")
	assert.NotContains(t, chains, "claude-opus-5-5")
	assert.Contains(t, chains, "reviewer/quick\t#1\tcodex\tcodex-subscription/gpt-6.1-sol\t")

	_, err = w.cmd(t, "roles", "metrics")
	require.NoError(t, err)

	assert.Contains(t, Usage(), "hypomnema roles routing\n")
	assert.NotContains(t, Usage(), "hypomnema profiles routing")
	assert.Contains(t, Commands(), "roles")
}

// Scenario (issue #1336): --instructions-file sets a Bot's instructions.
func TestABotsInstructionsFromTheCLI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	var changed openapi.Bot
	w.jsonCmd(t, &changed, "You answer about maps.\n", "bots", "set", "maps", "--instructions-file", "-")
	assert.Equal(t, "You answer about maps.", changed.Instructions)
}

// Scenario (issue #2065): a caller passing --profile planner to tasks create gets a clear error naming architect.
func TestTasksCreatePlannerErrorsNamingArchitect(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "Design module")

	_, err := w.cmd(t, "tasks", "create", run.Id, "--profile", "planner", "--spec", "Design the module")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")

	_, err = w.cmdIn(t, "name: planner\ndescription: Old pinned planner.\nruntime: claude\n",
		"profiles", "apply", "-")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")
}
