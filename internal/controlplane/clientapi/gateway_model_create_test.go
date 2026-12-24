package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #2923): the owner makes a combo, and another client makes one of the same name, which its page did
// not list. The second create is 409 and leaves the first's targets; PUT, which a client that says nothing of creating
// sends, still replaces them.
func TestCreatingAComboWithATakenNameIsAConflict(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	w.srv.WithGatewayModels(gatewayWithRows(t, w.svc, slashedRow{"cx/sol", "codex-subscription", "gpt-6.1-sol"}))
	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	sol := openapi.GatewayModelTarget{Provider: "codex-subscription", UpstreamModel: "gpt-6.1-sol"}
	sonnet := openapi.GatewayModelTarget{Provider: "claude-subscription", UpstreamModel: "claude-sonnet-5-5"}
	create := func(name string, target openapi.GatewayModelTarget) *openapi.CreateGatewayModelResponse {
		t.Helper()
		res, err := owner.CreateGatewayModelWithResponse(ctx,
			openapi.GatewayModelCreate{Name: name, Targets: []openapi.GatewayModelTarget{target}})
		require.NoError(t, err)
		return res
	}

	refused, err := coord.CreateGatewayModelWithResponse(ctx,
		openapi.GatewayModelCreate{Name: "combo", Targets: []openapi.GatewayModelTarget{sol}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	made := create("combo", sol)
	require.Equal(t, http.StatusCreated, made.StatusCode(), string(made.Body))

	for _, name := range []string{"combo", "cx/sol"} {
		taken := create(name, sonnet)
		require.Equal(t, http.StatusConflict, taken.StatusCode(), string(taken.Body))
		assert.Contains(t, string(taken.Body), "exists")
	}
	listed, err := owner.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	for _, m := range listed.JSON200.Data {
		assert.Equal(t, []openapi.GatewayModelTarget{sol}, m.Targets, "%s is unchanged", m.Name)
	}

	slashed := create("cx/new", sol)
	assert.Equal(t, http.StatusBadRequest, slashed.StatusCode(), string(slashed.Body))

	edited, err := owner.PutGatewayModelWithResponse(ctx, "combo",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sonnet}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, edited.StatusCode(), string(edited.Body))
	assert.Equal(t, []openapi.GatewayModelTarget{sonnet}, edited.JSON200.Targets)
}
