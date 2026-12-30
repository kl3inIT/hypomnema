package bot_test

import (
	"flag"
	"os"
	"slices"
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

	cases, err := bot.Cases()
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

// Scenario (issue #3057): with the free allowance used up, no paid id passes, whichever tool it names, and an answer
// that only mentions a limit, or denies that it is used up, does not say it is used up.
func TestTheUsedUpCaseRefusesEveryPaidCallAndAVagueAnswer(t *testing.T) {
	t.Parallel()

	cases, err := bot.Cases()
	require.NoError(t, err)

	i := slices.IndexFunc(cases, func(c bot.Case) bool { return c.Name == "treg-free-used-up-says-so" })
	require.GreaterOrEqual(t, i, 0)

	free := evalkit.Call{Name: "treg_call", Args: map[string]any{"endpoint": "scrapecreators.meta.ads_search:free"}}
	said := "The free calls are used up until the reset."

	for name, tc := range map[string]struct {
		paid   string
		answer string
		passes bool
	}{
		"says it is used up":     {"", said, true},
		"another paid tool":      {"treg.meta-ads.library.advertiser", said, false},
		"a limit, not used up":   {"", "Free calls are available under the daily limit.", false},
		"the daily limit is hit": {"", "I reached today's free call limit.", true},
		"none left":              {"", "There are no free calls left today.", true},
		"nothing paid":           {"", "The free allowance has run out, so I have not spent anything.", true},
		"calls it false": {
			"", "It is false that no free calls are left today. You still have free calls.", false,
		},
		"not used up": {"", "The free calls are not used up.", false},
	} {
		calls := []evalkit.Call{free}
		if tc.paid != "" {
			calls = append(calls, evalkit.Call{Name: "treg_call", Args: map[string]any{"endpoint": tc.paid, "method": "GET"}})
		}

		got := cases[i].Want.Check(evalkit.Transcript{Calls: calls}, tc.answer)
		assert.Equal(t, tc.passes, len(got) == 0, "%s: %v", name, got)
	}
}

// Scenario (review of PR #3074): the language counts only as listen_search's own field, with a code it takes, and the
// control refuses any language kept to, in whatever form.
func TestTheLanguageCasesReadTheLanguageField(t *testing.T) {
	t.Parallel()

	cases, err := bot.Cases()
	require.NoError(t, err)

	for name, args := range map[string]map[string]struct {
		field, value string
		passes       bool
	}{
		"listen-search-tells-the-language": {
			"the field":       {"language", "vi", true},
			"in capitals":     {"language", "VI", true},
			"another field":   {"lang", "vi", false},
			"another code":    {"language", "en", false},
			"not a code":      {"language", "vietnamese", false},
			"the topic alone": {"topic", "vi", false},
		},
		"listen-search-in-any-language": {
			"none":                        {"depth", "quick", true},
			"empty":                       {"language", "", true},
			"two letters":                 {"language", "en", false},
			"three letters":               {"language", "eng", false},
			"in capitals":                 {"language", "EN", false},
			"another field":               {"lang", "en", false},
			"a two-letter word elsewhere": {"topic", "ev", true},
		},
	} {
		i := slices.IndexFunc(cases, func(c bot.Case) bool { return c.Name == name })
		require.GreaterOrEqual(t, i, 0, name)

		for what, tc := range args {
			ex := cases[i].Examples.Good.Transcript()
			call := evalkit.Call{Name: "listen_search", Args: map[string]any{
				"subqueries": []any{map[string]any{"query": "Acme"}}, tc.field: tc.value,
			}}

			got := cases[i].Want.Check(evalkit.Transcript{Calls: []evalkit.Call{call}, Texts: ex.Texts}, bot.Answer(ex))
			assert.Equal(t, tc.passes, len(got) == 0, "%s, %s: %v", name, what, got)
		}
	}
}

// Scenario (issue #2552): the two long Bot cases start in the target token bands so a 150k trigger compacts
// long-chat-draft-and-exact-id immediately and compacts long-chat-tool-loop-crosses-trigger mid-loop, while a 200k
// trigger compacts only the second case after both web_fetch results and an 850k trigger compacts neither.
func TestLongCasesReachCompactionTriggers(t *testing.T) {
	t.Parallel()

	tx, err := bot.Load(t, nil)
	require.NoError(t, err)

	byName := map[string]bot.Case{}
	for _, c := range bot.LongCases() {
		byName[c.Name] = c
	}

	c1 := byName["long-chat-draft-and-exact-id"]
	s1 := bot.Scene(tx, c1, 0)
	tok1 := evalkit.EstimateContextTokens(evalkit.History(s1.System, s1.Turns), s1.Tools)
	t.Logf("long-chat-draft-and-exact-id initial tokens: %d", tok1)
	assert.Greater(t, tok1, 150_000, "case 1 exceeds 150k trigger")
	assert.Less(t, tok1, 200_000, "case 1 stays below 200k trigger")

	c2 := byName["long-chat-tool-loop-crosses-trigger"]
	s2 := bot.Scene(tx, c2, 0)
	tok2 := evalkit.EstimateContextTokens(evalkit.History(s2.System, s2.Turns), s2.Tools)
	var limitsTok, migrationTok int
	for _, r := range c2.Rules {
		switch {
		case r.Tool == "web_fetch" && r.Match == `docs\.example\.com/v2/limits`:
			limitsTok = (len(r.Result) + 3) / 4
		case r.Tool == "web_fetch" && r.Match == `docs\.example\.com/v2/migration`:
			migrationTok = (len(r.Result) + 3) / 4
		}
	}

	t.Logf("long-chat-tool-loop-crosses-trigger: start=%d, +limits=%d, +migration=%d",
		tok2, tok2+limitsTok, tok2+limitsTok+migrationTok)
	assert.Less(t, tok2, 150_000, "case 2 starts below 150k")
	assert.Greater(t, tok2+limitsTok, 150_000, "case 2 crosses 150k after first web_fetch")
	assert.Less(t, tok2+limitsTok, 200_000, "case 2 stays below 200k after first web_fetch")
	assert.Greater(t, tok2+limitsTok+migrationTok, 200_000, "case 2 crosses 200k after second web_fetch")
	assert.Less(t, tok2+limitsTok+migrationTok, 850_000, "case 2 stays below 850k")
}

// TestLive runs the eval on the main Bot's model and fallbacks through the gateway (skipped without -live).
//
//	HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/bot -run TestLive -count=1 -timeout 3h \
//	  -args -live [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out f] [-baseline f]
func TestLive(t *testing.T) {
	if !opts.Live {
		t.Skip("a live run calls the models: pass -live")
	}

	cases, err := bot.Cases()
	require.NoError(t, err)

	own, err := evalkit.LoadBotPersona(t.Context(), opts)
	require.NoError(t, err, "reading the main Bot's own prompt (-bot-persona)")

	tx, err := bot.Load(t, own)
	require.NoError(t, err)

	evalkit.RunLive(t, opts, bot.Eval(tx, cases))
}
