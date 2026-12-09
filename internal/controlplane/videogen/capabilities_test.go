package videogen_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: issue #2505, row 1: a seed asked is sent to Ark, kept with what was asked beside the seed Ark answers,
// and a request without one sends none, so Ark picks it.
func TestASeedIsSentAndKept(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	seed := int64(42)

	j, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat surfing", Duration: 5, Resolution: "720p", Seed: &seed, By: "owner",
	})
	require.NoError(t, err)

	assert.InDelta(t, 42, w.ark.creates[0].Body["seed"], 0)
	require.NotNil(t, j.Params.Seed)
	assert.Equal(t, int64(42), *w.job(t, j.ID).Params.Seed)

	w.generate(t)
	assert.NotContains(t, w.ark.creates[1].Body, "seed")

	for _, bad := range []int64{-1, videogen.MaxSeed + 1} {
		_, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "x", Seed: &bad, By: "owner"})
		require.ErrorIs(t, err, videogen.ErrInvalid)
	}

	assert.Len(t, w.ark.creates, 2)
}

// Scenario: issue #2505, row 2: a request that asks a model for what it does not take is refused with the reason
// before Ark is asked, never sent with the input dropped (new-api #8446); a model the table does not know, an
// endpoint id, takes every input the API takes.
func TestAModelRefusesWhatItDoesNotTake(t *testing.T) {
	yes := true

	for _, tc := range []struct {
		model string
		req   videogen.Request
		why   string
	}{
		{"doubao-seedance-2-0-fast-260128", videogen.Request{Resolution: "1080p"}, "makes 480p, 720p, not 1080p"},
		{"doubao-seedance-2-5-260628", videogen.Request{Duration: 3}, "makes 4 to 12 seconds, not 3"},
		{"doubao-seedance-1-0-pro-250528", videogen.Request{Audio: &yes}, "makes no sound"},
		// Ark's Seedance 2.5 keeps a first or last frame's ratio and takes only adaptive with one (docs/seedance-2-5,
		// 2.5_compatibility).
		{"doubao-seedance-2-5-260628", videogen.Request{Ratio: "16:9", Images: []videogen.Image{
			{Role: videogen.RoleFirstFrame, MIME: "image/png", Data: []byte("png")},
		}}, "keeps the first frame's ratio: ask adaptive, not 16:9"},
		{"doubao-seedance-2-5-260628", videogen.Request{Ratio: "1:1", Images: []videogen.Image{
			{Role: videogen.RoleLastFrame, MIME: "image/png", Data: []byte("png")},
		}}, "keeps the first frame's ratio: ask adaptive, not 1:1"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			w := newWorld(t, oneKey(), videogen.Settings{Models: map[string]string{"seedance": tc.model}})
			tc.req.Prompt, tc.req.By = "a cat surfing", "owner"

			_, err := w.svc.Generate(t.Context(), tc.req)
			require.ErrorIs(t, err, videogen.ErrInvalid)
			assert.Contains(t, err.Error(), tc.why)
			assert.Empty(t, w.ark.creates, "Ark is not asked")
		})
	}

	// The same model takes a first frame at adaptive, or with the ratio left to Ark, and any ratio without a frame.
	for _, req := range []videogen.Request{
		{Ratio: "adaptive", Images: []videogen.Image{{Role: videogen.RoleFirstFrame, MIME: "image/png", Data: []byte("a")}}},
		{Images: []videogen.Image{{Role: videogen.RoleFirstFrame, MIME: "image/png", Data: []byte("b")}}},
		{Ratio: "16:9", Images: []videogen.Image{{Role: videogen.RoleReference, MIME: "image/png", Data: []byte("c")}}},
		{Ratio: "21:9"},
	} {
		w := newWorld(t, oneKey(), videogen.Settings{})
		req.Prompt, req.By = "a cat surfing", "owner"
		_, err := w.svc.Generate(t.Context(), req)
		require.NoError(t, err, req.Ratio)
	}

	w := newWorld(t, oneKey(), videogen.Settings{Models: map[string]string{"seedance": "ep-20261026142005-2gr72"}})
	_, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat surfing", Duration: 2, Resolution: "1080p", Audio: &yes, By: "owner",
	})
	require.NoError(t, err)

	c := videogen.CapabilitiesOf("ep-20261026142005-2gr72")
	assert.False(t, c.Known)
	assert.Equal(t, "ep-20261026142005-2gr72", c.Name)
	_, priced := c.Cost("720p", 1000)
	assert.False(t, priced, "an endpoint has no price")
}

// Scenario: issue #2505, row 3: the tokens of a second are Ark's width × height × 24 / 1024, and a known model's price
// makes them dollars: 5 s of Seedance 2.5 at 720p are 108,000 tokens, $1.08 at LiteLLM's $0.216 a second.
func TestTheEstimateIsArksFormulaAtTheModelsPrice(t *testing.T) {
	assert.InDelta(t, 21600, videogen.TokensPerSecond("720p"), 0)
	assert.InDelta(t, 9607.5, videogen.TokensPerSecond("480p"), 0)
	assert.InDelta(t, 48600, videogen.TokensPerSecond("1080p"), 0)

	c := videogen.CapabilitiesOf("doubao-seedance-2-5-260628")
	assert.Equal(t, "Seedance 2.5", c.Name)

	cost, ok := c.Cost("720p", int64(5*videogen.TokensPerSecond("720p")))
	require.True(t, ok)
	assert.InDelta(t, 1.08, cost, 1e-9)

	cost, ok = c.Cost("1080p", int64(videogen.TokensPerSecond("1080p")))
	require.True(t, ok)
	assert.InDelta(t, 0.5346, cost, 1e-9, "LiteLLM's 1080p price a second")
}
