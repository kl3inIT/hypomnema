package clientcli

import (
	"fmt"
	"strings"
	"testing"
	"time"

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
	assert.Contains(t, defaultChains, "implementer/quick\t#2\tomp\topencode-free/deepseek-v4.1-flash-free\t")
	assert.Contains(t, defaultChains, "reviewer/quick\t#1\tagy\tantigravity-subscription/gemini-4-neon-high\t")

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

// Scenario (issues #2627, #2644): `roles metrics` prints an entry's failures with their share of the Dispatches that
// ran to an outcome (succeeded or failed); the rate-limited ones moved on and the canceled ones did not run to one.
// An account refused for good is a failure.
func TestRolesMetricsPrintsTheFailedShare(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)

	at := time.Now().Add(-time.Hour).UnixMilli()
	w.exec(`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		VALUES ('run_m', 'Work', 'open', 'owner', 1000, 1000)`)
	w.exec(`INSERT INTO tasks (id, run_id, position, profile, kind, spec, status, created_at, updated_at)
		VALUES ('tsk_m', 'run_m', 1, 'reviewer', 'narrow', 'Review it', 'running', 1000, 1000)`)
	w.exec(`INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, created_at,
		updated_at) VALUES ('cnv_m', 'tsk_m', 'nod_1', '/wt/m', 'codex', 'codex', 'open', 1000, 1000)`)

	for i, d := range []struct{ status, class, result string }{
		{"succeeded", "", ""}, {"succeeded", "", ""}, {"succeeded", "", ""},
		{"failed", "worker_error", ""},
		{"failed", "rate_limited", `{"summary":"limited","cooling_code":"rate_limit"}`},
		{"failed", "rate_limited", `{"summary":"banned","cooling_code":"auth"}`},
		{"canceled", "", ""},
	} {
		w.exec(`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, result, model,
			chain_entry, settled_at, created_at, updated_at)
			VALUES (?, 'tsk_m', 'cnv_m', 'nod_1', ?, NULLIF(?, ''), NULLIF(?, ''), 'codex-subscription/gpt-6.2-sol', 1,
				?, ?, ?)`, fmt.Sprintf("dsp_m%d", i), d.status, d.class, d.result, at, at, at)
	}

	out, err := w.cmd(t, "roles", "metrics")
	require.NoError(t, err)
	assert.Equal(t, "reviewer/narrow #1 codex codex-subscription/gpt-6.2-sol: 3 succeeded, 2 failed (40%), "+
		"1 moved on (rate limited), 1 canceled, 0 other, 7 settled; 0 microUSD (0 unpriced)\n", out)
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

// Scenario (issue #2766): a chain of ten entries, longer than the six a role took until then, is applied with
// `roles routing-apply` and listed whole by `roles routing --chains`.
func TestRolesRoutingAppliesAndListsATenEntryChain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Owner)
	models := make([]string, 0, 10)
	for i := range 10 {
		models = append(models, fmt.Sprintf("chain-model-%02d", i+1))
	}
	_, err := w.svc.Profiles().AddProviderModels(t.Context(), "opencode-go", models)
	require.NoError(t, err)

	var long strings.Builder
	long.WriteString("implementer:\n  broad:\n")
	for _, model := range models {
		fmt.Fprintf(&long, "    - {runtime: omp, provider: opencode-go, model: %s}\n", model)
	}
	long.WriteString(`  narrow: &chain
    - {runtime: codex, provider: codex-subscription, model: gpt-6.1-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
  quick: *chain
architect: {broad: *chain, narrow: *chain, quick: *chain}
explorer: {broad: *chain, narrow: *chain, quick: *chain}
reviewer: {broad: *chain, narrow: *chain, quick: *chain}
`)
	_, err = w.cmdIn(t, long.String(), "roles", "routing-apply", "-")
	require.NoError(t, err)

	chains, err := w.cmd(t, "roles", "routing", "--chains")
	require.NoError(t, err)
	for i, model := range models {
		assert.Contains(t, chains, fmt.Sprintf("implementer/broad\t#%d\tomp\topencode-go/%s\t", i+1, model))
	}
}
