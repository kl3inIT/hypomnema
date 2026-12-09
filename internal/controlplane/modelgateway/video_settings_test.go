package modelgateway_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: issue #2474, rows 1 and 8: the owner switches the video provider, orders it and sets its model to an
// Ark endpoint id, which each request reads; a request ends in one usage row, video/<model>, with the completion
// tokens Ark billed and no price, its failure keeping its error.
func TestTheVideoSettingsAndLedger(t *testing.T) {
	t.Parallel()

	g, _ := webGateway(t, exaFound)
	ctx := t.Context()

	set, err := g.svc.VideoSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, "doubao-seedance-2-5-260628", set.Model("seedance"), "the default")
	assert.Equal(t, []string{"seedance"}, set.Ordered())

	require.NoError(t, g.svc.SetVideoModel(ctx, "seedance", " ep-20261026142005-2gr72 "))
	require.NoError(t, g.svc.SetVideoProvider(ctx, "seedance", false))
	require.NoError(t, g.svc.SetVideoOrder(ctx, []string{"seedance"}))

	set, err = g.svc.VideoSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, videogen.Settings{
		Off: []string{"seedance"}, Order: []string{"seedance"},
		Models: map[string]string{"seedance": "ep-20261026142005-2gr72"},
	}, set)

	require.ErrorIs(t, g.svc.SetVideoModel(ctx, "seedance", "ep 1"), modelgateway.ErrInvalid)
	require.ErrorIs(t, g.svc.SetVideoModel(ctx, "runway", "x"), modelgateway.ErrNotFound)
	require.ErrorIs(t, g.svc.SetVideoOrder(ctx, []string{}), modelgateway.ErrInvalid)
	require.ErrorIs(t, g.svc.SetVideoProvider(ctx, "runway", true), modelgateway.ErrNotFound)

	require.NoError(t, g.svc.SetVideoModel(ctx, "seedance", ""))
	require.NoError(t, g.svc.SetVideoProvider(ctx, "seedance", true))

	set, err = g.svc.VideoSettings(ctx)
	require.NoError(t, err)
	assert.Empty(t, set.Off)
	assert.Equal(t, "doubao-seedance-2-5-260628", set.Model("seedance"))

	k, err := g.svc.Authenticate(ctx, g.key)
	require.NoError(t, err)

	require.NoError(t, g.svc.RecordVideoCall(ctx, videogen.Usage{
		KeyID: k.ID, Provider: "seedance", Model: "doubao-seedance-2-5-260628", CompletionTokens: 108900,
	}))
	require.NoError(t, g.svc.RecordVideoCall(ctx, videogen.Usage{
		KeyID: k.ID, Provider: "seedance", Model: "ep-20261026142005-2gr72", Error: "HTTP 403 AccessDenied",
	}))

	rows, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{}, 50, 0)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	byModel := map[string]modelgateway.Usage{}
	for _, r := range rows {
		byModel[r.Model] = r
	}

	made := byModel["video/doubao-seedance-2-5-260628"]
	assert.Equal(t, "seedance", made.Provider)
	assert.Equal(t, int64(108900), made.Tokens.Completion)
	assert.Equal(t, modelgateway.OutcomeOK, made.Outcome)
	assert.Nil(t, made.CostMicros, "unpriced")

	refused := byModel["video/ep-20261026142005-2gr72"]
	assert.Equal(t, modelgateway.OutcomeUpstreamError, refused.Outcome)
	assert.Equal(t, "HTTP 403 AccessDenied", refused.Error)

	// Review of PR #2478 (P2): a video takes minutes, so its rows stay out of the text models' speed, from the
	// requests (24h) and from the daily ledger (90d), as image rows do; they still count as usage.
	for _, period := range []string{"24h", "90d"} {
		report, err := g.svc.Usage(ctx, period, 0)
		require.NoError(t, err)
		assert.Empty(t, report.ByProvider, period)
		assert.Empty(t, report.SpeedByAccount, period)
		assert.Equal(t, int64(2), report.Totals.Requests, period)
	}
}
