package coordinator_test

import (
	"flag"
	"os"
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

	tx, err := coordinator.Load(t, "")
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
			assert.Empty(t, c.Want.Check(good, coordinator.Answer(good)), "the good example passes")
			assert.NotEmpty(t, c.Want.Check(bad, coordinator.Answer(bad)), "the bad example fails")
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

	own, err := evalkit.LoadBotPrompt(t.Context(), opts)
	require.NoError(t, err, "reading the main Bot's own prompt (-bot-prompt)")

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

	tx, err := coordinator.Load(t, "")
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
