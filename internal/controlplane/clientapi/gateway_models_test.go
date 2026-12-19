package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// gatewayOver is a model gateway over a database of its own, with the
// world's providers.
func gatewayOver(t *testing.T, svc *orchestration.Service) *modelgateway.Service {
	t.Helper()

	return gatewayWithRows(t, svc)
}

// slashedRow is a gateway model's row as one made before #2868 was: a name with a slash, which ApplyModel now refuses
// for a new name, with its one target.
type slashedRow struct{ name, provider, upstream string }

// gatewayWithRows is gatewayOver with rows stored in its table first.
func gatewayWithRows(t *testing.T, svc *orchestration.Service, rows ...slashedRow) *modelgateway.Service {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	for _, r := range rows {
		_, err := db.ExecContext(t.Context(), `
			INSERT INTO gateway_models (name, capability, source, created_at, updated_at) VALUES (?1, 'chat', ?4, 0, 0);
			INSERT INTO gateway_model_targets (model, position, provider, upstream_model) VALUES (?1, 0, ?2, ?3)`,
			r.name, r.provider, r.upstream,
			fmt.Sprintf("name: %s\ntargets: [{provider: %s, model: %s}]\n", r.name, r.provider, r.upstream))
		require.NoError(t, err)
	}

	return modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := svc.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind, Models: p.Models, Free: p.Free}, nil
		}, func(context.Context, string) (string, error) { return "", nil })
}

// Scenario: the owner opens a gateway model on the Models page (issue #367).
// Each attribute comes with where it came from: the Codex model's window from
// models.dev, with its price as its usage is counted. The owner sets a window
// of the model's own, which wins with models.dev's beside it, and clears it
// again. A name with a slash is sent as %2F. A coordinator reads and sets
// nothing; an effort level Claude is not given is refused.
func TestTheOwnerSetsAGatewayModelsAttributes(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	g := gatewayWithRows(t, w.svc, slashedRow{"cx/sol", "codex-subscription", "gpt-6.1-sol"})
	w.srv.WithGatewayModels(g)

	_, err := g.ApplyModel(ctx, "name: sonnet\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	seed, ok := prices.Find("codex_subscription", "gpt-6.1-sol")
	require.True(t, ok)

	listed, err := coord.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	// By name: the two applied. A fresh install seeds no gateway model (issue #549), and this gateway is given no
	// list of providers, so no subscription's model is listed beside them.
	require.Len(t, listed.JSON200.Data, 2)

	sol := listed.JSON200.Data[0]
	assert.Equal(t, "cx/sol", sol.Name)
	codexWindow := int64(500_000)
	assert.Equal(t, openapi.GatewayModelTokens{
		Value: &codexWindow, Source: openapi.GatewayModelSourceCodex, ModelsDev: seed.Context,
	}, sol.Attributes.ContextWindow, "a Codex subscription's real window (issue #2657)")
	assert.Equal(t, &[]openapi.GatewayModelInputKind{"text", "image"}, sol.Attributes.Input.Value)
	require.NotNil(t, sol.Attributes.Price)
	assert.InDelta(t, float64(*seed.Input)/1e6, sol.Attributes.Price.Input, 1e-9, "dollars per million tokens")

	window := int64(200_000)

	refused, err := coord.SetGatewayModelAttributesWithResponse(ctx, "cx/sol",
		openapi.GatewayModelSettings{ContextWindow: &window})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	set, err := owner.SetGatewayModelAttributesWithResponse(ctx, "cx/sol",
		openapi.GatewayModelSettings{ContextWindow: &window})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, set.StatusCode(), string(set.Body))
	assert.Equal(t, openapi.GatewayModelTokens{
		Value: &window, Source: openapi.GatewayModelSourceSet, ModelsDev: seed.Context,
	}, set.JSON200.Attributes.ContextWindow)
	assert.Equal(t, openapi.GatewayModelSourceModelsDev, set.JSON200.Attributes.MaxOutput.Source)

	cleared, err := owner.SetGatewayModelAttributesWithResponse(ctx, "cx/sol", openapi.GatewayModelSettings{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, cleared.StatusCode(), string(cleared.Body))
	assert.Equal(t, openapi.GatewayModelSourceCodex, cleared.JSON200.Attributes.ContextWindow.Source)

	minimal := []openapi.GatewayModelEffort{openapi.GatewayModelEffortMinimal}
	bad, err := owner.SetGatewayModelAttributesWithResponse(ctx, "sonnet",
		openapi.GatewayModelSettings{Efforts: &minimal})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode(), string(bad.Body))

	missing, err := owner.SetGatewayModelAttributesWithResponse(ctx, "nope", openapi.GatewayModelSettings{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario (issue #2405): the owner sets a gateway model's own price of 0, which wins over the price book's, and
// clears it again. Then the owner marks the model's provider free: the model is counted at 0 unless it sets its own
// price, which still wins. A coordinator can mark nothing; a negative price is refused, and an unknown provider is
// not found.
func TestTheOwnerSetsAModelsPriceAndMarksAProviderFree(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	g := gatewayOver(t, w.svc)
	w.srv.WithGatewayModels(g)

	_, err := g.ApplyModel(ctx, "name: sonnet\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	book, ok := prices.Lookup("claude_subscription", "sonnet", "claude-sonnet-5-5")
	require.True(t, ok)

	price := func(settings openapi.GatewayModelSettings) *openapi.GatewayModelPrice {
		t.Helper()

		set, err := owner.SetGatewayModelAttributesWithResponse(ctx, "sonnet", settings)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, set.StatusCode(), string(set.Body))
		require.NotNil(t, set.JSON200.Attributes.Price)

		return set.JSON200.Attributes.Price
	}

	zero := openapi.GatewayModelPriceSettings{}
	p := price(openapi.GatewayModelSettings{Price: &zero})
	assert.Equal(t, openapi.GatewayModelPriceSourceSet, p.Source)
	assert.Zero(t, p.Input)
	assert.Zero(t, p.Output)

	p = price(openapi.GatewayModelSettings{})
	assert.Equal(t, openapi.GatewayModelPriceSourceModelsDev, p.Source)
	assert.InDelta(t, float64(*book.Input)/1e6, p.Input, 1e-9)

	refused, err := coord.SetProviderFreeWithResponse(ctx, "claude-subscription", openapi.ProviderFree{Free: true})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	marked, err := owner.SetProviderFreeWithResponse(ctx, "claude-subscription", openapi.ProviderFree{Free: true})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, marked.StatusCode(), string(marked.Body))
	assert.True(t, marked.JSON200.Free)

	p = price(openapi.GatewayModelSettings{})
	assert.Equal(t, openapi.GatewayModelPriceSourceFreeProvider, p.Source)
	assert.Zero(t, p.Input)

	own := openapi.GatewayModelPriceSettings{Input: 1, Output: 2}
	p = price(openapi.GatewayModelSettings{Price: &own})
	assert.Equal(t, openapi.GatewayModelPriceSourceSet, p.Source, "the model's own price wins over a free provider")
	assert.InDelta(t, 1.0, p.Input, 1e-9)

	negative := openapi.GatewayModelPriceSettings{Input: -1, Output: 2}
	bad, err := owner.SetGatewayModelAttributesWithResponse(ctx, "sonnet", openapi.GatewayModelSettings{Price: &negative})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode(), string(bad.Body))

	unknown, err := owner.SetProviderFreeWithResponse(ctx, "nobody", openapi.ProviderFree{Free: true})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, unknown.StatusCode())
}

// Scenario (issue #2684): an OpenRouter provider serves free models only until the owner turns the option off, and
// its list is made again at once; a coordinator cannot change it, and a provider of another kind has no such option.
func TestTheOwnerTurnsOffAnOpenRouterProvidersFreeModelsOnly(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	updated := &runtimeUpdates{}
	w.srv.WithProviderModels(updated)

	_, err := w.svc.Profiles().ApplyProvider(ctx, "", "name: openrouter\nkind: openrouter\nmodels: [vendor/a:free]\n")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	listed := func() map[string]*bool {
		t.Helper()

		providers, err := owner.ListProvidersWithResponse(ctx)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, providers.StatusCode(), string(providers.Body))

		out := map[string]*bool{}
		for _, p := range providers.JSON200.Data {
			out[p.Name] = p.FreeModelsOnly
		}

		return out
	}

	before := listed()
	require.NotNil(t, before["openrouter"])
	assert.True(t, *before["openrouter"], "on by default")
	assert.Nil(t, before["claude-subscription"], "no such option on another kind")

	refused, err := coord.SetProviderFreeModelsOnlyWithResponse(ctx, "openrouter",
		openapi.ProviderFreeModelsOnly{FreeModelsOnly: false})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	off, err := owner.SetProviderFreeModelsOnlyWithResponse(ctx, "openrouter",
		openapi.ProviderFreeModelsOnly{FreeModelsOnly: false})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, off.StatusCode(), string(off.Body))
	require.NotNil(t, off.JSON200.FreeModelsOnly, string(off.Body))
	assert.False(t, *off.JSON200.FreeModelsOnly)
	assert.Equal(t, []string{"openrouter"}, updated.runtimes)

	other, err := owner.SetProviderFreeModelsOnlyWithResponse(ctx, "claude-subscription",
		openapi.ProviderFreeModelsOnly{FreeModelsOnly: true})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, other.StatusCode(), string(other.Body))
}

// runtimeUpdates records the runtimes whose providers were brought up to date.
type runtimeUpdates struct{ runtimes []string }

func (u *runtimeUpdates) UpdateRuntime(_ context.Context, runtime string) {
	u.runtimes = append(u.runtimes, runtime)
}

// Scenario (review of PR #2686): an OpenRouter provider's stored list still holds a paid model, as one synced before
// the option existed does until the next sync of OpenRouter's catalog. While "free models only" is on, the provider
// page and the model pickers list only what OpenRouter's catalog says is free, which is what the gateway serves; with
// the option off they list every model.
func TestAFreeModelsOnlyOpenRouterProviderListsOnlyItsFreeModels(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	catalog := map[string]bool{"vendor/a:free": true, "vendor/paid": false}
	w.srv.WithGatewayModels(gatewayOver(t, w.svc).WithOpenRouterFree(
		func(_ context.Context, model string) (free, known bool) {
			free, known = catalog[model]

			return free, known
		}))

	_, err := w.svc.Profiles().ApplyProvider(ctx, "",
		"name: openrouter\nkind: openrouter\nmodels: [vendor/a:free, vendor/paid, vendor/unknown]\n")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)

	listed := func() (provider, picker []string) {
		t.Helper()

		providers, err := owner.ListProvidersWithResponse(ctx)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, providers.StatusCode(), string(providers.Body))

		for _, p := range providers.JSON200.Data {
			if p.Name == "openrouter" {
				provider = p.Models
			}
		}

		models, err := owner.ListModelsWithResponse(ctx)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, models.StatusCode(), string(models.Body))

		for _, m := range models.JSON200.Data {
			if m.Provider == "openrouter" {
				picker = append(picker, m.Name)
			}
		}

		return provider, picker
	}

	provider, picker := listed()
	assert.Equal(t, []string{"vendor/a:free"}, provider)
	assert.Equal(t, []string{"vendor/a:free"}, picker)

	off, err := owner.SetProviderFreeModelsOnlyWithResponse(ctx, "openrouter",
		openapi.ProviderFreeModelsOnly{FreeModelsOnly: false})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, off.StatusCode(), string(off.Body))
	assert.Equal(t, []string{"vendor/a:free", "vendor/paid", "vendor/unknown"}, off.JSON200.Models)

	provider, picker = listed()
	assert.Equal(t, []string{"vendor/a:free", "vendor/paid", "vendor/unknown"}, provider)
	assert.Equal(t, []string{"vendor/a:free", "vendor/paid", "vendor/unknown"}, picker)

	on, err := owner.SetProviderFreeModelsOnlyWithResponse(ctx, "openrouter",
		openapi.ProviderFreeModelsOnly{FreeModelsOnly: true})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, on.StatusCode(), string(on.Body))
	assert.Equal(t, []string{"vendor/a:free"}, on.JSON200.Models, "the answer to turning it on lists free models only")
}

// Scenario (issue #2707): with an OpenRouter provider's "free models only" on, GET /gateway/models keeps an alias
// whose targets are all paid OpenRouter models and marks it hidden_by_free_models_only, while leaving an alias with a
// free target unmarked; turning free models only off clears the mark.
func TestOwnerGatewayModelsListMarksPaidOnlyOpenRouterAlias(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.svc.Profiles().ApplyProvider(ctx, "",
		"name: openrouter\nkind: openrouter\nmodels: [vendor/a:free, vendor/paid]\n")
	require.NoError(t, err)

	g := gatewayOver(t, w.svc).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			providers, err := w.svc.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(providers))
			for _, p := range providers {
				out = append(out, modelgateway.ProviderInfo{
					Name: p.Name, Kind: p.Kind, Models: p.Models, Free: p.Free,
					FreeModelsOnly: p.FreeModelsOnly,
				})
			}

			return out, nil
		}).
		WithOpenRouterFree(func(_ context.Context, model string) (bool, bool) {
			switch model {
			case "vendor/a:free":
				return true, true
			case "vendor/paid":
				return false, true
			default:
				return false, false
			}
		})
	w.srv.WithGatewayModels(g)

	_, err = g.ApplyModel(ctx, "name: paid-alias\ntargets:\n  - provider: openrouter\n    model: vendor/paid\n")
	require.NoError(t, err)
	_, err = g.ApplyModel(ctx, "name: free-alias\ntargets:\n  - provider: openrouter\n    model: vendor/a:free\n")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)

	find := func(name string) openapi.GatewayModel {
		t.Helper()

		resp, err := owner.ListGatewayModelsWithResponse(ctx)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))

		for _, m := range resp.JSON200.Data {
			if m.Name == name {
				return m
			}
		}

		t.Fatalf("model %q not found in GET /gateway/models", name)

		return openapi.GatewayModel{}
	}

	paid := find("paid-alias")
	require.NotNil(t, paid.HiddenByFreeModelsOnly, "marked hidden by free-only mode")
	assert.True(t, *paid.HiddenByFreeModelsOnly)
	free := find("free-alias")
	assert.Nil(t, free.HiddenByFreeModelsOnly, "served alias is not marked")

	_, err = w.svc.Profiles().SetFreeModelsOnly(ctx, "openrouter", false)
	require.NoError(t, err)

	paid = find("paid-alias")
	assert.Nil(t, paid.HiddenByFreeModelsOnly, "mark cleared when free models only is off")
}

// Scenario (#2868, D4): the owner makes a combo through the API, a bare name with its targets in order, sets its
// window, reorders its targets, which keeps the window, and deletes it. The list says it is in the gateway's table. A
// coordinator can make or delete none; a new name with a slash is refused, one the table already holds is kept.
func TestTheOwnerMakesReordersAndDeletesACombo(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	g := gatewayWithRows(t, w.svc, slashedRow{"cx/sol", "codex-subscription", "gpt-6.1-sol"})
	w.srv.WithGatewayModels(g)

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	sol := openapi.GatewayModelTarget{Provider: "codex-subscription", UpstreamModel: "gpt-6.1-sol"}
	sonnet := openapi.GatewayModelTarget{Provider: "claude-subscription", UpstreamModel: "claude-sonnet-5-5"}

	refused, err := coord.PutGatewayModelWithResponse(ctx, "combo",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sol, sonnet}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	made, err := owner.PutGatewayModelWithResponse(ctx, "combo",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sol, sonnet}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, made.StatusCode(), string(made.Body))
	assert.Equal(t, []openapi.GatewayModelTarget{sol, sonnet}, made.JSON200.Targets)
	require.NotNil(t, made.JSON200.InTable)
	assert.True(t, *made.JSON200.InTable)

	window := int64(200_000)
	set, err := owner.SetGatewayModelAttributesWithResponse(ctx, "combo",
		openapi.GatewayModelSettings{ContextWindow: &window})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, set.StatusCode(), string(set.Body))

	reordered, err := owner.PutGatewayModelWithResponse(ctx, "combo",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sonnet, sol}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, reordered.StatusCode(), string(reordered.Body))
	assert.Equal(t, []openapi.GatewayModelTarget{sonnet, sol}, reordered.JSON200.Targets)
	assert.Equal(t, openapi.GatewayModelTokens{Value: &window, Source: openapi.GatewayModelSourceSet,
		ModelsDev: reordered.JSON200.Attributes.ContextWindow.ModelsDev}, reordered.JSON200.Attributes.ContextWindow,
		"the window set on the combo is kept")

	listed, err := owner.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	for _, m := range listed.JSON200.Data {
		require.NotNil(t, m.InTable, m.Name)
		assert.True(t, *m.InTable, m.Name)
	}

	slashed, err := owner.PutGatewayModelWithResponse(ctx, "cx/new",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sol}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, slashed.StatusCode(), string(slashed.Body))

	kept, err := owner.PutGatewayModelWithResponse(ctx, "cx/sol",
		openapi.GatewayModelPut{Targets: []openapi.GatewayModelTarget{sol, sonnet}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, kept.StatusCode(), string(kept.Body))

	unknown, err := owner.PutGatewayModelWithResponse(ctx, "combo", openapi.GatewayModelPut{
		Targets: []openapi.GatewayModelTarget{{Provider: "nobody", UpstreamModel: "x"}},
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, unknown.StatusCode(), string(unknown.Body))

	notOwner, err := coord.DeleteGatewayModelWithResponse(ctx, "combo")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, notOwner.StatusCode())

	deleted, err := owner.DeleteGatewayModelWithResponse(ctx, "combo")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, deleted.StatusCode(), string(deleted.Body))

	again, err := owner.DeleteGatewayModelWithResponse(ctx, "combo")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, again.StatusCode())
}
