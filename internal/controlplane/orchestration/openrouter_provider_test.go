package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Scenario: OpenRouter is a built-in provider (issues #1216, #2679), seeded by its migration as opencode-go is: the
// owner adds an OpenRouter API key as an account, a secret kept here as an OpenCode Go key is (9Router
// providers/registry/openrouter.js: one connection, its API key). It lists the chat models the owner names, served by
// the gateway as openrouter/<vendor>/<model> on /v1/chat/completions (9router-go provider_registry.go ModelsFetcher;
// OmniRoute open-sse/config/providers/registry/openrouter/index.ts), beside the decision models /v1/systemone asks.
func TestOpenRouterIsAKeyedProviderOfChatModels(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	p, err := s.Profiles().GetProvider(t.Context(), "openrouter")
	require.NoError(t, err, "the migration seeds the provider")
	assert.Equal(t, profilestore.ProviderOpenRouter, p.Kind)
	assert.Empty(t, p.Models, "the seeded provider lists what its key's model list has read")

	_, err = s.Profiles().ApplyProvider(t.Context(), "", "name: openrouter\nkind: openrouter\nmodels: [openai/gpt-6]\n")
	require.NoError(t, err)
	assert.True(t, profilestore.ThroughGateway(profilestore.ProviderOpenRouter))

	_, err = s.Profiles().AddProviderModels(t.Context(), "openrouter", []string{"meta/muse-ember-1.1:free"})
	require.NoError(t, err)
	p, err = s.Profiles().GetProvider(t.Context(), "openrouter")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"openai/gpt-6", "meta/muse-ember-1.1:free"}, p.Models)
	assert.Equal(t, "openrouter/meta/muse-ember-1.1:free",
		profilestore.GatewayModelName(p.Kind, p.Name, "meta/muse-ember-1.1:free"))

	_, err = s.Profiles().ApplyProvider(t.Context(), "", "name: openrouter\nkind: openrouter\n")
	require.NoError(t, err, "the owner may apply it again as it is")

	a, err := s.AddTokenAccount(t.Context(), OpenRouterRuntime, "main", func(string) string { return "vault:x" })
	require.NoError(t, err)
	assert.Equal(t, OpenRouterRuntime, a.Runtime)
	assert.Equal(t, AccountActive, a.Status)
}
