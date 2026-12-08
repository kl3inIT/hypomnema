package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
)

// Scenario (issue #2405): the owner sets a self-hosted model's price to 0 from the terminal, keeping the window its
// YAML sets, then a price of its own, and clears it: the price book decides again. The owner marks a provider free
// and priced again. A price without its output, or a negative one, is a usage error.
func TestTheOwnerSetsPricesFromTheTerminal(t *testing.T) {
	t.Parallel()

	g := newGatewayModels(t, false)
	w := newWorldWith(t, nil, func(srv *clientapi.Server) { srv.WithGatewayModels(g) })
	w.login(t, bearertoken.Owner)
	ctx := t.Context()

	_, err := g.ApplyModel(ctx, "name: sonnet\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n"+
		"context_window: 300000\n")
	require.NoError(t, err)

	out, err := w.cmd(t, "models", "price", "sonnet", "--input", "0", "--output", "0")
	require.NoError(t, err)
	assert.Equal(t, "sonnet: $0 in, $0 out per million tokens (set)\n", out)

	out, err = w.cmd(t, "models", "price", "sonnet", "--input", "0.5", "--output", "2", "--cache-read", "0.05")
	require.NoError(t, err)
	assert.Equal(t, "sonnet: $0.5 in, $2 out per million tokens (set)\n", out)

	m, err := g.GetModel(ctx, "sonnet")
	require.NoError(t, err)
	require.NotNil(t, m.Attributes.Price)
	assert.InDelta(t, 0.05, *m.Attributes.Price.CacheRead, 1e-9)
	assert.Nil(t, m.Attributes.Price.CacheWrite)
	require.NotNil(t, m.Attributes.ContextWindow, "the window the YAML set is kept")
	assert.Equal(t, int64(300000), *m.Attributes.ContextWindow)

	out, err = w.cmd(t, "models", "price", "sonnet", "--clear")
	require.NoError(t, err)
	assert.Contains(t, out, "(models_dev)")

	_, err = w.cmd(t, "models", "price", "sonnet", "--input", "1")
	require.ErrorIs(t, err, ErrUsage)
	_, err = w.cmd(t, "models", "price", "sonnet", "--input", "-1", "--output", "1")
	require.ErrorIs(t, err, ErrUsage)

	out, err = w.cmd(t, "providers", "free", "claude-subscription", "on")
	require.NoError(t, err)
	assert.Equal(t, "provider claude-subscription is free: its models cost 0 unless a model sets its own price\n", out)

	out, err = w.cmd(t, "providers", "free", "claude-subscription", "off")
	require.NoError(t, err)
	assert.Equal(t, "provider claude-subscription is priced\n", out)

	_, err = w.cmd(t, "providers", "free", "claude-subscription", "maybe")
	require.ErrorIs(t, err, ErrUsage)
}
