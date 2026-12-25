package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// leftModel is the model a Task names when its next Dispatch runs r, another entry of its chain, and why that model
// could not be used, for the owner to read (issue #2895; owner, 2026-12-23). last is the Task's Dispatch before; one
// that had left the model already keeps saying why.
func (p *placement) leftModel(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch, r resolved,
) (model, reason string, err error) {
	if !task.Model.Valid || len(r.chain) == 0 || namesEntry(task, r.chain[r.chainIndex]) {
		return "", "", nil
	}
	if last.LeftModel == task.Model.String {
		return last.LeftModel, last.LeftReason, nil
	}
	if reason, err = p.whyLeft(ctx, q, task, last, r); err != nil {
		return "", "", err
	}

	return task.Model.String, OffReason(reason), nil
}

// whyLeft is the provider's words for the model a Task names, from its wait, else from the Task's own Dispatch on it,
// else from an account that rests; without words, what placement found.
func (p *placement) whyLeft(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch, r resolved,
) (string, error) {
	pin, err := resolvePin(ctx, q, task, r)
	if errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) || errors.Is(err, profilestore.ErrRoleEntry) {
		// It was served when the Task was made; the error only names the first runtime tried for it.
		return task.Model.String + " is not served now", nil
	}
	if err != nil {
		return "", err
	}

	if wait := p.gatewayCooling[[2]string{pin.gatewayRoute, pin.model}]; pin.gateway && wait.until > p.now &&
		wait.words != "" {
		return wait.words, nil
	}
	if entry, ok := dispatchRoleEntry(last); ok && namesEntry(task, entry) && last.FailureClass.Valid {
		var result Result
		if last.Result.Valid && json.Unmarshal([]byte(last.Result.String), &result) == nil && result.Summary != "" {
			return result.Summary, nil
		}
		return last.FailureClass.String, nil
	}
	if !pin.gateway {
		for _, a := range p.accounts {
			if !workerAccount(pin.runtime, a) {
				continue
			}
			if _, _, words, ok := p.accountCoolingFor(pin.runtime, a.ID, pin.model); ok && words != "" {
				return words, nil
			}
		}
	}

	switch {
	case pin.gateway && !p.gatewayHasAccount(pin.accounts),
		!pin.gateway && !p.workerAccountLeft(pin.runtime):
		return "no active account", nil
	case p.gatewayLoginRequiredUntil(pin) != 0:
		return "its account needs a login", nil
	case p.accountsCoolingUntil(pin) != 0:
		return "no account free until " + millis(p.accountsCoolingUntil(pin)).Format(time.RFC3339), nil
	case p.failedEntryUntil(pin) != 0:
		return "another Task's worker failed on it lately", nil
	case !pin.gateway && p.full(pin.runtime, pin.model):
		return "every account is busy", nil
	default:
		return "no node or account fits", nil
	}
}

// resolvePin resolves the entry of the model a Task names, with why it is served no more when it is not.
func resolvePin(ctx context.Context, q *store.Queries, task store.Task, r resolved) (resolved, error) {
	version, err := q.GetProfileVersion(ctx, r.versionID)
	if err != nil {
		return resolved{}, err
	}
	chain := r.chain
	if roleRouted(version, task) {
		if chain, err = chosenRoleChain(ctx, q, task); err != nil {
			return resolved{}, err
		}
	}

	for index, entry := range chain {
		if namesEntry(task, entry) {
			return resolveRoleEntry(ctx, q, version, task, chain, index)
		}
	}

	return resolved{}, profilestore.ErrRoleEntry
}
