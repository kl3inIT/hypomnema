package botasks

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func TestAFailedLineOfALimitedModelSaysWhenToAskAgain(t *testing.T) {
	t.Parallel()

	const limited = "the model is limited until 2026-12-09 10:00 UTC; ask again after it."

	for name, tc := range map[string]struct {
		text string
		want string
	}{
		"429 with the gateway's JSON": {
			`Model call failed: 429 {"error":{"message":"all accounts rest","type":"rate_limit_error",` +
				`"code":"account_unavailable","resets_at":1796810400}}`, limited,
		},
		"429 with spaced JSON": {`Model call failed: 429 {"error": {"resets_at": 1796810400}}`, limited},
		"429 without JSON":     {"Model call failed: 429 Too Many Requests", "Model call failed: 429 Too Many Requests"},
		"429 with JSON and no resets_at": {
			`Model call failed: 429 {"error":{"type":"rate_limit_error"}}`,
			`Model call failed: 429 {"error":{"type":"rate_limit_error"}}`,
		},
		"resets_at without a 429": {
			`Model call failed: 503 {"error":{"resets_at":1796810400}}`,
			`Model call failed: 503 {"error":{"resets_at":1796810400}}`,
		},
		"a number holding 429": {
			`Model call failed: 14290 {"resets_at":1796810400}`, `Model call failed: 14290 {"resets_at":1796810400}`,
		},
		"non-429 failure": {"Model call failed: overloaded", "Model call failed: overloaded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state, text := outcome([]orchestration.BotAskLine{{Kind: orchestration.ChatFailed, Text: tc.text}})

			assert.Equal(t, orchestration.AskFailed, state)
			assert.Equal(t, tc.want, text)
		})
	}
}
