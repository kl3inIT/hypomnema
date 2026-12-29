package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Ending an account's usage-limit cooldown early (issue #1438). The account's quota came back before the time its
// cooldown names: a limit reset was used, or the quota came back at the vendor. OmniRoute releases the local quota
// cooldown a confirmed reset leaves behind (src/lib/usage/resetCreditCooldownRelease.ts), and clears it only when it
// is unchanged (clearConnectionErrorIfUnchanged): a 429 that came meanwhile keeps the account out of use.

// CoolingUsageLimit is the code of a cooldown on a used-up plan window or allowance (modelgateway.CoolingUsageLimit).
const CoolingUsageLimit = "usage_limit"

// ErrCooldownChanged is returned when an account's cooldown is no longer the one read: a newer limit came meanwhile,
// and it stays.
var ErrCooldownChanged = fmt.Errorf("%w: the account met a limit again meanwhile, so it stays out of use", ErrConflict)

// Cooldown is an account's cooldown as it was read. Revision tells two writes with the same until, code and reason
// apart: each write raises it.
type Cooldown struct {
	Runtime    string
	AccountRef string
	Until      time.Time
	Code       string
	Reason     string
	Revision   int64
}

// GroupCooldown is an active group rest as read from an account.
type GroupCooldown struct {
	Runtime    string
	AccountRef string
	QuotaGroup agyquota.Group
	GroupRest
}

// EndedCooldown is what ending a cooldown let go on: the gateway's models no longer held back on a route, and the
// Tasks no longer waiting for the cooldown's time.
type EndedCooldown struct {
	Models []string
	Tasks  []string
}

// AccountCooldown is an account's cooldown now; false when it has none.
func (s *Service) AccountCooldown(ctx context.Context, runtime, id string) (Cooldown, bool, error) {
	row, err := s.read().GetCooldown(ctx, store.GetCooldownParams{
		Runtime: runtime, AccountRef: id, Now: s.clock.Now().UnixMilli(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Cooldown{}, false, nil
	}

	if err != nil {
		return Cooldown{}, false, fmt.Errorf("reading the cooldown of account %s: %w", id, err)
	}

	return Cooldown{
		Runtime: row.Runtime, AccountRef: row.AccountRef, Until: millis(row.Until), Code: row.Code,
		Reason: row.Reason, Revision: row.Revision,
	}, true, nil
}

// AccountCooldownForModel is an account's active cooldown for model now, checking both account-wide
// cooldowns and Antigravity per-quota-group cooldowns (issue #2866); false when free for that model.
func (s *Service) AccountCooldownForModel(ctx context.Context, runtime, id, model string) (Cooldown, bool, error) {
	now := s.clock.Now().UnixMilli()
	best, ok, err := s.AccountCooldown(ctx, runtime, id)
	if err != nil {
		return Cooldown{}, false, err
	}

	if runtime != "antigravity" {
		return best, ok, nil
	}

	groups := []agyquota.Group{agyquota.ForModel(model)}
	if groups[0] == agyquota.All {
		groups = []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty}
	}

	for _, g := range groups {
		row, err := s.read().GetGroupCooldown(ctx, store.GetGroupCooldownParams{
			Runtime: runtime, AccountRef: id, QuotaGroup: string(g), Now: now,
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return Cooldown{}, false, fmt.Errorf("reading group cooldown of account %s (%s): %w", id, g, err)
		}
		until := millis(row.Until)
		if !ok || until.After(best.Until) {
			best = Cooldown{
				Runtime: row.Runtime, AccountRef: row.AccountRef, Until: until, Code: row.Code,
				Reason: row.Reason, Revision: row.Revision,
			}
			ok = true
		}
	}

	return best, ok, nil
}

// EndUsageCooldown ends an account's usage-limit cooldown, the one read as seen, and in the same transaction the
// waits it caused, so that work held back by it goes on:
//
//   - the gateway's word that every account of a model rests (gateway_model_cooling), whatever its time, for a model
//     with a target the account serves: the account serves it again (endModelWaits, issue #2401);
//   - the stored wait of a ready Task whose last Dispatch ran through the gateway on such a model and ended on a rate
//     limit at the cooldown's time (resolve's gatewayUntil, afterSettle's not_before). A retry's back-off, a wait for
//     another time and a running fallback's times stay.
//
// serves says whether the account serves a model of its subscription by the provider's name for it. A cooldown that
// is not seen's any more, even one with the same until, code and reason, or that is not a usage limit, ends nothing:
// ErrCooldownChanged.
func (s *Service) EndUsageCooldown(ctx context.Context, seen Cooldown, serves func(upstream string) bool,
) (EndedCooldown, error) {
	var ended EndedCooldown

	if seen.Code != CoolingUsageLimit {
		return ended, fmt.Errorf("%w: the account rests for %s, not a used-up limit", ErrConflict, seen.Code)
	}

	until := seen.Until.UnixMilli()

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ended = EndedCooldown{}

		n, err := q.DeleteCooldownIfUnchanged(ctx, store.DeleteCooldownIfUnchangedParams{
			Runtime: seen.Runtime, AccountRef: seen.AccountRef, Until: until, Code: seen.Code, Reason: seen.Reason,
			Revision: seen.Revision,
		})
		if err != nil {
			return fmt.Errorf("ending the cooldown of account %s: %w", seen.AccountRef, err)
		}

		if n != 1 {
			return ErrCooldownChanged
		}

		ended, err = endUsageWaits(ctx, q, now, seen.Runtime, seen.AccountRef, until, agyquota.All, serves)
		return err
	})

	return ended, err
}

// CoolAntigravityGroup records a usage limit met by the gateway in the worker's group cooldown store.
func (s *Service) CoolAntigravityGroup(ctx context.Context, id string, group agyquota.Group, until time.Time,
	reason string,
) error {
	return s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.UpsertGroupCooldown(ctx, store.UpsertGroupCooldownParams{
			Runtime: "antigravity", AccountRef: id, QuotaGroup: string(group),
			Until: until.UnixMilli(), Code: CoolingUsageLimit, Reason: reason,
		})
	})
}

// EndGroupUsageCooldown ends the observed rest and releases gateway and worker waits for its quota group in the
// same transaction.
func (s *Service) EndGroupUsageCooldown(ctx context.Context, seen GroupCooldown, serves func(string) bool,
) (EndedCooldown, error) {
	if seen.Code != CoolingUsageLimit || (seen.QuotaGroup != agyquota.Gemini && seen.QuotaGroup != agyquota.ThirdParty) {
		return EndedCooldown{}, ErrCooldownChanged
	}

	var ended EndedCooldown
	until := seen.Until.UnixMilli()

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.DeleteGroupCooldownIfUnchanged(ctx, store.DeleteGroupCooldownIfUnchangedParams{
			Runtime: seen.Runtime, AccountRef: seen.AccountRef, QuotaGroup: string(seen.QuotaGroup),
			Until: until, Code: seen.Code, Reason: seen.Reason, Revision: seen.Revision,
		})
		if err != nil {
			return fmt.Errorf("ending the %s cooldown of account %s: %w", seen.QuotaGroup, seen.AccountRef, err)
		}
		if n != 1 {
			return ErrCooldownChanged
		}

		servesGroup := func(model string) bool {
			return agyquota.ForModel(model) == seen.QuotaGroup && serves(model)
		}
		ended, err = endUsageWaits(ctx, q, now, seen.Runtime, seen.AccountRef, until, seen.QuotaGroup, servesGroup)
		return err
	})

	return ended, err
}

func endUsageWaits(ctx context.Context, q *store.Queries, now int64, runtime, id string, until int64,
	group agyquota.Group, serves func(string) bool,
) (EndedCooldown, error) {
	var ended EndedCooldown
	acct, err := q.GetAccount(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ended, nil
	}
	if err != nil {
		return ended, fmt.Errorf("reading account %s: %w", id, err)
	}
	if acct.Runtime != runtime || AccountStatus(acct.Status) != AccountActive {
		return ended, nil
	}

	if err := q.MarkAccountFreed(ctx, store.MarkAccountFreedParams{
		Now: sql.NullInt64{Int64: now, Valid: true}, ID: id,
	}); err != nil {
		return ended, fmt.Errorf("recording that account %s serves again: %w", id, err)
	}

	_, err = q.GetCooldown(ctx, store.GetCooldownParams{Runtime: runtime, AccountRef: id, Now: now})
	if err == nil {
		return ended, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ended, fmt.Errorf("reading the cooldown of account %s: %w", id, err)
	}

	served, err := availableModels(ctx, q, runtime, id, now, serves)
	if err != nil {
		return ended, err
	}
	if ended.Models, err = endModelWaits(ctx, q, now, now+1, served); err != nil {
		return ended, err
	}
	ended.Tasks, err = endUsageTasks(ctx, q, now, id, until, group, served)

	return ended, err
}

func endUsageTasks(ctx context.Context, q *store.Queries, now int64, accountID string, until int64,
	group agyquota.Group, served modelsServed,
) ([]string, error) {
	reset := sql.NullInt64{Int64: until, Valid: true}
	waiting, err := q.ListGatewayTasksWaitingUntil(ctx, store.ListGatewayTasksWaitingUntilParams{
		AccountRef: profilestore.GatewayAccountRef, ResetsAt: reset,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the tasks waiting until %d: %w", until, err)
	}

	var tasks []string
	clearTask := func(taskID, dispatchID string, resetsAt, notBefore sql.NullInt64) error {
		if err := q.ClearDispatchReset(ctx, store.ClearDispatchResetParams{
			ID: dispatchID, ResetsAt: resetsAt,
		}); err != nil {
			return fmt.Errorf("ending the wait of dispatch %s: %w", dispatchID, err)
		}
		if err := q.ClearTaskNotBefore(ctx, store.ClearTaskNotBeforeParams{
			Now: now, ID: taskID, NotBefore: notBefore,
		}); err != nil {
			return fmt.Errorf("ending the wait of task %s: %w", taskID, err)
		}
		tasks = append(tasks, taskID)
		return nil
	}

	for _, w := range waiting {
		ok, err := served.by(ctx, w.Model.String)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if err := clearTask(w.TaskID, w.DispatchID, reset, reset); err != nil {
			return nil, err
		}
	}

	if group != agyquota.All {
		// The group's rest keeps the latest reset of its refusals, so a hold it covers may name an earlier one.
		held, err := q.ListAccountTasksHeld(ctx, store.ListAccountTasksHeldParams{
			AccountRef: accountID, Now: sql.NullInt64{Int64: now, Valid: true},
		})
		if err != nil {
			return nil, fmt.Errorf("reading the tasks account %s's limits hold: %w", accountID, err)
		}
		for _, w := range held {
			acctRuntime, _ := accountsOf(w.Runtime)
			// The Dispatch already used this account directly. Its model need not be in the gateway catalog.
			if acctRuntime != served.runtime || agyquota.ForModel(w.Model.String) != group {
				continue
			}
			if err := clearTask(w.TaskID, w.DispatchID, w.ResetsAt, w.NotBefore); err != nil {
				return nil, err
			}
		}
	}

	return tasks, nil
}

// AccountUsableAgain ends the gateway's waits that say every account of a model rests (gateway_model_cooling), for
// the models an account serves, when a reading made at readAt shows the account usable again: every window of its
// limits below 100 %, as a quota that came back before its reset. The account must be in use and rest for no cause
// of its own; a wait found after the reading stands. Ending one marks the account freed, so that the Tasks held by
// the same wait see it stale (placement.freedSince). A wrong release costs one refused request, which writes the
// wait again. CLIProxyAPI clears an auth's cooldown on its first success (sdk/cliproxy/auth/conductor_cooldown.go,
// clearAuthStateOnSuccess), and omp lets a fresh usage report heal a quota block (packages/ai/src/auth/health.ts,
// canHeal; issue #2401).
func (s *Service) AccountUsableAgain(ctx context.Context, runtime, id string, readAt time.Time,
	serves func(upstream string) bool,
) (EndedCooldown, error) {
	var ended EndedCooldown

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ended = EndedCooldown{}

		acct, err := q.GetAccount(ctx, id)
		if err != nil {
			return notFound(err, "account", id)
		}

		if acct.Runtime != runtime || AccountStatus(acct.Status) != AccountActive {
			return nil
		}

		_, err = q.GetCooldown(ctx, store.GetCooldownParams{Runtime: runtime, AccountRef: id, Now: now})
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("reading the cooldown of account %s: %w", id, err)
		}

		served, err := availableModels(ctx, q, runtime, id, now, serves)
		if err != nil {
			return err
		}
		if ended.Models, err = endModelWaits(ctx, q, now, readAt.UnixMilli(), served); err != nil {
			return err
		}

		// A wait ended before, by the model's answer or its time, leaves the Tasks it held waiting for their own
		// times: the account's freed time lets them go too (placement.freedSince).
		if ended.Tasks, err = tasksHeldOn(ctx, q, now, readAt.UnixMilli(), served); err != nil {
			return err
		}

		if len(ended.Models) == 0 && len(ended.Tasks) == 0 {
			return nil
		}

		if err := q.MarkAccountFreed(ctx, store.MarkAccountFreedParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, ID: id,
		}); err != nil {
			return fmt.Errorf("recording that account %s serves again: %w", id, err)
		}

		return nil
	})

	return ended, err
}

// tasksHeldOn is the ready Tasks a rate limit of the gateway, met before a moment, still holds on a model served
// serves.
func tasksHeldOn(ctx context.Context, q *store.Queries, now, before int64, served modelsServed) ([]string, error) {
	held, err := q.ListGatewayTasksHeld(ctx, store.ListGatewayTasksHeldParams{
		AccountRef: profilestore.GatewayAccountRef, Before: sql.NullInt64{Int64: before, Valid: true},
		Now: sql.NullInt64{Int64: now, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("reading the tasks the gateway's limits hold: %w", err)
	}

	var tasks []string

	for _, h := range held {
		ok, err := served.by(ctx, h.Model.String)
		if err != nil {
			return nil, err
		}

		if ok {
			tasks = append(tasks, h.TaskID)
		}
	}

	return tasks, nil
}

// AccountServed records that an account served a model the gateway had written as resting on every account, whose
// answer ended that wait (modelgateway.WithModelServed): the account is able to serve again from now, so the Tasks the
// same wait held see it stale (placement.freedSince), as CLIProxyAPI clears an auth's cooldown on its first success
// (sdk/cliproxy/auth/conductor_cooldown.go, clearAuthStateOnSuccess; issue #2401). An account not in use is left.
func (s *Service) AccountServed(ctx context.Context, id string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		acct, err := q.GetAccount(ctx, id)
		if err != nil {
			return notFound(err, "account", id)
		}

		if AccountStatus(acct.Status) != AccountActive {
			return nil
		}

		if err := q.MarkAccountFreed(ctx, store.MarkAccountFreedParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, ID: id,
		}); err != nil {
			return fmt.Errorf("recording that account %s serves again: %w", id, err)
		}

		return nil
	})
}

// endModelWaits ends the waits still to come that were found before a moment, for the models served serves, and
// returns those models, one for each route.
func endModelWaits(ctx context.Context, q *store.Queries, now, before int64, served modelsServed) ([]string, error) {
	facts, err := q.ListGatewayModelCoolingBefore(ctx, store.ListGatewayModelCoolingBeforeParams{
		Now: now, Before: before,
	})
	if err != nil {
		return nil, fmt.Errorf("reading the gateway's waits: %w", err)
	}

	var models []string

	for _, fact := range facts {
		ok, err := served.by(ctx, fact.Model)
		if err != nil {
			return nil, err
		}

		if !ok {
			continue
		}

		if _, err := q.DeleteGatewayModelCoolingBefore(ctx, store.DeleteGatewayModelCoolingBeforeParams{
			Route: fact.Route, Model: fact.Model, Before: before,
		}); err != nil {
			return nil, fmt.Errorf("ending the gateway's wait for %s: %w", fact.Model, err)
		}

		models = append(models, fact.Model)
	}

	return models, nil
}

// modelsServed says whether an account serves a gateway model: one of the model's targets is on a provider of the
// account's subscription (profilestore.SubscriptionRuntime) and the account serves the target's model. A model of the gateway's
// table has its targets there; any other name is "<provider>/<model>", a subscription's own model (modelgateway
// subscriptionModel).
type modelsServed struct {
	q       *store.Queries
	runtime string
	serves  func(upstream string) bool
	known   map[string]bool
}

// availableModels checks the active group rests in the same transaction that releases the waits.
func availableModels(ctx context.Context, q *store.Queries, runtime, id string, now int64,
	serves func(string) bool,
) (modelsServed, error) {
	served := modelsServed{q: q, runtime: runtime, serves: serves, known: map[string]bool{}}
	if runtime != "antigravity" {
		return served, nil
	}

	var resting map[agyquota.Group]bool
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		_, err := q.GetGroupCooldown(ctx, store.GetGroupCooldownParams{
			Runtime: runtime, AccountRef: id, QuotaGroup: string(group), Now: now,
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return modelsServed{}, fmt.Errorf("reading the %s cooldown of account %s: %w", group, id, err)
		}
		if resting == nil {
			resting = map[agyquota.Group]bool{agyquota.All: true}
		}
		resting[group] = true
	}

	served.serves = func(model string) bool {
		return !resting[agyquota.ForModel(model)] && serves(model)
	}

	return served, nil
}

func (m modelsServed) by(ctx context.Context, model string) (bool, error) {
	if ok, seen := m.known[model]; seen {
		return ok, nil
	}

	ok, err := m.find(ctx, model)
	if err != nil {
		return false, err
	}

	m.known[model] = ok

	return ok, nil
}

func (m modelsServed) find(ctx context.Context, model string) (bool, error) {
	if model == "" {
		return false, nil
	}

	inTable, err := m.q.GatewayModelExists(ctx, model)
	if err != nil {
		return false, fmt.Errorf("reading gateway model %s: %w", model, err)
	}

	if inTable > 0 {
		targets, err := m.q.ListGatewayModelTargetKinds(ctx, model)
		if err != nil {
			return false, fmt.Errorf("reading the targets of gateway model %s: %w", model, err)
		}

		for _, t := range targets {
			if rt, ok := profilestore.SubscriptionRuntime(t.Kind); ok && rt == m.runtime && m.serves(t.UpstreamModel) {
				return true, nil
			}
		}

		return false, nil
	}

	provider, upstream, found := strings.Cut(model, "/")
	if !found || upstream == "" {
		return false, nil
	}

	p, err := m.q.GetProvider(ctx, provider)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading provider %s: %w", provider, err)
	}

	rt, ok := profilestore.SubscriptionRuntime(p.Kind)

	return ok && rt == m.runtime && m.serves(upstream), nil
}
