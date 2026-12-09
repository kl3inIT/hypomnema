package botasks

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The failed lines are what pi writes after "Model call failed: " for the gateway's 429
// (modelgateway/cooling.go accountCoolingResponse), by wire: chat completions, responses, Anthropic messages.
func TestAFailedLineOfALimitedModelSaysWhenToAskAgain(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	reset := func(at time.Time) string { return `"resets_at":` + itoa(at.Unix()) }
	const limited = "the model is limited until 2026-12-09 10:01 UTC; ask again after it."
	// 10:00:37 UTC: shown rounded up, so asking at the shown time is never refused.
	at := time.Date(2026, 12, 9, 10, 0, 37, 0, time.UTC)

	chat := `Model call failed: 429: {"message":"all accounts rest","type":"rate_limit_error",` +
		`"code":"account_unavailable",` + reset(at) + `,"cooling_code":"usage"}`
	responses := `Model call failed: hypomnema API error (429): {"message":"x","type":"usage_limit_reached",` +
		reset(at) + `}`
	anthropic := `Model call failed: 429 {"type":"error","error":{"message":"x","type":"rate_limit_error",` +
		reset(at) + `}}`
	raw := func(s string) [2]string { return [2]string{s, s} }

	for name, tc := range map[string][2]string{
		"chat completions":             {chat, limited},
		"responses":                    {responses, limited},
		"anthropic messages":           {anthropic, limited},
		"on the minute":                {`Model call failed: 429: {` + reset(at.Truncate(time.Minute)) + `}`, "the model is limited until 2026-12-09 10:00 UTC; ask again after it."},
		"429 with no body":             raw("Model call failed: 429 Too Many Requests"),
		"429 with a body and no reset": raw(`Model call failed: 429: {"message":"x"}`),
		"a reset in the past":          raw(`Model call failed: 429: {` + reset(now.Add(-time.Hour)) + `}`),
		"a reset of year 3170843":      raw(`Model call failed: 429: {"resets_at":99999999999999}`),
		"a monthly limit 13 days ahead": {
			`Model call failed: 429: {` + reset(now.Add(13*24*time.Hour)) + `}`,
			"the model is limited until 2026-12-22 09:00 UTC; ask again after it.",
		},
		"a reset a year ahead":         raw(`Model call failed: 429: {` + reset(now.Add(366*24*time.Hour)) + `}`),
		"a 500 whose message says 429": raw(`Model call failed: 500: {"message":"429 seen",` + reset(at) + `}`),
		"a status that only holds 429": raw(`Model call failed: 14290 {` + reset(at) + `}`),
		"another failure":              raw("Model call failed: overloaded"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state, text := outcome([]orchestration.BotAskLine{{Kind: orchestration.ChatFailed, Text: tc[0]}}, now)

			assert.Equal(t, orchestration.AskFailed, state)
			assert.Equal(t, tc[1], text)
		})
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
