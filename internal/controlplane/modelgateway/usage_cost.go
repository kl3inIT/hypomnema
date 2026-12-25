package modelgateway

import (
	"context"
	"database/sql"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/codex"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// price reckons a request's cost when it is recorded, as Coder snapshots a cost
// on its usage row (aibridgedserver/cost.go), at the price priceOf gives: the
// model's own, a free provider's 0, the price book's (the model asked for
// first, then the provider's, under the provider's vendor; the served model
// first for a model of the gateway's table, issue #2868), a free model's 0
// (issue #2405). A provider that cannot be read leaves the vendor to the
// model's name.
//
// What is not counted in tokens is priced by its unit (issue #723): a web
// search by its query at the provider that answered, a transcription by the
// seconds heard and speech by the characters spoken at the provider's model,
// and a model's own web searches by the search, added to its tokens'. A
// model whose tokens have no price stays unpriced, its searches too. A cost the
// provider's answer gives itself, as a decision's does (issue #1216), is kept.
func (s *Service) price(ctx context.Context, u *Usage) {
	s.priceWithKind(ctx, u, "")
}

func (s *Service) priceWithKind(ctx context.Context, u *Usage, fallbackKind string) {
	switch {
	case u.CostMicros != nil:
		// The provider's own bill, as a decision's answer says it (issue #1216): it is what was paid.
		return
	case u.Model == ModelWebSearch && u.Provider == websearch.ProviderCodex:
		s.priceUnits(u, prices.UnitWebSearch, "openai/"+codex.SearchModel, u.WebSearches*1000)

		return
	case u.Model == ModelWebSearch:
		s.priceUnits(u, prices.UnitQuery, u.Provider+"/search", u.WebSearches*1000)

		return
	case strings.HasPrefix(u.Model, ModelAudioPrefix) && u.Audio > 0:
		s.priceUnits(u, prices.UnitSecond, u.Provider+"/"+u.UpstreamModel, u.Audio.Milliseconds())

		return
	case strings.HasPrefix(u.Model, ModelAudioPrefix):
		s.priceUnits(u, prices.UnitCharacter, u.Provider+"/"+u.UpstreamModel, u.Characters*1000)

		return
	case strings.HasPrefix(u.Model, ModelVideoPrefix):
		// Unpriced until the owner gives the prices (issue #2474, row 8): a video's tokens are not a chat's.
		return
	}

	if u.Tokens.Prompt == 0 && u.Tokens.Completion == 0 {
		return
	}

	kind, free := fallbackKind, false
	if p, err := s.providers(ctx, u.Provider); err == nil {
		free = p.Free
		if p.Kind != "" {
			kind = p.Kind
		}
	}

	own, table := s.ownPrice(ctx, u)

	p, _, ok := priceOf(own, free, s.catalogFree(ctx, kind, u.UpstreamModel), kind, u.Model, u.UpstreamModel, table)
	if !ok {
		return
	}

	cost := prices.Cost(p, prices.Tokens{
		Input: u.Tokens.Prompt, CacheRead: u.Tokens.Cached, CacheWrite: u.Tokens.CacheWrite,
		CacheWrite1h: u.Tokens.CacheWrite1h, Output: u.Tokens.Completion,
	})

	if u.WebSearches > 0 {
		if search, ok := prices.LookupWebSearch(kind, u.Model, u.UpstreamModel); ok {
			cost += prices.UnitCost(search, u.WebSearches*1000)
		}
	}

	u.CostMicros, u.PricedModel = &cost, p.Model
}

// ownPrice is the price a model of the gateway's table sets for itself (issue #2405), nil when it sets none or the
// name is not in the table; table reports whether it is. The model is the one the request was served from, as LiteLLM
// prices a request at the deployment it chose (issue #2872), else the table's now.
func (s *Service) ownPrice(ctx context.Context, u *Usage) (own *ModelPrice, table bool) {
	if u.serving != nil {
		return u.serving.Attributes.Price, u.serving.InTable()
	}

	row, err := s.read().GetGatewayModel(ctx, u.Model)
	if err != nil {
		return nil, false
	}

	var in modelSource
	if yaml.Unmarshal([]byte(row.Source), &in) != nil {
		return nil, true
	}

	return in.Price, true
}

// priceUnits prices a request by its amount of a unit, in thousandths of it.
// Nothing of it is no cost to show; a price the book lacks leaves it
// unpriced.
func (s *Service) priceUnits(u *Usage, unit, name string, thousandths int64) {
	if thousandths <= 0 {
		return
	}

	p, ok := prices.LookupUnit(unit, name)
	if !ok {
		return
	}

	cost := prices.UnitCost(p, thousandths)
	u.CostMicros, u.PricedModel = &cost, p.Name
}

func nullable(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: *v, Valid: true}
}

func fromNullable(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}

	return &v.Int64
}
