package prices

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// freeFlags are the keys of a catalog row, or of its pricing, that state outright whether the model is free.
var freeFlags = []string{"isFree", "is_free", "free"}

// notPrices are the numbers in a row's pricing that are ratios or limits, not prices.
var notPrices = map[string]bool{
	"discount": true, "multiplier": true, "coefficient": true, "prompt_tokens_threshold": true, "threshold": true,
}

// CatalogFree reports whether a row of a vendor's model list (OpenRouter's GET /api/v1/models, issue #2684) says the
// model costs nothing, by these rules, strongest first, as OmniRoute's hasPayloadFreeEvidence reads them
// (src/shared/utils/payloadFreeEvidence.ts): an explicit isFree, is_free or free flag, at the top or inside pricing,
// wins both ways, so false vetoes a zero price; else an id ending ":free" is free; else the model is free when its
// prompt and completion prices are both 0 and no price anywhere else in pricing is positive (9router-go
// internal/handlers/suggestedmodels.go:61-80 filterOpenRouterFree reads the two prices).
func CatalogFree(row []byte) bool {
	var entry map[string]any
	if json.Unmarshal(row, &entry) != nil || entry == nil {
		return false
	}

	pricing, _ := entry["pricing"].(map[string]any)

	for _, source := range []map[string]any{entry, pricing} {
		for _, key := range freeFlags {
			if flag, ok := source[key].(bool); ok {
				return flag
			}
		}
	}

	if id, _ := entry["id"].(string); strings.HasSuffix(id, ":free") {
		return true
	}

	if pricing == nil || positivePrice(pricing, 0) {
		return false
	}

	prompt, okPrompt := firstPrice(pricing, "prompt", "input")
	completion, okCompletion := firstPrice(pricing, "completion", "output")

	return okPrompt && okCompletion && prompt == 0 && completion == 0
}

// positivePrice says a value of a row's pricing holds a price above 0, read to OmniRoute's depth of four. A value
// deeper than that counts as a price: OmniRoute stops there without saying anything, but a row it has not read is not
// shown free (review of PR #2686).
func positivePrice(value any, depth int) bool {
	if depth > 4 {
		return true
	}

	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if !notPrices[key] && positivePrice(item, depth+1) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if positivePrice(item, depth+1) {
				return true
			}
		}
	default:
		price, ok := priceOf(v)

		return ok && price > 0
	}

	return false
}

// firstPrice is the first of keys that pricing gives a price for.
func firstPrice(pricing map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if price, ok := priceOf(pricing[key]); ok {
			return price, true
		}
	}

	return 0, false
}

// priceOf reads a finite price given as a number or, as OpenRouter gives its prices, a string.
func priceOf(value any) (float64, bool) {
	var price float64

	switch v := value.(type) {
	case float64:
		price = v
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}

		price = parsed
	default:
		return 0, false
	}

	return price, !math.IsNaN(price) && !math.IsInf(price, 0)
}
