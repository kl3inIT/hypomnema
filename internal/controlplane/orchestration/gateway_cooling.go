package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func gatewayRoute(ctx context.Context, q *store.Queries, runtime, model string) (string, error) {
	switch runtime {
	case "codex":
		return "/v1/responses", nil
	case "claude":
		return "/v1/messages", nil
	case "omp":
		wire, err := profilestore.ModelAPITx(ctx, q, profilestore.GatewayAccountRef, model)
		if err != nil {
			return "", err
		}
		switch wire {
		case "openai-responses":
			return "/v1/responses", nil
		case "anthropic-messages":
			return "/v1/messages", nil
		}
	}
	return "/v1/chat/completions", nil
}

func gatewayReset(
	ctx context.Context, q *store.Queries, now int64, d store.Dispatch, conv store.Conversation,
) (resetAt *time.Time, words string, known bool, err error) {
	route, err := gatewayRoute(ctx, q, conv.Runtime, d.Model.String)
	if err != nil {
		return nil, "", false, err
	}
	fact, err := q.GetGatewayModelCooling(ctx, store.GetGatewayModelCoolingParams{
		Route: route, Model: d.Model.String,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, fmt.Errorf("reading cooldown of gateway model %s: %w", d.Model.String, err)
	}

	until := now + RateLimitCooldown.Milliseconds()
	known = err == nil && (fact.ResetsAt > now || fact.ObservedAt >= max(d.CreatedAt, d.StartedAt.Int64))
	if known {
		until = fact.ResetsAt
	}
	reset := time.UnixMilli(until)

	return &reset, fact.Reason, known, nil
}

// storedWait is a time until which no account served a model, when that was found (issue #1424), and why in the
// provider's words or the gateway's (issue #2895).
type storedWait struct {
	until, observed int64
	words           string
}

// gatewayCoolingUntil is until when a Task waits for the gateway's model: the time the gateway stored for the model
// and the reset of the Task's last rate-limited Dispatch, 0 when it need not wait.
//
// A stored wait says that every account that could serve the model rested when it was found. One that an account of
// the model's runtime became able to serve after (freedSince) is stale: the accounts there are now decide, as 9router
// works out a wait only from the current connections when none is free (src/sse/services/auth.js:87-125, 5ae63d2),
// and sub2api rebuilds its scheduling view when an account is made, given new credentials, made schedulable again or
// its rate limit cleared (backend/internal/repository/account_repo.go Create, UpdateCredentials, SetSchedulable,
// ClearRateLimit enqueue account_changed). Which of our events count is inference: freed_at's.
//
// A stale wait lets one Task through at a time: while a Dispatch of the model made after the wait was found has no
// answer yet, the others keep waiting, so that accounts added do not start every waiting Task at once against a
// gateway that may still refuse (litellm's breaker admits one probe while half-open and closes on its success,
// litellm/rust/crates/circuit-breaker/src/breaker.rs:72-124 at 5e1ad1b). Its answer ends it: a model's answer lets
// every Task go, the gateway's 429 writes the wait again with a later time found.
func (p *placement) gatewayCoolingUntil(r resolved) int64 {
	if !r.gateway {
		return 0
	}
	var until, staleUntil, staleSince int64
	for _, wait := range []storedWait{
		{until: r.gatewayUntil, observed: r.gatewayObserved}, p.gatewayCooling[[2]string{r.gatewayRoute, r.model}],
	} {
		switch {
		case wait.until <= p.now:
		case p.freedSince(r, wait.observed):
			staleUntil, staleSince = max(staleUntil, wait.until), max(staleSince, wait.observed)
		default:
			until = max(until, wait.until)
		}
	}
	if until == 0 && staleUntil != 0 && !p.mayAsk(r.model, staleSince) {
		return staleUntil
	}
	return until
}

// freedSince reports whether an account of a runtime the gateway serves a model under became able to serve after
// a moment (freed_at: added, signed in again, enabled, or its rest ended early) and can now: active, kept on the
// control plane, not resting, not waiting to be verified. One still resting stays resting. Whether its vendor's
// list has the model, or its sign-in is still accepted, only the gateway knows: the Task that asks finds out.
func (p *placement) freedSince(r resolved, at int64) bool {
	targets := r.freedBy()
	if len(targets) == 0 {
		return false
	}
	return slices.ContainsFunc(p.accounts, func(a store.Account) bool {
		if AccountStatus(a.Status) != AccountActive || runsOnNode(a) ||
			!a.FreedAt.Valid || a.FreedAt.Int64 <= at || a.VerifyAskedAt.Valid {
			return false
		}
		return slices.ContainsFunc(targets, func(t profilestore.ComboTarget) bool {
			if t.Runtime != a.Runtime {
				return false
			}
			_, _, _, resting := p.accountCoolingFor(a.Runtime, a.ID, t.UpstreamModel)
			return !resting
		})
	})
}

// freedBy are the subscription runtimes and upstream models whose accounts, freed early, end a wait of the entry's
// model: its subscription's, or every target's of a combo (issue #2868, #3052), so that a combo's wait ends as a
// subscription model's does (#1424) while preserving per-group cooldown isolation. The combo still needs none of them
// to be placed (gatewayHasAccount): a target such as OpenCode Free has no account.
func (r resolved) freedBy() []profilestore.ComboTarget {
	if r.accounts != "" {
		_, upstream, _ := strings.Cut(r.model, "/")
		return []profilestore.ComboTarget{{Runtime: r.accounts, UpstreamModel: upstream}}
	}
	return r.comboTargets
}

// mayAsk reports whether a Task may go past a stale wait of the gateway's model found at a moment: a model answered a
// Dispatch of it since, or none made since waits for its first answer.
func (p *placement) mayAsk(model string, since int64) bool {
	made, ok := p.unanswered[model]
	if !ok || made < since {
		return true
	}
	answered := p.lastAnswer(model)
	return answered != 0 && answered >= since
}

func gatewayCoolingReason(model string, until int64) string {
	return fmt.Sprintf("no account free for %s until %s", model, millis(until).Format(time.RFC3339))
}

// pinnedRuntimeWait is why a Task that names only its runtime waits for it (issue #2895).
const pinnedRuntimeWait = "the Task names this runtime, so no other runs it"

// waitCause is the lines that say why a Task waits for a model: the words the wait was found with, on one line, and
// that a Task which names only its runtime runs on nothing else.
func waitCause(task store.Task, name, words string) []string {
	var lines []string
	if words = OffReason(words); words != "" {
		lines = append(lines, name+": "+words)
	}
	if strictRuntime(task) {
		lines = append(lines, name+": "+pinnedRuntimeWait)
	}
	return lines
}

// causeOfWait is waitCause for the entry a Task waits on, from what this pass found.
func (p *placement) causeOfWait(ctx context.Context, q *store.Queries, task store.Task, r resolved,
) ([]string, error) {
	var words string
	if r.gateway {
		if wait := p.gatewayCooling[[2]string{r.gatewayRoute, r.model}]; wait.until > p.now {
			words = wait.words
		}
	} else if task.Runtime.Valid || task.Model.Valid {
		// The words the account of its Conversation was refused with, or, bound to none, the first resting account of
		// the entry it names. A Task that leaves its Conversation, moved to another entry or its account gone for good,
		// is bound to none.
		conv, open, err := openConversation(ctx, q, task.ID)
		if err != nil {
			return nil, err
		}
		bound := ""
		if open && !r.moved && conv.AccountRef != profilestore.GatewayAccountRef &&
			!p.accountGoneForGood(conv.Runtime, conv.AccountRef) {
			bound = conv.AccountRef
		}
		for _, a := range p.accounts {
			if !workerAccount(r.runtime, a) || bound != "" && a.ID != bound {
				continue
			}
			if _, _, reason, ok := p.accountCoolingFor(r.runtime, a.ID, r.model); ok {
				words = reason
				break
			}
		}
	}
	return waitCause(task, or(r.model, r.runtime), words), nil
}
