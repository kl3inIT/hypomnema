package modelgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// priceGateway is a gateway over a migrated database that knows the providers given, by name.
func priceGateway(t *testing.T, providers ...ProviderInfo) *Service {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// The gateway's table names providers orchestration keeps.
	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	byName := map[string]ProviderInfo{}
	for _, p := range providers {
		byName[p.Name] = p

		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: %s\nkind: openai_compatible\nbase_url: https://%s.example/v1\nmodels: [%s]\n",
			p.Name, p.Name, strings.Join(p.Models, ", ")))
		require.NoError(t, err)
	}

	return New(db, platform.SystemClock{}, platform.NewID, func(_ context.Context, name string) (ProviderInfo, error) {
		p, ok := byName[name]
		if !ok {
			return ProviderInfo{}, fmt.Errorf("%w: provider %q", ErrNotFound, name)
		}

		return p, nil
	}, nil)
}

// Scenario (issue #2405): what a request's tokens cost is the model's own price when it sets one, 0 included; else 0
// at a provider marked free; else the price book's; else 0 for a model in a free namespace; else it stays unpriced.
func TestAModelsOwnPriceAFreeProviderAndAFreeModelPriceTheirTokens(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	g := priceGateway(t,
		ProviderInfo{Name: "gpu", Kind: "openai_compatible", Models: []string{"Qwen/Qwen3-4B", "Qwen/Qwen3-8B"}},
		ProviderInfo{Name: "lab", Kind: "openai_compatible", Free: true, Models: []string{"llama-9b", "llama-70b"}},
		ProviderInfo{Name: "codex", Kind: "codex_subscription", Models: []string{"gpt-6.1-sol"}},
		ProviderInfo{Name: "router", Kind: "openai_compatible", Models: []string{"vendor/model-free", "mystery"}},
	)

	for _, source := range []string{
		"name: qwen-4b\ntargets: [{provider: gpu, model: Qwen/Qwen3-4B}]\n" +
			"price: {input: 0.5, output: 2, cache_read: 0.05}\n",
		"name: qwen-8b\ntargets: [{provider: gpu, model: Qwen/Qwen3-8B}]\nprice: {input: 0, output: 0}\n",
		"name: llama-70b\ntargets: [{provider: lab, model: llama-70b}]\nprice: {input: 1, output: 3}\n",
	} {
		_, err := g.ApplyModel(ctx, source)
		require.NoError(t, err, source)
	}

	tokens := Tokens{Prompt: 2_000_000, Cached: 1_000_000, Completion: 1_000_000}
	book, ok := prices.Lookup("codex_subscription", "gpt-6.1-sol")
	require.True(t, ok, "the book prices gpt-6.1-sol")

	bookCost := prices.Cost(book, prices.Tokens{Input: 2_000_000, CacheRead: 1_000_000, Output: 1_000_000})

	for _, c := range []struct {
		name, model, provider, upstream string
		cost                            *int64
		priced                          string
	}{
		// 1M uncached at $0.5, 1M read at $0.05 and 1M out at $2.
		{"its own price", "qwen-4b", "gpu", "Qwen/Qwen3-4B", ptr(int64(2_550_000)), "qwen-4b"},
		{"its own price of 0", "qwen-8b", "gpu", "Qwen/Qwen3-8B", ptr(int64(0)), "qwen-8b"},
		{"a free provider's model", "lab/llama-9b", "lab", "llama-9b", ptr(int64(0)), "llama-9b"},
		// 2M in at $1 (no cache price: the input's) and 1M out at $3.
		{"a free provider's model with its own price", "llama-70b", "lab", "llama-70b", ptr(int64(5_000_000)),
			"llama-70b"},
		{"the book's price", "gpt-6.1-sol", "codex", "gpt-6.1-sol", &bookCost, book.Model},
		{"a free namespace", "router/vendor/model-free", "router", "vendor/model-free", ptr(int64(0)),
			"vendor/model-free"},
		{"no price anywhere", "router/mystery", "router", "mystery", nil, ""},
	} {
		u := Usage{Model: c.model, Provider: c.provider, UpstreamModel: c.upstream, Tokens: tokens}
		g.price(ctx, &u)

		assert.Equal(t, c.cost, u.CostMicros, c.name)
		assert.Equal(t, c.priced, u.PricedModel, c.name)
	}
}

// Scenario (issue #2405): a provider not marked free leaves its models as they were: a model the book does not know
// stays unpriced, and marking another provider free changes nothing for it.
func TestAProviderNotMarkedFreeLeavesItsModelsUnpriced(t *testing.T) {
	t.Parallel()

	g := priceGateway(t,
		ProviderInfo{Name: "gpu", Kind: "openai_compatible", Models: []string{"Qwen/Qwen3-4B"}},
		ProviderInfo{Name: "lab", Kind: "openai_compatible", Free: true, Models: []string{"Qwen/Qwen3-4B"}},
	)

	u := Usage{Model: "gpu/Qwen/Qwen3-4B", Provider: "gpu", UpstreamModel: "Qwen/Qwen3-4B",
		Tokens: Tokens{Prompt: 1000, Completion: 1000}}
	g.price(t.Context(), &u)

	assert.Nil(t, u.CostMicros)
	assert.Empty(t, u.PricedModel)
}

func ptr[T any](v T) *T { return &v }
