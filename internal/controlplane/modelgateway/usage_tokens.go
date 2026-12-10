package modelgateway

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"time"
)

// Token accounting by billing class (issue #2518): what each role's workers and each Bot spent as uncached input,
// cache writes for 5 minutes and for an hour, cache reads and output, which a vendor prices apart (claude-api
// harness-audit.md, "no token accounting by billing class"); and the size of the first request of each new Dispatch
// and chat, as the starting-cost query of docs/research/2026-12-09-starting-cost.md (issue #2497) measures it.

// TokenClasses are a group's tokens by billing class. Input + CacheRead + CacheWrite5m + CacheWrite1h is the prompt.
type TokenClasses struct {
	// Requests counts the requests with tokens; Reported those a worker's node reported (the native agy worker),
	// and Estimated those whose provider reported no tokens.
	Requests, Reported, Estimated                        int64
	Input, CacheWrite5m, CacheWrite1h, CacheRead, Output int64
	Reasoning, CostMicros, Unpriced                      int64
}

// RoleTokens are the tokens of a role's workers on a runtime and model.
type RoleTokens struct {
	Role, Runtime, Model string
	TokenClasses
}

// BotTokens are the tokens of a Bot's chats on a model.
type BotTokens struct {
	BotID, Bot, Model string
	TokenClasses
}

// FirstRequests are the prompt sizes of the first requests of a group's new Dispatches or chats. Unmeasured counts
// those without one: none sent yet, or only turns a worker's node reported, which are a turn's sum, not a request.
type FirstRequests struct {
	Role, Runtime, BotID, Bot, Model  string
	Measured, Unmeasured              int
	Median, P25, P75                  int64
	MedianCacheRead, MedianCacheWrite int64
}

// TokenAccounting is a period's token accounting.
type TokenAccounting struct {
	Since, Until            time.Time
	Roles                   []RoleTokens
	Bots                    []BotTokens
	FirstWorkers, FirstBots []FirstRequests
}

// TokenAccounting reports a period ending now, read from the request rows, which are kept 31 days.
func (s *Service) TokenAccounting(ctx context.Context, period string) (TokenAccounting, error) {
	p, ok := UsagePeriods[period]
	if !ok {
		return TokenAccounting{}, fmt.Errorf("%w: %s", ErrInvalid, periodsText)
	}

	if p.Ledger {
		return TokenAccounting{}, fmt.Errorf("%w: the requests are kept 31 days; the period is 24h, 7d or 30d", ErrInvalid)
	}

	now := s.clock.Now()
	since := now.Add(-p.Span)
	out := TokenAccounting{Since: since, Until: now}
	q := s.read()

	roles, err := q.TokenClassesByRole(ctx, since.UnixMilli())
	if err != nil {
		return TokenAccounting{}, fmt.Errorf("reading tokens by role: %w", err)
	}

	for _, r := range roles {
		out.Roles = append(out.Roles, RoleTokens{Role: r.Role, Runtime: r.Runtime, Model: r.Model, TokenClasses: TokenClasses{
			Requests: r.Requests, Reported: r.Reported, Estimated: r.Estimated, Input: r.Input,
			CacheWrite5m: r.CacheWrite5m, CacheWrite1h: r.CacheWrite1h, CacheRead: r.CacheRead, Output: r.Output,
			Reasoning: r.Reasoning, CostMicros: r.CostMicros, Unpriced: r.Unpriced,
		}})
	}

	bots, err := q.TokenClassesByBot(ctx, since.UnixMilli())
	if err != nil {
		return TokenAccounting{}, fmt.Errorf("reading tokens by Bot: %w", err)
	}

	for _, r := range bots {
		out.Bots = append(out.Bots, BotTokens{BotID: r.BotID, Bot: r.Bot, Model: r.Model, TokenClasses: TokenClasses{
			Requests: r.Requests, Reported: r.Reported, Estimated: r.Estimated, Input: r.Input,
			CacheWrite5m: r.CacheWrite5m, CacheWrite1h: r.CacheWrite1h, CacheRead: r.CacheRead, Output: r.Output,
			Reasoning: r.Reasoning, CostMicros: r.CostMicros, Unpriced: r.Unpriced,
		}})
	}

	dispatches, err := q.FirstRequestsOfDispatches(ctx, since.UnixMilli())
	if err != nil {
		return TokenAccounting{}, fmt.Errorf("reading the first requests of Dispatches: %w", err)
	}

	workers := firstRequestGroups{}
	for _, r := range dispatches {
		workers.add(FirstRequests{Role: r.Role, Runtime: r.Runtime, Model: r.Model},
			r.PromptTokens, r.CachedTokens, r.CacheWriteTokens)
	}

	out.FirstWorkers = workers.list()

	chats, err := q.FirstRequestsOfChats(ctx, since.UnixMilli())
	if err != nil {
		return TokenAccounting{}, fmt.Errorf("reading the first requests of chats: %w", err)
	}

	byBot := firstRequestGroups{}
	for _, r := range chats {
		byBot.add(FirstRequests{BotID: r.BotID, Bot: r.Bot, Model: r.Model},
			r.PromptTokens, r.CachedTokens, r.CacheWriteTokens)
	}

	out.FirstBots = byBot.list()

	return out, nil
}

type firstRequestSamples struct {
	group                   FirstRequests
	prompt, cached, written []int64
}

// firstRequestGroups gathers each group's first requests, keyed by its identity.
type firstRequestGroups map[FirstRequests]*firstRequestSamples

func (g firstRequestGroups) add(key FirstRequests, prompt, cached, written sql.NullInt64) {
	s := g[key]
	if s == nil {
		s = &firstRequestSamples{group: key}
		g[key] = s
	}

	if !prompt.Valid {
		s.group.Unmeasured++

		return
	}

	s.prompt = append(s.prompt, prompt.Int64)
	s.cached = append(s.cached, cached.Int64)
	s.written = append(s.written, written.Int64)
}

func (g firstRequestGroups) list() []FirstRequests {
	out := make([]FirstRequests, 0, len(g))

	for _, s := range g {
		r := s.group
		r.Measured = len(s.prompt)

		if r.Measured > 0 {
			r.Median, r.P25, r.P75 = median(s.prompt), quartile(s.prompt, 1), quartile(s.prompt, 3)
			r.MedianCacheRead, r.MedianCacheWrite = median(s.cached), median(s.written)
		}

		out = append(out, r)
	}

	slices.SortFunc(out, func(a, b FirstRequests) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.Runtime, b.Runtime), cmp.Compare(a.Bot, b.Bot),
			cmp.Compare(a.BotID, b.BotID), cmp.Compare(a.Model, b.Model))
	})

	return out
}

// median is the middle value, or the mean of the two middle values, truncated as the starting-cost query prints it
// (Python's statistics.median, then int).
func median(values []int64) int64 {
	v := slices.Sorted(slices.Values(values))
	n := len(v)

	if n%2 == 1 {
		return v[n/2]
	}

	return (v[n/2-1] + v[n/2]) / 2
}

// quartile is the k-th of the three quartiles by Python's statistics.quantiles(n=4), its default exclusive method,
// as the starting-cost query computes them; one value is its own quartiles, as that query takes it.
func quartile(values []int64, k int) int64 {
	v := slices.Sorted(slices.Values(values))
	n := len(v)

	if n == 1 {
		return v[0]
	}

	m := (n + 1) * k
	j := min(max(m/4, 1), n-1)
	delta := float64(m-j*4) / 4

	return int64(math.Trunc(float64(v[j-1]) + delta*float64(v[j]-v[j-1])))
}
