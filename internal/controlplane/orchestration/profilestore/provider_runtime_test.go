package profilestore_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func TestProviderRuntimeMapping(t *testing.T) {
	t.Parallel()

	subscriptions := map[string]string{
		profilestore.ProviderClaudeSubscription:      "claude",
		profilestore.ProviderCodexSubscription:       "codex",
		profilestore.ProviderAntigravitySubscription: "antigravity",
		profilestore.ProviderOpenCodeGo:              "opencode_go",
		profilestore.ProviderQoder:                   "qoder",
	}

	for kind, wantRuntime := range subscriptions {
		rt, ok := profilestore.AccountRuntime(kind)
		assert.True(t, ok, kind)
		assert.Equal(t, wantRuntime, rt, kind)

		rt, ok = profilestore.SubscriptionRuntime(kind)
		assert.True(t, ok, kind)
		assert.Equal(t, wantRuntime, rt, kind)

		gotKind, ok := profilestore.KindForAccountRuntime(wantRuntime)
		assert.True(t, ok, wantRuntime)
		assert.Equal(t, kind, gotKind, wantRuntime)
	}

	// OpenRouter has accounts (API keys) and its vendor lists the chat models it serves (issue #2679).
	rt, ok := profilestore.AccountRuntime(profilestore.ProviderOpenRouter)
	assert.True(t, ok)
	assert.Equal(t, "openrouter", rt)

	gotKind, ok := profilestore.KindForAccountRuntime("openrouter")
	assert.True(t, ok)
	assert.Equal(t, profilestore.ProviderOpenRouter, gotKind)

	rt, ok = profilestore.SubscriptionRuntime(profilestore.ProviderOpenRouter)
	assert.True(t, ok)
	assert.Equal(t, "openrouter", rt)

	// OpenCode Free has no accounts.
	rt, ok = profilestore.AccountRuntime(profilestore.ProviderOpenCodeFree)
	assert.False(t, ok)
	assert.Empty(t, rt)

	rt, ok = profilestore.SubscriptionRuntime(profilestore.ProviderOpenCodeFree)
	assert.False(t, ok)
	assert.Empty(t, rt)

	gotKind, ok = profilestore.KindForAccountRuntime("opencode_free")
	assert.False(t, ok)
	assert.Empty(t, gotKind)
}
