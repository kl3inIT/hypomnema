package prices_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
)

// Scenario (issue #2684): a row of OpenRouter's model list says the model is free by its rules, strongest first, as
// OmniRoute's hasPayloadFreeEvidence reads them (src/shared/utils/payloadFreeEvidence.ts): an explicit flag wins both
// ways, else a ":free" id, else a zero prompt and completion price with no positive price anywhere else in pricing.
func TestACatalogRowSaysItsModelIsFreeByItsRules(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		row  string
		free bool
	}{
		// Rule 1: an explicit flag, at the top or inside pricing, wins both ways.
		{"is_free true over a price", `{"id":"v/m","is_free":true,"pricing":{"prompt":"0.1","completion":"0.2"}}`, true},
		{"isFree true", `{"id":"v/m","isFree":true}`, true},
		{"free true in pricing", `{"id":"v/m","pricing":{"free":true,"prompt":"0.1","completion":"0.1"}}`, true},
		{"is_free false vetoes 0", `{"id":"v/m","is_free":false,"pricing":{"prompt":"0","completion":"0"}}`, false},
		{"free false vetoes a :free id", `{"id":"v/m:free","free":false,"pricing":{"prompt":"0","completion":"0"}}`, false},
		// Rule 2: a ":free" id, whatever its price says.
		{":free id", `{"id":"v/m:free"}`, true},
		{":free id with a price", `{"id":"v/m:free","pricing":{"prompt":"0.1","completion":"0.1"}}`, true},
		// Rule 3: a zero prompt and completion price, no positive price elsewhere.
		{"zero prices", `{"id":"v/m","pricing":{"prompt":"0","completion":"0","request":"0","image":"0"}}`, true},
		{"zero numbers", `{"id":"v/m","pricing":{"prompt":0,"completion":0}}`, true},
		{"a ratio is no price", `{"id":"v/m","pricing":{"prompt":"0","completion":"0","discount":0.5}}`, true},
		{"a per-request price", `{"id":"v/m","pricing":{"prompt":"0","completion":"0","request":"0.002"}}`, false},
		{"a positive price deeper than four levels", `{"id":"v/m","pricing":{"prompt":"0","completion":"0",` +
			`"tiers":[{"web":{"search":{"request":"0.01"}}}]}}`, false},
		{"a zero price deeper than four levels", `{"id":"v/m","pricing":{"prompt":"0","completion":"0",` +
			`"tiers":[{"web":{"search":{"request":"0"}}}]}}`, true},
		{"a paid completion", `{"id":"v/m","pricing":{"prompt":"0","completion":"0.000002"}}`, false},
		{"no completion price", `{"id":"v/m","pricing":{"prompt":"0"}}`, false},
		{"no pricing", `{"id":"v/m"}`, false},
		{"not an object", `[]`, false},
	} {
		assert.Equal(t, c.free, prices.CatalogFree([]byte(c.row)), c.name)
	}
}
