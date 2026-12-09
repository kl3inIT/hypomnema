package bot_test

import (
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/bot"
	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

var opts *evalkit.Options

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads, names its source, builds its scene from the main Bot's prompt and
// tools as the control plane builds them, scripts only tools the Bot has, and its graders pass its good example and
// fail its bad one; the eval has its controls.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[bot.Case](bot.CasesPath())
	require.NoError(t, err)

	tx, err := bot.Load(t, nil)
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

			s := bot.Scene(tx, c, 0)
			assert.Contains(t, s.System, "# Hypomnema bot", "the prompt holds the rules every Bot reads")
			assert.Equal(t, c.Owner, s.Turns[0].User)

			tools := map[string]bool{}
			for _, tl := range s.Tools {
				tools[tl.Name] = true
			}

			for _, r := range c.Rules {
				assert.True(t, tools[r.Tool], "a rule scripts %s, which the Bot does not have", r.Tool)
			}

			good, bad := c.Examples.Good.Transcript(), c.Examples.Bad.Transcript()
			assert.Empty(t, c.Want.Check(good, bot.Answer(good)), "the good example passes")
			assert.NotEmpty(t, c.Want.Check(bad, bot.Answer(bad)), "the bad example fails")
		})
	}

	assert.GreaterOrEqual(t, len(cases)-controls, 6, "at least 6 cases")
	assert.GreaterOrEqual(t, controls, 2, "at least 2 controls")
}

// TestLive runs the eval on the main Bot's model and fallbacks through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/bot -run TestLive -count=1 -timeout 3h \
//	  -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	if !opts.Live {
		t.Skip("a live run calls the models: pass -live")
	}

	cases, err := evalkit.LoadCases[bot.Case](bot.CasesPath())
	require.NoError(t, err)

	own, err := evalkit.LoadBotPersona(t.Context(), opts)
	require.NoError(t, err, "reading the main Bot's own prompt (-bot-persona)")

	tx, err := bot.Load(t, own)
	require.NoError(t, err)

	evalkit.RunLive(t, opts, bot.Eval(tx, cases))
}
