package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The role routing is profilestore's (issue #1241); what stays here is how a
// Task takes it: the vendor a review must differ from, the chain a Task runs
// down and the entry a Dispatch runs.

func taskAuthor(ctx context.Context, q *store.Queries, run store.Run, nt NewTask) (string, error) {
	if nt.Profile != "reviewer" || nt.ReviewOf == "" {
		if nt.ReviewOf != "" {
			return "", fmt.Errorf("%w: review_of is only for a reviewer Task", ErrInvalid)
		}
		return "", nil
	}
	author, err := q.GetTask(ctx, nt.ReviewOf)
	if err != nil {
		return "", notFound(err, "task", nt.ReviewOf)
	}
	if author.RunID != run.ID || TaskStatus(author.Status) != TaskSucceeded {
		return "", fmt.Errorf("%w: review_of must name a succeeded Task of this Run", ErrInvalid)
	}
	last, err := q.LastDispatchOfTask(ctx, author.ID)
	if err != nil {
		return "", notFound(err, "author dispatch", author.ID)
	}
	conv, err := q.GetConversation(ctx, last.ConversationID)
	if err != nil {
		return "", notFound(err, "conversation", last.ConversationID)
	}
	vendor, err := authorVendor(ctx, q, last, conv)
	if err != nil {
		return "", err
	}
	if vendor == "" {
		return "", fmt.Errorf("%w: cannot identify the vendor of author Task %s", ErrInvalid, author.ID)
	}
	return vendor, nil
}

// authorVendor is the vendor of what an author's Dispatch wrote. A combo's name says nothing of its models (issue
// #2917): its vendor is that of the targets that answered the Dispatch, read even after the combo is deleted, else,
// with no usage row left, of the targets it has; VendorMixed when they are of several.
func authorVendor(ctx context.Context, q *store.Queries, d store.Dispatch, conv store.Conversation,
) (string, error) {
	entry, err := dispatchEntry(ctx, q, d, conv)
	if err != nil {
		return "", err
	}
	vendors, err := answeredVendors(ctx, q, d, conv, entry)
	if err != nil {
		return "", err
	}
	if len(vendors) == 0 {
		vendors, err = profilestore.ComboVendorsTx(ctx, q, entry)
		if err != nil {
			return "", err
		}
	}
	switch len(vendors) {
	case 0:
		return dispatchVendor(ctx, q, d)
	case 1:
		return vendors[0], nil
	}
	return profilestore.VendorMixed, nil
}

// answeredVendors are the vendors of the targets that answered a Dispatch whose model the gateway's table routes, each
// once; none for any other model, or once its usage rows are purged.
func answeredVendors(ctx context.Context, q *store.Queries, d store.Dispatch, conv store.Conversation,
	entry profilestore.RoleEntry,
) ([]string, error) {
	routed, err := profilestore.GatewayRoutedTx(ctx, q, entry)
	if err != nil || !routed {
		return nil, err
	}
	answered, err := q.AnsweredTargetsOfDispatch(ctx, store.AnsweredTargetsOfDispatchParams{
		DispatchID: d.ID, Model: d.Model.String,
	})
	if err != nil {
		return nil, fmt.Errorf("reading what answered %s: %w", d.ID, err)
	}
	var vendors []string
	for _, a := range answered {
		if v := profilestore.ModelVendor(conv.Runtime, a.Provider+"/"+a.UpstreamModel); !slices.Contains(vendors, v) {
			vendors = append(vendors, v)
		}
	}
	return vendors, nil
}

// dispatchEntry is the runtime, provider and model a Dispatch ran: its chain's entry, else the model its Task names,
// else its profile's; no provider when none of them says one.
func dispatchEntry(ctx context.Context, q *store.Queries, d store.Dispatch, conv store.Conversation,
) (profilestore.RoleEntry, error) {
	if entry, ok := dispatchRoleEntry(d); ok {
		return entry, nil
	}
	entry := profilestore.RoleEntry{Runtime: conv.Runtime, Model: d.Model.String}
	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return entry, notFound(err, "task", d.TaskID)
	}
	if task.Model.Valid {
		provider, model, err := profilestore.ModelRef(task.Model.String)
		if err != nil {
			return entry, err
		}
		entry.Provider, entry.Model = provider, model
		return entry, nil
	}
	if !d.ProfileVersionID.Valid {
		return entry, nil
	}
	version, err := q.GetProfileVersion(ctx, d.ProfileVersionID.String)
	if err != nil {
		return entry, notFound(err, "profile version", d.ProfileVersionID.String)
	}
	if version.Provider.Valid && version.Model.Valid {
		entry.Provider, entry.Model = version.Provider.String, version.Model.String
	}
	return entry, nil
}

// roleRouted says whether a Task of the profile version runs down its role's chain, the role routing's (issue
// #1241), rather than its profile's own model and fallbacks (issue #1336): a role profile's Task, and a review_of,
// whose reviewer must differ from its author's vendor. It is where the chain came from, kept apart from where in it
// the Task is, so a profile with fallbacks stays a writer on every model of its chain. The version and the Task's
// author vendor never change, so a later Dispatch of the Task finds the same answer.
func roleRouted(version store.ProfileVersion, task store.Task) bool {
	return version.Runtime == profilestore.RoleRuntime || task.AuthorVendor != ""
}

// strictRuntime says whether a Task runs on the runtime it names and nothing else. One that names a model does not: the
// model is the first entry of its chain, which it goes down like any other (issue #2895; owner, 2026-12-23), as
// OpenClaw's Cron payload.model is tried before the configured fallbacks (docs/concepts/model-failover.md:92).
func strictRuntime(task store.Task) bool { return task.Runtime.Valid && !task.Model.Valid }

// chosenRoleChain is a role's chain for the Task: without its author's vendor, on the runtime it names, and after the
// model it names. It fails when that model is not served; the Task goes on without it by taskRoleChain.
func chosenRoleChain(ctx context.Context, q *store.Queries, task store.Task) ([]profilestore.RoleEntry, error) {
	chain, err := roleChainWithoutPin(ctx, q, task)
	if err != nil || !task.Model.Valid {
		return chain, err
	}
	provider, model, err := profilestore.ModelRef(task.Model.String)
	if err != nil {
		return nil, err
	}
	if task.Profile == "reviewer" {
		vendor, err := profilestore.ReviewerEntryVendorTx(ctx, q,
			profilestore.RoleEntry{Runtime: task.Runtime.String, Provider: provider, Model: model})
		if err != nil {
			return nil, err
		}
		if vendor == "" || vendor == task.AuthorVendor {
			return nil, fmt.Errorf("%w: the reviewer needs a model from another vendor", ErrInvalid)
		}
	}
	runtime, err := modelRuntime(ctx, q, task, chain, provider, model)
	if err != nil {
		return nil, err
	}
	return pinFirst(profilestore.RoleEntry{Runtime: runtime, Provider: provider, Model: model}, chain), nil
}

// taskRoleChain is chosenRoleChain for a Task that exists: when the model it names is served no more, the rest of the
// chain.
func taskRoleChain(ctx context.Context, q *store.Queries, task store.Task) ([]profilestore.RoleEntry, error) {
	chain, err := chosenRoleChain(ctx, q, task)
	if !task.Model.Valid || !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrNotFound) {
		return chain, err
	}
	rest, restErr := roleChainWithoutPin(ctx, q, task)
	if restErr != nil {
		return nil, restErr
	}
	rest = slices.DeleteFunc(rest, func(e profilestore.RoleEntry) bool { return namesEntry(task, e) })
	if len(rest) == 0 {
		return nil, err
	}
	return rest, nil
}

// pinFirst is the chain with the model a Task names first, and once.
func pinFirst(pin profilestore.RoleEntry, chain []profilestore.RoleEntry) []profilestore.RoleEntry {
	rest := slices.DeleteFunc(slices.Clone(chain), func(e profilestore.RoleEntry) bool { return e == pin })
	return append([]profilestore.RoleEntry{pin}, rest...)
}

// namesEntry reports whether an entry runs the model the Task names.
func namesEntry(task store.Task, e profilestore.RoleEntry) bool {
	provider, model, err := profilestore.ModelRef(task.Model.String)
	return task.Model.Valid && err == nil && e.Provider == provider && e.Model == model
}

func roleChainWithoutPin(ctx context.Context, q *store.Queries, task store.Task) ([]profilestore.RoleEntry, error) {
	chain, err := profilestore.RoleChainTx(ctx, q, task.Profile, task.Kind)
	if err != nil {
		return nil, err
	}
	vendors, err := entryVendors(ctx, q, chain)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(chain, func(entry profilestore.RoleEntry) bool {
		return task.Profile == "reviewer" && task.AuthorVendor != "" &&
			vendors[entry] == task.AuthorVendor ||
			strictRuntime(task) && entry.Runtime != task.Runtime.String ||
			task.ReadOnly == 1 && !readOnlyRuntime(entry.Runtime)
	}), nil
}

// readOnlyRuntime says whether a runtime's node can enforce the untrusted-PR deny list and keep edit tools off, as a
// fork's review on a public repository needs (issues #2262, #2477; nodeproto.Offer.ReadOnly): Claude Code via
// --disallowedTools, Codex via CODEX_HOME/rules/default.rules and hooks.json.
func readOnlyRuntime(runtime string) bool { return runtime == "claude" || runtime == "codex" }

var routingKinds = []string{"broad", "narrow", "quick"}

// modelRuntime picks the runtime for a role-routed Task that names a model (issue #1844): its explicit runtime when
// given, else the runtime the role routing pairs with that provider and model (the Task's own chain first, then the
// rest of the role routing), falling back to the chain's first runtime that CheckModelTx accepts for that model.
func modelRuntime(ctx context.Context, q *store.Queries, task store.Task, chain []profilestore.RoleEntry,
	provider, model string,
) (string, error) {
	if rt := task.Runtime.String; rt != "" {
		if _, err := profilestore.CheckModelTx(ctx, q, rt, provider, model, task.Effort.String); err != nil {
			return "", err
		}
		return rt, nil
	}
	if provider != "" && model != "" {
		rt := pairedRuntime(chain, provider, model)
		if rt == "" {
			var err error
			rt, err = routingPairedRuntime(ctx, q, task.Profile, task.Kind, provider, model)
			if err != nil {
				return "", err
			}
		}
		if rt != "" {
			if _, err := profilestore.CheckModelTx(ctx, q, rt, provider, model, task.Effort.String); err != nil {
				return "", err
			}
			return rt, nil
		}
	}
	var firstErr error
	tried := make(map[string]bool, len(chain))
	for _, entry := range chain {
		if tried[entry.Runtime] {
			continue
		}
		tried[entry.Runtime] = true
		_, err := profilestore.CheckModelTx(ctx, q, entry.Runtime, provider, model, task.Effort.String)
		if err == nil {
			return entry.Runtime, nil
		}
		if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrNotFound) {
			return "", err
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return "", firstErr
	}
	if _, err := profilestore.CheckModelTx(ctx, q, "", provider, model, task.Effort.String); err != nil {
		return "", err
	}
	return "", nil
}

func pairedRuntime(chain []profilestore.RoleEntry, provider, model string) string {
	for _, entry := range chain {
		if entry.Provider == provider && entry.Model == model {
			return entry.Runtime
		}
	}
	return ""
}

// routingPairedRuntime finds the runtime paired with provider/model elsewhere in the role routing when the Task's own
// chain does not name it: other kinds of the same role first, then the remaining roles.
func routingPairedRuntime(ctx context.Context, q *store.Queries, role, kind, provider, model string) (string, error) {
	roles := append([]string{role}, profilestore.Roles...)
	seenRole := make(map[string]bool, len(roles))
	for _, r := range roles {
		if seenRole[r] {
			continue
		}
		seenRole[r] = true
		for _, k := range routingKinds {
			if r == role && k == kind {
				continue
			}
			other, err := profilestore.RoleChainTx(ctx, q, r, k)
			if err != nil {
				return "", err
			}
			if rt := pairedRuntime(other, provider, model); rt != "" {
				return rt, nil
			}
		}
	}
	return "", nil
}

func resolveRoleEntry(ctx context.Context, q *store.Queries, version store.ProfileVersion, task store.Task,
	chain []profilestore.RoleEntry, index int,
) (resolved, error) {
	entry := chain[index]
	// The effort comes from where the chain came from: a role's routing, the entry's own or its role's default (issue
	// #2155), or a profile's own (issue #1336). A Task that names its own still overrides it. Effort normalization
	// applies only to role-routed Tasks (issue #2188), as oh-my-opencode normalizes a rung's reasoning to what the
	// model supports (docs/guide/agent-model-matching.md:279); outside profiles with fallbacks keep their requested
	// effort just like outside profiles without fallbacks.
	effort := or(task.Effort.String, version.Effort.String)
	if roleRouted(version, task) {
		if task.Effort.String == "" {
			var err error
			if effort, err = profilestore.RoleEntryEffortTx(ctx, q, task.Profile, task.Kind, entry); err != nil {
				return resolved{}, err
			}
		}

		var err error
		if effort, err = profilestore.EntryEffortTx(ctx, q, entry, effort); err != nil {
			return resolved{}, err
		}

		if err := profilestore.CheckRoleEntryTx(ctx, q, entry, effort); err != nil {
			return resolved{}, err
		}
	} else if _, err := profilestore.CheckModelTx(ctx, q, entry.Runtime, entry.Provider, entry.Model, effort); err != nil {
		if errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) {
			return resolved{}, fmt.Errorf("%w: %s/%s: %w", profilestore.ErrRoleEntry, entry.Provider, entry.Model, err)
		}

		return resolved{}, err
	}
	version.Runtime, version.Provider, version.Model, version.Effort = entry.Runtime,
		nullString(entry.Provider), nullString(entry.Model), nullString(effort)
	r, err := resolveVersion(ctx, q, store.Task{}, version)
	r.chain, r.chainIndex = chain, index
	r.routing, r.routingAt = chain, index
	r.role, r.kind = task.Profile, task.Kind
	return r, err
}

// resolveFirstRoleEntry resolves the first served entry of chain from start, skipping entries whose model is no
// longer served (profilestore.ErrRoleEntry) so a retired primary advances to a served backup (issue #1715; OmniRoute
// open-sse/services/combo/executeTargetGates.ts:373-405, OpenClaw docs/concepts/model-failover.md:16-18). When every
// entry is unavailable, it returns the first entry's error.
func resolveFirstRoleEntry(ctx context.Context, q *store.Queries, version store.ProfileVersion, task store.Task,
	chain []profilestore.RoleEntry, start int,
) (resolved, error) {
	var firstErr error
	for index := start; index < len(chain); index++ {
		r, err := resolveRoleEntry(ctx, q, version, task, chain, index)
		if !errors.Is(err, profilestore.ErrRoleEntry) {
			return r, err
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return resolved{}, firstErr
}

// resolveRoleStart resolves where a Task starts its role's chain: the first entry, or, for a Task that names its model,
// the first one served, as its model may be offered no more since it was made (issue #2895).
func resolveRoleStart(ctx context.Context, q *store.Queries, version store.ProfileVersion, task store.Task,
	chain []profilestore.RoleEntry,
) (resolved, error) {
	if task.Model.Valid {
		return resolveFirstRoleEntry(ctx, q, version, task, chain, 0)
	}
	return resolveRoleEntry(ctx, q, version, task, chain, 0)
}

// currentChain is the chain a Task that ran down one takes now (issue #1446): its role's routing as it is now, without
// its author's vendor and after the model the Task names (taskRoleChain), or its profile's current fallbacks. version
// is the profile version its last Dispatch ran; the one returned is what the chain's entries run with: that version
// for a role, whose routing is apart from its versions, and the profile's current one for a profile's chain, which
// is part of the version. 9router reads the combo for each request (src/sse/handlers/chat.js:110, 5ae63d2); OpenClaw
// builds a run's candidates from the config it is given (src/agents/model-fallback-runner.ts, e0cdb71ce).
func currentChain(ctx context.Context, q *store.Queries, task store.Task, version store.ProfileVersion,
) ([]profilestore.RoleEntry, store.ProfileVersion, error) {
	if roleRouted(version, task) {
		chain, err := taskRoleChain(ctx, q, task)
		return chain, version, err
	}
	v, err := q.CurrentProfileVersion(ctx, task.Profile)
	if err != nil {
		return nil, version, notFound(err, "profile", task.Profile)
	}
	return profileChain(v, task), v, nil
}

// entryIndex is where an entry is in a chain, found by what it is, not by a stored place, as omp finds the current
// model by its name in the chain it builds now (retry-fallback-chains.ts findRetryFallbackCandidates, c1d4e56d48);
// -1 when the chain has it no more.
func entryIndex(chain []profilestore.RoleEntry, entry profilestore.RoleEntry) int {
	return slices.Index(chain, entry)
}

// keepsItsModel reports whether a Task stays on the model of its last Dispatch whatever the routing says now (issue
// #1446): its open Conversation was worked on by a model, the test going back up a chain uses (ConversationAnswered,
// #1424), or is under an account on a node, which the gateway does not see. open says whether it has one.
func keepsItsModel(ctx context.Context, q *store.Queries, taskID string) (keep, open bool, err error) {
	conv, open, err := openConversation(ctx, q, taskID)
	if err != nil || !open {
		return false, open, err
	}
	if conv.AccountRef != profilestore.GatewayAccountRef {
		return true, true, nil
	}
	answered, err := q.ConversationAnswered(ctx, conv.ID)
	if err != nil {
		return false, true, fmt.Errorf("reading whether conversation %s was answered: %w", conv.ID, err)
	}
	return answered, true, nil
}

// resolveChained is what a Task whose last Dispatch ran down a chain runs with next (issue #1446). One that keeps its
// model (keepsItsModel) runs its last entry again, and records the chain it is in now, or its stored chain when the
// routing has its model no more; its hand-off takes the routing as it is now. One that waits with no answer is placed
// as the routing is now, from its entry found by what it is; from the chain's first entry when it is not there or its
// model is no longer offered, as omp's findRetryFallbackCandidates returns the whole chain when the model is not in
// it. A Task with no entry left waits with the reason, as a new Task does; a profile with no fallbacks now runs its
// model, as a new Task of it does.
func resolveChained(ctx context.Context, q *store.Queries, task store.Task, last store.Dispatch) (resolved, error) {
	stored, err := dispatchRoleChain(last)
	if err != nil {
		return resolved{}, err
	}
	version, err := q.GetProfileVersion(ctx, last.ProfileVersionID.String)
	if err != nil {
		return resolved{}, notFound(err, "profile version", last.ProfileVersionID.String)
	}
	index := int(last.ChainEntry.Int64) - 1
	keep, open, err := keepsItsModel(ctx, q, task.ID)
	if err != nil {
		return resolved{}, err
	}
	if !keep {
		// A Task for which a request to a service was approved is not moved by the routing either: what its worker
		// did outside the worktree could be done twice, the rule a hand-off keeps (mayHandOff, issue #187). It keeps
		// its entry, as before the routing changed, on every path: removed, moved, no longer offered, none left.
		may, err := handoffWithoutApprovedWrites(ctx, q, task.ID)
		if err != nil {
			return resolved{}, err
		}
		keep = !may
	}
	current, currentVersion, err := currentChain(ctx, q, task, version)
	switch {
	case err != nil && !keep:
		return resolved{}, err
	case err != nil:
		// A Task that keeps its model keeps the chain it had when the routing cannot be read, as Hermes keeps its last
		// good fallback chain when reading its config fails (gateway/run_config_loaders.py _refresh_fallback_model,
		// e93b3da9a8).
		current = stored
	}
	at := entryIndex(current, stored[index])
	if FailureClass(last.FailureClass.String) == FailurePolicyRefusal {
		r, ok, err := resolveRefusalFallback(ctx, q, task, last, stored, current, currentVersion, at, open)
		if err != nil {
			return resolved{}, err
		}
		if ok {
			return r, nil
		}
	}
	if FailureClass(last.FailureClass.String) == FailureWorkerError {
		r, ok, _, err := resolveWorkerErrorFallback(ctx, q, task, last, stored, current, currentVersion, at, open)
		if err != nil {
			return resolved{}, err
		}
		if ok {
			return r, nil
		}
	}
	rateLimited := FailureClass(last.FailureClass.String) == FailureRateLimited

	if keep {
		r, err := resolveRoleEntry(ctx, q, version, task, stored, index)
		if err != nil {
			return r, err
		}
		if at >= 0 {
			r.chain, r.chainIndex = current, at
		}
		r.routing, r.routingAt, r.stored = current, at, stored
		r.fallbackFor, r.fallbackUntil = last.FallbackFor.String, last.FallbackUntil.Int64
		if rateLimited {
			r.gatewayUntil, r.gatewayObserved = last.ResetsAt.Int64, last.SettledAt.Int64
			r.rateLimitExhausted, r.rateLimitTriedAccounts, err = entryRateLimitState(ctx, q, last, stored[index])
			if err != nil {
				return resolved{}, err
			}
		}
		return r, nil
	}

	var r resolved
	switch {
	case len(current) == 0 && roleRouted(version, task):
		return resolved{}, fmt.Errorf("%w: no entry for %s/%s matches the Task", profilestore.ErrRoleEntry,
			task.Profile, task.Kind)
	case len(current) == 0:
		r, err = resolveNew(ctx, q, task, currentVersion)
	default:
		if roleRouted(version, task) {
			r, err = resolveRoleEntry(ctx, q, currentVersion, task, current, max(at, 0))
			if errors.Is(err, profilestore.ErrRoleEntry) {
				at = -1
				r, err = resolveRoleStart(ctx, q, currentVersion, task, current)
			}
		} else {
			if at > 0 {
				r, err = resolveRoleEntry(ctx, q, currentVersion, task, current, at)
			}
			if at <= 0 || errors.Is(err, profilestore.ErrRoleEntry) {
				if at > 0 {
					at = -1
				}
				r, err = resolveFirstRoleEntry(ctx, q, currentVersion, task, current, 0)
			}
		}
	}
	if err != nil {
		return r, err
	}
	r.stored = stored
	r.fresh = len(r.chain) > 0 && entryIndex(stored, r.chain[r.chainIndex]) < 0
	r.moved = at < 0 || r.runtime != stored[index].Runtime || r.model != last.Model.String
	if r.moved {
		r.handoff = open && last.Handoff == 1
		return r, nil
	}
	if r.chainIndex > 0 {
		r.fallbackFor, r.fallbackUntil = last.FallbackFor.String, last.FallbackUntil.Int64
	}
	if rateLimited {
		r.gatewayUntil, r.gatewayObserved = last.ResetsAt.Int64, last.SettledAt.Int64
		r.rateLimitExhausted, r.rateLimitTriedAccounts, err = entryRateLimitState(ctx, q, last, stored[index])
		if err != nil {
			return resolved{}, err
		}
	}
	return r, nil
}

// recordedEntry is an entry of the chain a Dispatch records. Vendor is set on the one it runs: a combo's vendor is its
// first target's, which the owner may change after (issue #2872); nil on the others and on a Dispatch made before.
type recordedEntry struct {
	profilestore.RoleEntry

	Vendor *string `json:"vendor,omitempty"`
}

// recordedChain is the chain as a Dispatch that runs its entry at index records it.
func recordedChain(ctx context.Context, q *store.Queries, chain []profilestore.RoleEntry, index int) (string, error) {
	vendor, err := profilestore.EntryVendorTx(ctx, q, chain[index])
	if err != nil {
		return "", err
	}
	recorded := make([]recordedEntry, len(chain))
	for i, e := range chain {
		recorded[i].RoleEntry = e
	}
	recorded[index].Vendor = &vendor
	raw, err := json.Marshal(recorded)
	return string(raw), err
}

func dispatchRoleChain(last store.Dispatch) ([]profilestore.RoleEntry, error) {
	recorded, err := dispatchRecordedChain(last)
	if err != nil {
		return nil, err
	}
	chain := make([]profilestore.RoleEntry, len(recorded))
	for i, e := range recorded {
		chain[i] = e.RoleEntry
	}
	return chain, nil
}

func dispatchRecordedChain(last store.Dispatch) ([]recordedEntry, error) {
	var chain []recordedEntry
	if err := json.Unmarshal([]byte(last.RoleChain), &chain); err != nil {
		return nil, fmt.Errorf("decoding dispatch %s chain: %w", last.ID, err)
	}
	if !last.ChainEntry.Valid || last.ChainEntry.Int64 < 1 || last.ChainEntry.Int64 > int64(len(chain)) {
		return nil, fmt.Errorf("dispatch %s has no valid chain entry", last.ID)
	}
	return chain, nil
}
