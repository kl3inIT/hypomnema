package profilestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// A chain entry may name a gateway combo (issue #2868): {runtime: omp, provider: <a provider of kind model_gateway>,
// model: <combo>}, where the combo is a model of the gateway's own table (gateway_models), served from each of its
// targets in turn. It is read from the table, not declared again under the provider's models:, as a combo is a plain
// catalog name in 9router (src/app/api/v1/models/route.js:438-459), 9router-go (models_list.go:98-99) and LiteLLM
// (a model_name, router call.rs:448). What the entry runs with, its vendor and its effort, is its first target's: every
// request starts there (9router combo.js:232-235, 9router-go combo_strategy.go:503-506).

// comboTargetsTx are the targets of the combo an entry's model names under a provider of kind model_gateway, in
// order, with each provider's kind; nil when the provider is of another kind, the table has no such model, or the
// provider declares it under its models:, as an alias was named before combos (#2868). Such an alias keeps what its
// name says of its vendor and effort, as before.
func comboTargetsTx(ctx context.Context, q *store.Queries, provider, model string,
) ([]store.ListGatewayModelTargetKindsRow, error) {
	targets, err := gatewayTargetsTx(ctx, q, provider, model)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	offers, err := q.ModelsNamed(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("reading the providers of model %s: %w", model, err)
	}
	if slices.ContainsFunc(offers, func(m store.ModelsNamedRow) bool { return m.Provider == provider }) {
		return nil, nil
	}
	return targets, nil
}

// gatewayTargetsTx are the targets of the model of the gateway's table a provider of kind model_gateway serves under
// the name, declared under its models: or not; nil for a provider of another kind or a name not in the table.
func gatewayTargetsTx(ctx context.Context, q *store.Queries, provider, model string,
) ([]store.ListGatewayModelTargetKindsRow, error) {
	if provider == "" || model == "" {
		return nil, nil
	}
	row, err := q.GetProvider(ctx, provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading provider %s: %w", provider, err)
	case row.Kind != ProviderModelGateway:
		return nil, nil
	}
	targets, err := q.ListGatewayModelTargetKinds(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("reading the targets of gateway model %s: %w", model, err)
	}
	return targets, nil
}

// ComboRuntimesTx are the runtimes of the control plane's accounts the targets of the gateway model a provider and
// model name are served under, each once, in the targets' order: an account of one freed early ends the model's wait
// (issue #2868). None for a target with no accounts (OpenCode Free), and nil for an entry that names no model of the
// gateway's table.
func ComboRuntimesTx(ctx context.Context, q *store.Queries, provider, model string) ([]string, error) {
	targets, err := gatewayTargetsTx(ctx, q, provider, model)
	if err != nil {
		return nil, err
	}
	var runtimes []string
	for _, t := range targets {
		if rt, ok := SubscriptionRuntime(t.Kind); ok && !slices.Contains(runtimes, rt) {
			runtimes = append(runtimes, rt)
		}
	}
	return runtimes, nil
}

// EntryVendorTx is the vendor of a chain entry: its first target's for a combo, else EntryVendor.
func EntryVendorTx(ctx context.Context, q *store.Queries, entry RoleEntry) (string, error) {
	targets, err := comboTargetsTx(ctx, q, entry.Provider, entry.Model)
	if err != nil || len(targets) == 0 {
		return EntryVendor(entry), err
	}
	return targetVendor(entry.Runtime, targets[0]), nil
}

func targetVendor(runtime string, t store.ListGatewayModelTargetKindsRow) string {
	return ModelVendor(runtime, t.Provider+"/"+t.UpstreamModel)
}

// checkComboVendor refuses, in a reviewer's chain, a combo whose targets are of more than one vendor: its first
// target's stands for the whole entry when a review is kept from its author's vendor, which a later target would
// break. No reference keeps a fallback list to one vendor; this is the design's limit (owner, 2026-12-19, #2868).
func checkComboVendor(ctx context.Context, q *store.Queries, entry RoleEntry) error {
	targets, err := comboTargetsTx(ctx, q, entry.Provider, entry.Model)
	if err != nil {
		return err
	}
	var vendors []string
	for _, t := range targets {
		if v := targetVendor(entry.Runtime, t); !slices.Contains(vendors, v) {
			vendors = append(vendors, v)
		}
	}
	if len(vendors) > 1 {
		return fmt.Errorf("%w: combo %s falls across vendors (%s); a reviewer's entry stands for one vendor",
			storeerr.ErrInvalid, entry.Model, strings.Join(vendors, ", "))
	}
	return nil
}

// entryTargetTx is the provider kind and model an entry's effort is read from: its first target's for a combo, else
// its own provider's kind and its model. ok is false when its provider is not known.
func entryTargetTx(ctx context.Context, q *store.Queries, entry RoleEntry) (kind, model string, ok bool, err error) {
	targets, err := comboTargetsTx(ctx, q, entry.Provider, entry.Model)
	if err != nil {
		return "", "", false, err
	}
	if len(targets) > 0 {
		return targets[0].Kind, targets[0].UpstreamModel, true, nil
	}
	row, err := q.GetProvider(ctx, entry.Provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", false, nil
	case err != nil:
		return "", "", false, fmt.Errorf("reading provider %s: %w", entry.Provider, err)
	}
	return row.Kind, entry.Model, true, nil
}
