package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario: the owner reads Hypomnema's tools by family and turns a Bot's
// browser off by its family (issue #536, step 7). A change that leaves the
// switches out keeps them; a name no tool has is refused.
func TestTheOwnerSwitchesABotsTools(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	listed, err := owner.ListToolsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode())

	patterns := map[string]string{}
	for _, f := range listed.JSON200.Data {
		patterns[f.Name] = f.Pattern
	}

	require.Equal(t, "agent_browser_*", patterns["browser"])

	persona := "You read pages."
	made, err := owner.CreateBotWithResponse(ctx, openapi.NewBot{
		Name: "reader", Settings: &openapi.BotSettings{Instructions: &persona},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, made.StatusCode())
	assert.Empty(t, made.JSON201.ToolsOff)
	assert.Equal(t, openapi.ToolPresetFull, made.JSON201.Preset)
	detail, err := owner.GetBotWithResponse(ctx, made.JSON201.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, detail.StatusCode())
	require.NotNil(t, detail.JSON200.ToolAccess)
	for _, family := range detail.JSON200.ToolAccess.Families {
		switch family.Name {
		case "whatsapp":
			assert.True(t, family.InPreset)
			assert.Equal(t, openapi.ToolAccessUnavailable, family.State)
			assert.Equal(t, openapi.ToolAccessConnection, family.Source)
			assert.Equal(t, "No WhatsApp Connection", family.Reason)
			for _, item := range family.Tools {
				assert.Equal(t, family.Reason, item.Reason)
				assert.True(t, item.InPreset)
			}
		case "phone":
			assert.False(t, family.InPreset)
		case "web":
			assert.True(t, family.InPreset)
		}
	}

	// Redundant addition and single-tool removal both preserve the preset baseline (issue #2655).
	redundantOn := []string{"web"}
	singleOff := []string{"agent_browser_click"}
	partial, err := owner.PutBotWithResponse(ctx, made.JSON201.Id, openapi.BotSettings{
		Instructions: &persona,
		Tools:        &redundantOn,
		ToolsOff:     &singleOff,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, partial.StatusCode())
	partialDetail, err := owner.GetBotWithResponse(ctx, made.JSON201.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, partialDetail.StatusCode())
	for _, family := range partialDetail.JSON200.ToolAccess.Families {
		if family.Name == "web" {
			assert.True(t, family.InPreset)
			assert.Equal(t, openapi.ToolAccessAvailable, family.State)
		}
		if family.Name == "browser" {
			assert.True(t, family.InPreset)
			assert.Equal(t, openapi.ToolAccessAvailable, family.State)
			var foundClick bool
			for _, item := range family.Tools {
				if item.Name == "agent_browser_click" {
					foundClick = true
					assert.True(t, item.InPreset)
					assert.Equal(t, openapi.ToolAccessOff, item.State)
				}
			}
			assert.True(t, foundClick)
		}
	}

	off := []string{patterns["browser"]}
	set, err := owner.PutBotWithResponse(ctx, made.JSON201.Id, openapi.BotSettings{Instructions: &persona, ToolsOff: &off})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, set.StatusCode())
	assert.Equal(t, off, set.JSON200.ToolsOff)

	kept, err := owner.PutBotWithResponse(ctx, made.JSON201.Id, openapi.BotSettings{Instructions: &persona})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, kept.StatusCode())
	assert.Equal(t, off, kept.JSON200.ToolsOff, "a change that leaves them out keeps them")

	unknown := []string{"not-a-tool"}
	bad, err := owner.PutBotWithResponse(ctx, made.JSON201.Id,
		openapi.BotSettings{Instructions: &persona, Tools: &unknown})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode())
}
