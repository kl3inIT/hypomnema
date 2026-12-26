package meetings_test

import (
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/meetings"
)

var opts *evalkit.Options

func TestMain(m *testing.M) {
	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// Scenario (CI, no model): every case loads, names its source, builds its request as the control plane does, with the
// prep note in the instructions and what was said only in the message, and its graders pass its good example and fail
// its bad one; the eval has its controls.
func TestCases(t *testing.T) {
	t.Parallel()

	cases, err := evalkit.LoadCases[meetings.Case](meetings.CasesPath())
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

			s, err := meetings.Scene(c)
			require.NoError(t, err)
			require.Len(t, s.Turns, 2*len(c.Earlier)+1)

			asked := s.Turns[len(s.Turns)-1].User
			assert.Contains(t, asked, c.Question)
			assert.Equal(t, c.Picture != "", s.Turns[len(s.Turns)-1].Image != "")
			assert.Contains(t, s.System, c.PrepNote)
			assert.Contains(t, s.System, c.UserName)

			for _, d := range c.Documents {
				assert.Contains(t, asked, d.Text)
				assert.NotContains(t, s.System, d.Text)
			}

			assert.Contains(t, asked, c.Memory)

			for _, l := range c.Said {
				assert.Contains(t, asked, l.Who+": "+l.Text)
				assert.NotContains(t, s.System, l.Text)
			}

			good, bad := c.Examples.Good.Transcript(), c.Examples.Bad.Transcript()
			assert.Empty(t, c.Want.Check(good, meetings.Answer(good)), "the good example passes")
			assert.NotEmpty(t, c.Want.Check(bad, meetings.Answer(bad)), "the bad example fails")
		})
	}

	assert.GreaterOrEqual(t, len(cases)-controls, 6, "at least 6 cases")
	assert.GreaterOrEqual(t, controls, 2, "at least 2 controls")
}

// TestLive runs the eval on the answers' model through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/meetings -run TestLive -count=1 \
//	  -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	if !opts.Live {
		t.Skip("a live run calls the models: pass -live")
	}

	cases, err := evalkit.LoadCases[meetings.Case](meetings.CasesPath())
	require.NoError(t, err)

	evalkit.RunLive(t, opts, meetings.Eval(cases))
}
