// Package evals_test checks Social listening's cases of the Bot eval (evals/bot), which reads them from bot.json.
package evals_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/bot"
	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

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
