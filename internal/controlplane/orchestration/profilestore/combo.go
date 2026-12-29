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
	declared, err := declaredTx(ctx, q, provider, model)
	if err != nil || declared {
		return nil, err
	}
	return targets, nil
}

// declaredTx reports whether the provider declares the model under its models:.
func declaredTx(ctx context.Context, q *store.Queries, provider, model string) (bool, error) {
	offers, err := q.ModelsNamed(ctx, model)
	if err != nil {
		return false, fmt.Errorf("reading the providers of model %s: %w", model, err)
	}
	return slices.ContainsFunc(offers, func(m store.ModelsNamedRow) bool { return m.Provider == provider }), nil
}

// GatewayRoutedTx reports whether an entry's model is routed by the gateway's table: its provider is of kind
// model_gateway and does not declare it under its models:. It holds for a combo deleted since, too.
func GatewayRoutedTx(ctx context.Context, q *store.Queries, entry RoleEntry) (bool, error) {
	ok, err := gatewayProviderTx(ctx, q, entry.Provider)
	if err != nil || !ok || entry.Model == "" {
		return false, err
	}
	declared, err := declaredTx(ctx, q, entry.Provider, entry.Model)
	return !declared, err
}

// gatewayProviderTx reports whether a provider is of kind model_gateway.
func gatewayProviderTx(ctx context.Context, q *store.Queries, provider string) (bool, error) {
	if provider == "" {
		return false, nil
	}
	row, err := q.GetProvider(ctx, provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading provider %s: %w", provider, err)
	}
	return row.Kind == ProviderModelGateway, nil
}

// gatewayTargetsTx are the targets of the model of the gateway's table a provider of kind model_gateway serves under
// the name, declared under its models: or not; nil for a provider of another kind or a name not in the table.
func gatewayTargetsTx(ctx context.Context, q *store.Queries, provider, model string,
) ([]store.ListGatewayModelTargetKindsRow, error) {
	if ok, err := gatewayProviderTx(ctx, q, provider); err != nil || !ok || model == "" {
		return nil, err
	}
	targets, err := q.ListGatewayModelTargetKinds(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("reading the targets of gateway model %s: %w", model, err)
	}
	return targets, nil
}

// ComboTarget is the subscription runtime and upstream model of one target of a gateway combo (issue #2868, #3052).
type ComboTarget struct {
	Runtime       string
	UpstreamModel string
}

// ComboTargetsTx are the subscription runtime and upstream model of each target of the gateway model a provider and
// model name are served under, in the targets' order: an account of one freed early ends the model's wait (issue
// #2868), scoped to the target's quota group when its runtime rests by group (issue #3052). None for a target with no
// accounts (OpenCode Free), and nil for an entry that names no model of the gateway's table.
func ComboTargetsTx(ctx context.Context, q *store.Queries, provider, model string) ([]ComboTarget, error) {
	targets, err := gatewayTargetsTx(ctx, q, provider, model)
	if err != nil {
		return nil, err
	}
	var out []ComboTarget
	for _, t := range targets {
		rt, ok := SubscriptionRuntime(t.Kind)
		if !ok {
			continue
		}
		target := ComboTarget{Runtime: rt, UpstreamModel: t.UpstreamModel}
		if !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	return out, nil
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

// VendorMixed is the vendor of work whose models are of several vendors, which no reviewer's entry stands for.
const VendorMixed = "mixed"

// ComboVendorsTx are the vendors of the targets of the combo an entry names, each once; nil for an entry that names no
// combo, whose vendor is its name's (EntryVendor).
func ComboVendorsTx(ctx context.Context, q *store.Queries, entry RoleEntry) ([]string, error) {
	targets, err := comboTargetsTx(ctx, q, entry.Provider, entry.Model)
	if err != nil {
		return nil, err
	}
	var vendors []string
	for _, t := range targets {
		if v := targetVendor(entry.Runtime, t); !slices.Contains(vendors, v) {
			vendors = append(vendors, v)
		}
	}
	return vendors, nil
}

// ReviewerEntryVendorTx is EntryVendorTx for an entry a reviewer runs, refusing a combo of several vendors.
func ReviewerEntryVendorTx(ctx context.Context, q *store.Queries, entry RoleEntry) (string, error) {
	if err := checkComboVendor(ctx, q, entry); err != nil {
		return "", err
	}
	return EntryVendorTx(ctx, q, entry)
}

// checkComboVendor refuses, in a reviewer's chain, a combo whose targets are of more than one vendor: its first
// target's stands for the whole entry when a review is kept from its author's vendor, which a later target would
// break. No reference keeps a fallback list to one vendor; this is the design's limit (owner, 2026-12-19, #2868).
func checkComboVendor(ctx context.Context, q *store.Queries, entry RoleEntry) error {
	vendors, err := ComboVendorsTx(ctx, q, entry)
	if err != nil {
		return err
	}
	if len(vendors) > 1 {
		return fmt.Errorf("%w: combo %s falls across vendors (%s); a reviewer's entry stands for one vendor",
			storeerr.ErrInvalid, entry.Model, strings.Join(vendors, ", "))
	}
	return nil
}

// CheckReviewerComboTx refuses a model of the gateway's table, as tx has it, that breaks a reviewer's chain naming it
// as a combo: its targets are of one vendor, and the chain's entries of two (validateRouting, issue #2872). The gateway
// calls it in the transaction that writes the model.
func CheckReviewerComboTx(ctx context.Context, tx *sql.Tx, model string) error {
	q := store.New(tx)
	routing, err := decodeRouting(ctx, q)
	if err != nil {
		return err
	}
	for _, kind := range TaskKinds {
		chain := routing[reviewerRole][kind]
		named := false
		for _, entry := range chain {
			if entry.Model != model {
				continue
			}
			targets, err := comboTargetsTx(ctx, q, entry.Provider, entry.Model)
			if err != nil {
				return err
			}
			if len(targets) == 0 {
				continue
			}
			named = true
			if err := checkComboVendor(ctx, q, entry.RoleEntry); err != nil {
				return fmt.Errorf("%s/%s names it: %w", reviewerRole, kind, err)
			}
		}
		if !named {
			continue
		}
		if err := checkReviewerVendors(ctx, q, kind, chain); err != nil {
			return err
		}
	}
	return nil
}

// checkReviewerVendors refuses a reviewer's chain whose entries are of fewer than two vendors, or of one not known.
func checkReviewerVendors(ctx context.Context, q *store.Queries, kind string, chain []ChainEntry) error {
	vendors := map[string]bool{}
	for _, entry := range chain {
		vendor, err := EntryVendorTx(ctx, q, entry.RoleEntry)
		if err != nil {
			return err
		}
		vendors[vendor] = true
	}
	if vendors[""] || len(vendors) < 2 {
		return fmt.Errorf("%w: %s/%s needs at least two identified vendors", storeerr.ErrInvalid, reviewerRole, kind)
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
