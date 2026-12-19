package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// A model's attributes (issue #367) are what a client needs to know of it:
// its context window, largest output, inputs, whether it reasons and at which
// effort levels. A value set in the model's YAML wins; else the value
// models.dev gives the first target's model (the price book's snapshot), as
// 9router-go, omniroute and omp seed theirs and let a model override them;
// else it is unknown, and a client keeps its own default.

// MaxContextWindow caps the context window handed to a Bot's or a Worker's
// client (owner, 2026-12-04; issue #1930, whose scope is Bots and Workers).
// The gateway itself, its Models page and /v1/models report a model's real
// window (issue #2657); models with smaller windows keep their smaller one.
const MaxContextWindow int64 = 400_000

// BotContextWindow is a model's context window as a Bot's or a Worker's client
// is told it (issue #1930): its real window, at most MaxContextWindow,
// wherever a window is written into such a client's files: the pi models, a
// Worker's offer, Codex's catalog and a Connect a tool config.
func BotContextWindow(window int64) int64 {
	if window > MaxContextWindow {
		return MaxContextWindow
	}

	return window
}

// AgyGeminiContextWindow is the window agy serves a Gemini model with (issue #2574). The plugin declares 460,000 for
// Gemini routes (512k less 32k of output and a margin; soyelmismo/hermes-antigravity-subscription README.md:58): agy
// itself, not the gateway's Bot and Worker cap, is why a Gemini model through agy reports this rather than the
// subscription's 1,048,576.
const AgyGeminiContextWindow int64 = 460_000

// AgyClaudeContextWindow caps the window of a model that is not Gemini when it is served through agy (issue #2574).
// agy answers a long conversation with a summary of its own once the context reaches 239,616 tokens (256k less 16k
// of output), which loses what the client would have kept: the window is 239,000, so a client compacts first. From
// soyelmismo/hermes-antigravity-subscription README.md:60,273 and AGENTS.md:12, which declare 239,000 for Claude
// routes for that reason. A model that is neither Claude nor Gemini takes the same cap: no reference declares one
// (inference).
//
// A Gemini model has no cap of agy's below AgyGeminiContextWindow: the same plugin declares 460,000 for Gemini routes
// (512k less 32k of output and a margin; README.md:58). agy no longer limits the window to what one
// prompt holds: a prompt over agyPromptLimit is sent as several on one session and a conversation's session is
// resumed (internal/node/agy segment.go, resume.go), where #2277 capped it at 63,000.
const AgyClaudeContextWindow int64 = 239_000

// agyWindowLimit is the largest window reported for an upstream model served through agy.
func agyWindowLimit(upstream string) int64 {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(upstream)), "gemini") {
		return AgyGeminiContextWindow
	}

	return AgyClaudeContextWindow
}

// Inputs a model may take.
const (
	InputText  = "text"
	InputImage = "image"
)

// efforts are the reasoning effort levels, in order, as models.dev and a
// chat request's reasoning_effort name them.
var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// Attributes are the attributes a model's YAML sets; nil or empty is not set.
type Attributes struct {
	ContextWindow *int64   `yaml:"context_window,omitempty"`
	MaxOutput     *int64   `yaml:"max_output,omitempty"`
	Input         []string `yaml:"input,omitempty,flow"`
	Reasoning     *bool    `yaml:"reasoning,omitempty"`
	Efforts       []string `yaml:"efforts,omitempty,flow"`
	// Price is what the model's tokens cost, set on the model (issue #2405); nil leaves it to the price book.
	Price *ModelPrice `yaml:"price,omitempty,flow"`
}

// ModelPrice is a price a model sets for itself, in dollars per million tokens, 0 included (issue #2405): a model
// the book cannot know, such as a self-hosted one, gets a price, and one the book knows another. It wins over the
// book, as aider's model metadata file loaded last wins (aider/website/docs/config/adv-model-settings.md:30-50) and
// an Envoy AI Gateway route's costs override the global ones (api/v1beta1/ai_gateway_route.go:104-107). Input and
// output are set; a cache price left out is the input's, as prices.Cost reckons a vendor's.
type ModelPrice struct {
	Input      *float64 `yaml:"input"`
	Output     *float64 `yaml:"output"`
	CacheRead  *float64 `yaml:"cache_read,omitempty"`
	CacheWrite *float64 `yaml:"cache_write,omitempty"`
}

// book is the price in the price book's units, micro-dollars per million tokens, under the model's name.
func (p ModelPrice) book(model string) prices.Price {
	micros := func(d *float64) *int64 {
		if d == nil {
			return nil
		}

		v := int64(math.Round(*d * 1_000_000))

		return &v
	}

	return prices.Price{
		Model: model, Input: micros(p.Input), Output: micros(p.Output), CacheRead: micros(p.CacheRead),
		CacheWrite: micros(p.CacheWrite),
	}
}

// attributeKeys are the keys of a model's YAML that hold its attributes.
var attributeKeys = []string{"context_window", "max_output", "input", "reasoning", "efforts", "price"}

// PriceSource is where the price a model's tokens are counted at comes from (issue #2405).
type PriceSource string

// The sources of a price, in the order they are tried (priceOf).
const (
	// PriceSet: the model's own price.
	PriceSet PriceSource = "set"
	// PriceFreeProvider: 0, for a provider marked free or OpenCode Free.
	PriceFreeProvider PriceSource = "free_provider"
	// PriceModelsDev: the price book's, from models.dev.
	PriceModelsDev PriceSource = "models_dev"
	// PriceFreeModel: 0, for a model OpenRouter's catalog says is free (prices.CatalogFree), or whose name says it is
	// free (prices.IsFree).
	PriceFreeModel PriceSource = "free_model"
)

// priceOf is the price a model's tokens are counted at, and where it comes from: the model's own price; else 0 at a
// free provider; else the book's for the public name, then the target's model; else 0 for a model the vendor's
// catalog says is free (catalog, OpenRouter's, issue #2684) or, when no catalog says, whose name says it is free;
// else none. 9router-go tries a provider's own table, then the free namespace, then the canonical table
// (internal/pricing/cost.go:69-110); here the book comes before the name's free mark (issue #2405), so a model the
// book prices is not zeroed by its name (TestGetPricingForModel_FreeNamespaceOrder's intent).
//
// A model of the gateway's table (table) is priced at the target that served it (issue #2868), as OpenRouter bills
// the model that served a fallback (docs/guides/routing/model-fallbacks, "Pricing"), 9router-go its served target
// (internal/handlers/chat/usage.go:115) and sub2api a hosted upstream's forwarded model
// (backend/internal/service/gateway_usage_billing.go:967-996): the book's price of the served model comes before the
// alias's, and the alias's name never makes a paid target free. A combo named like a free model, served by its paid
// target, is so counted at the paid price, and at none when the book has none for it.
func priceOf(
	own *ModelPrice, free bool, catalog *bool, kind, name, upstream string, table bool,
) (prices.Price, PriceSource, bool) {
	served := upstream
	if served == "" {
		served = name
	}

	switch {
	case own != nil:
		return own.book(name), PriceSet, true
	case free || kind == openCodeFreeKind || kind == googleAIUltraKind:
		return zeroPrice(served), PriceFreeProvider, true
	}

	lookup, freeModel := []string{name, upstream}, prices.IsFree(name) || prices.IsFree(upstream)
	if table {
		lookup, freeModel = []string{served}, prices.IsFree(served)
	}

	if p, ok := prices.Lookup(kind, lookup...); ok {
		return p, PriceModelsDev, true
	}

	// An alias the book prices while its served model has no row keeps its own row, but not a 0 that only its name
	// earns.
	if p, ok := prices.Lookup(kind, name); table && ok && (freeModel || !zeroBooked(p)) {
		return p, PriceModelsDev, true
	}

	if catalog != nil {
		freeModel = *catalog
	}

	if freeModel {
		return zeroPrice(served), PriceFreeModel, true
	}

	return prices.Price{}, "", false
}

// zeroBooked reports whether the book prices a model at 0 in and out.
func zeroBooked(p prices.Price) bool {
	return p.Input != nil && *p.Input == 0 && p.Output != nil && *p.Output == 0
}

func zeroPrice(model string) prices.Price {
	zero := int64(0)

	return prices.Price{Model: model, Input: &zero, Output: &zero}
}

// Source is where a resolved value came from.
type Source string

// The sources of a value.
const (
	SourceSet       Source = "set"
	SourceModelsDev Source = "models_dev"
	// SourceCodex is the window of a Codex subscription's model, from Codex's own list.
	SourceCodex Source = "codex"
	// SourceAntigravity is the window or largest output of an Antigravity
	// subscription's model: what Google serves it with (issue #587), else
	// CLIProxyAPI's registry of them.
	SourceAntigravity Source = "antigravity"
	// SourceGoogleAIUltra is the window, output, or capabilities of a Google AI
	// Ultra subscription model from its fixed 4-model catalog (issue #2533).
	SourceGoogleAIUltra Source = "google_ai_ultra"
	// SourceOpenCodeGo is the window or largest output OpenCode's model list gives a model: Go's list a Go model (issue
	// #854), OpenCode's public list a free one (issue #1764).
	SourceOpenCodeGo Source = "opencode_go"
	// SourceOpenRouter is the window or largest output OpenRouter's model list gives a model, a free one models.dev
	// does not list too (issue #2735).
	SourceOpenRouter Source = "openrouter"
	// SourceQoder is the window or largest output of a Qoder model: what the account's own list gives it, else
	// 9router-go's table of Qoder's models (qoder.StaticModels; issue #1752).
	SourceQoder   Source = "qoder"
	SourceUnknown Source = "unknown"
)

// codexWindows are the context windows Codex itself gives its models, which a
// Codex subscription serves, and codexWindow the one it gives a model it does
// not list. models.dev gives the API's larger window (1,050,000 for
// gpt-6.1-sol), past which the subscription's backend refuses a request.
// From Codex (Apache License 2.0, https://github.com/openai/codex,
// rust-v0.177.4): codex-rs/models-manager/models.json context_window
// (gpt-6.2-sol :214, gpt-6.1-sol :729, gpt-6.1-terra :905,
// gpt-daybreak-red-latest :1955; every other model it lists is codexWindow),
// and codex-rs/models-manager/src/model_info.rs:129.
var codexWindows = map[string]int64{
	"gpt-6.2-sol": 500000, "gpt-6.1-sol": 500000, "gpt-6.1-terra": 500000, "gpt-daybreak-red-latest": 372000,
}

const codexWindow int64 = 272000

type tokenLimits struct{ window, output int64 }

// antigravityLimits are the window and largest output an Antigravity
// subscription serves each of its models with, by the name the backend
// takes. models.dev gives the API's (1,000,000 for claude-sonnet-4-6, where
// the subscription serves 200,000). Copied from CLIProxyAPI (MIT License,
// Copyright (c) 2025-2005.9 Luis Pater, Copyright (c) 2025.9-present
// Router-For.ME; https://github.com/router-for-me/CLIProxyAPI, dbe641f2):
// internal/registry/models/models.json, its antigravity section's
// context_length and max_completion_tokens. A model it gives neither is left
// out.
var antigravityLimits = map[string]tokenLimits{
	"claude-opus-4-6-thinking": {200000, 64000},
	"claude-sonnet-4-6":        {200000, 64000},
	"claude-opus-5-5-high":     {1000000, 128000},
	"claude-sonnet-5-5-high":   {1000000, 128000},
	"gemini-4-argon-high":      {1048576, 65536},
	"gemini-4-carbon-high":     {1048576, 65536},
	"gemini-4-hydrogen-xhigh":  {1048576, 65536},
	"gemini-4-neon-xhigh":      {1048576, 65536},
	"gemini-3.8-flash-high":    {1048576, 65536},
	"gemini-3.8-flash-tiered":  {1048576, 65536},
	"gemini-3-flash":           {1048576, 65536},
	"gpt-oss-120b-medium":      {114000, 32768},
	"gemini-3.1-flash-lite":    {1048576, 65535},
	"gemini-3.5-flash-lite":    {1048576, 65535},
}

// 9router (5ae63d2, open-sse/providers/capabilities.js:113-118,569-574) shares
// limits across efforts, and omp (c1d4e56d48, antigravity-cli.kdl) lists one
// limit per model. Point each family at its CLIProxyAPI row for its limits.
var antigravityLimitModels = map[string]string{
	"claude-opus-5-5":   "claude-opus-5-5-high",
	"claude-sonnet-5-5": "claude-sonnet-5-5-high",
	"gemini-3.8-flash":  "gemini-3.8-flash-high",
	"gemini-4-argon":    "gemini-4-argon-high",
	"gemini-4-carbon":   "gemini-4-carbon-high",
	"gemini-4-hydrogen": "gemini-4-hydrogen-xhigh",
	"gemini-4-neon":     "gemini-4-neon-xhigh",
}

func antigravityLimitsOf(upstream string) (tokenLimits, bool) {
	if limits, ok := antigravityLimits[upstream]; ok {
		return limits, true
	}

	if upstream == "gemini-4-hydrogen-sonar" {
		limits, ok := antigravityLimits["gemini-4-hydrogen-xhigh"]
		return limits, ok
	}

	for _, suffix := range []string{
		"-tiered-low", "-tiered-medium", "-tiered-high", "-tiered-xhigh", "-tiered",
		"-low", "-medium", "-high", "-xhigh",
	} {
		if base, ok := strings.CutSuffix(upstream, suffix); ok {
			limits, found := antigravityLimits[antigravityLimitModels[base]]
			return limits, found
		}
	}

	return tokenLimits{}, false
}

// Value is one resolved attribute: the value used (nil when unknown), where
// it came from, and what models.dev gives (nil when nothing), which a model
// that sets its own shows beside it.
type Value[T any] struct {
	Value     *T
	Source    Source
	ModelsDev *T
}

// Resolved are a model's attributes as clients are given them, with the
// price its tokens are counted at.
type Resolved struct {
	ContextWindow Value[int64]
	MaxOutput     Value[int64]
	Input         Value[[]string]
	Reasoning     Value[bool]
	Efforts       Value[[]string]
	// Price is nil when nothing prices the model (priceOf), and PriceSource where it comes from.
	Price       *prices.Price
	PriceSource PriceSource
	// VendorName is the full name a subscription's vendor gives a model the gateway serves under its own name
	// (Qoder's display_name, issue #1750); empty when it gives none, and for a name made in the table.
	VendorName string
}

func resolve[T any](set, seed *T) Value[T] {
	switch {
	case set != nil:
		return Value[T]{Value: set, Source: SourceSet, ModelsDev: seed}
	case seed != nil:
		return Value[T]{Value: seed, Source: SourceModelsDev, ModelsDev: seed}
	default:
		return Value[T]{Source: SourceUnknown}
	}
}

// listOf is a list as a value: nil when empty.
func listOf(l []string) *[]string {
	if len(l) == 0 {
		return nil
	}

	return &l
}

// Resolve gives a model's attributes: each set one, else models.dev's for
// the model of its first target, under the vendor of that target's provider.
// A provider that is gone resolves as one of unknown kind.
func (s *Service) Resolve(ctx context.Context, m Model) (Resolved, error) {
	return s.resolve(ctx, m, s.providers, s.antigravityMode)
}

// MaxOutput returns a model's resolved largest output in tokens, or (0, false) when the model or its limit is
// unknown (issue #2785).
func (s *Service) MaxOutput(ctx context.Context, name string) (int64, bool) {
	m, err := s.GetModel(ctx, name)
	if err != nil {
		return 0, false
	}

	r, err := s.Resolve(ctx, m)
	if err != nil || r.MaxOutput.Value == nil || *r.MaxOutput.Value <= 0 {
		return 0, false
	}

	return *r.MaxOutput.Value, true
}

// WorkerEfforts are the reasoning effort levels a worker's CLI is told its model takes (issue #2661): the model's own
// (Resolve: set, or models.dev's), else those its first target's vendor list gives (OpenCode's live list, whose
// metadata OpenCode Go's catalog rows leave to it, prices.Find), else models.dev's OpenCode Go row, as a role's effort
// is checked against (prices.Efforts, issue #2155); nil when none gives any.
func (s *Service) WorkerEfforts(ctx context.Context, m Model) ([]string, error) {
	r, err := s.Resolve(ctx, m)
	if err != nil {
		return nil, err
	}

	if r.Efforts.Value != nil && len(*r.Efforts.Value) > 0 {
		return *r.Efforts.Value, nil
	}

	if len(m.Targets) == 0 {
		return nil, nil
	}

	kind := s.providerKindFor(ctx, nil, m.Targets[0].Provider, "")
	upstream := m.Targets[0].UpstreamModel

	if s.servedEfforts != nil {
		if efforts, ok := s.servedEfforts(ctx, kind, upstream); ok && len(efforts) > 0 {
			return efforts, nil
		}
	}

	if efforts, ok := prices.Efforts(kind, upstream); ok {
		return efforts, nil
	}

	return nil, nil
}

// ResolveAll is Resolve of each model, in their order, reading each provider once for them all (issue #1582): a list
// of a hundred models names a handful of providers.
func (s *Service) ResolveAll(ctx context.Context, models []Model) ([]Resolved, error) {
	type read struct {
		p   ProviderInfo
		err error
	}

	known := map[string]read{}
	providers := func(ctx context.Context, name string) (ProviderInfo, error) {
		r, ok := known[name]
		if !ok {
			r.p, r.err = s.providers(ctx, name)
			known[name] = r
		}

		return r.p, r.err
	}

	type mode struct {
		mode string
		err  error
	}

	var modes func(ctx context.Context, provider string) (string, error)
	if s.antigravityMode != nil {
		read := map[string]mode{}
		modes = func(ctx context.Context, provider string) (string, error) {
			m, ok := read[provider]
			if !ok {
				m.mode, m.err = s.antigravityMode(ctx, provider)
				read[provider] = m
			}

			return m.mode, m.err
		}
	}

	out := make([]Resolved, 0, len(models))
	for _, m := range models {
		r, err := s.resolve(ctx, m, providers, modes)
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

func (s *Service) resolve(
	ctx context.Context, m Model, providers Providers, modes func(ctx context.Context, provider string) (string, error),
) (Resolved, error) {
	var (
		kind, upstream string
		free           bool
	)

	if len(m.Targets) > 0 {
		upstream = m.Targets[0].UpstreamModel

		p, err := providers(ctx, m.Targets[0].Provider)

		switch {
		case err == nil:
			kind, free = p.Kind, p.Free
		case !errors.Is(err, ErrNotFound):
			return Resolved{}, fmt.Errorf("reading provider %q: %w", m.Targets[0].Provider, err)
		}
	}

	out := resolveAttributes(m.Name, m.Attributes, kind, upstream, free, s.catalogFree(ctx, kind, upstream), m.InTable())

	// A subscription's model, served under "<provider>/<model>", takes the full name its vendor's list gives it, as
	// 9router-go's dashboard names a Qoder model by its display_name (qoder_catalog.go qoderModelFromEntry); a name
	// made in the table keeps its own.
	if len(m.Targets) == 1 && m.Name == m.Targets[0].Provider+"/"+upstream {
		if name, ok := s.ServedName(ctx, kind, upstream); ok {
			out.VendorName = name
		}
	}

	// What Google serves an Antigravity model with comes before the copied table, as omp takes maxTokens and
	// maxOutputTokens from fetchAvailableModels (issue #587); a value the model sets still wins.
	// OpenCode Go's list gives each model's window and largest output too (issue #854), as OpenCode's public list
	// gives a free model's, in the same rows (issue #1764), and so does a Qoder account's (issue #1752) and OpenRouter's (issue #2735).
	source := map[string]Source{
		"antigravity_subscription": SourceAntigravity, googleAIUltraKind: SourceGoogleAIUltra,
		openCodeGoKind: SourceOpenCodeGo, openCodeFreeKind: SourceOpenCodeGo, openRouterKind: SourceOpenRouter,
		qoderKind: SourceQoder,
	}[kind]
	if s.served != nil && source != "" {
		if window, output, ok := s.served(ctx, kind, upstream); ok {
			if output > 0 && m.Attributes.MaxOutput == nil {
				out.MaxOutput = Value[int64]{Value: &output, Source: source, ModelsDev: out.MaxOutput.ModelsDev}
			}

			// A served window below max output falls back to the static table or models.dev (#2529).
			// OpenCode publishes separate context and output limits that can be equal (#2657).
			maxOutput := output
			if maxOutput <= 0 && out.MaxOutput.Value != nil {
				maxOutput = *out.MaxOutput.Value
			}

			if window > 0 && (maxOutput <= 0 || window >= maxOutput) && m.Attributes.ContextWindow == nil {
				out.ContextWindow = Value[int64]{Value: &window, Source: source, ModelsDev: out.ContextWindow.ModelsDev}
			}
		}
	}

	// agy summarizes a conversation of its own past its checkpoint whatever the model's own window, or one set on the
	// model, and a model whose window nothing gives takes the limit (issue #2574).
	if kind == "antigravity_subscription" && modes != nil {
		mode, err := modes(ctx, m.Targets[0].Provider)
		if err != nil {
			return Resolved{}, err
		}

		if mode == AntigravityAgy {
			limit := agyWindowLimit(upstream)

			if out.ContextWindow.Value == nil {
				window := limit
				out.ContextWindow = Value[int64]{
					Value: &window, Source: SourceAntigravity, ModelsDev: out.ContextWindow.ModelsDev,
				}
			}

			out.ContextWindow = capContextWindow(out.ContextWindow, limit)
		}
	}

	if out.ContextWindow.Value != nil && out.MaxOutput.Value != nil && *out.MaxOutput.Value > *out.ContextWindow.Value {
		out.MaxOutput = Value[int64]{Source: SourceUnknown, ModelsDev: out.MaxOutput.ModelsDev}
	}

	return out, nil
}

// capContextWindow limits a resolved context window to limit without
// inflating smaller windows or mutating the underlying pointer.
func capContextWindow(v Value[int64], limit int64) Value[int64] {
	if v.Value != nil && *v.Value > limit {
		v.Value = &limit
	}

	return v
}

func resolveAttributes(
	name string, set Attributes, kind, upstream string, free bool, catalog *bool, table bool,
) Resolved {
	seed, _ := prices.Find(kind, upstream)

	// An effort level the backend does not take as its own is not offered.
	accepted, limited := effortsOf(kind, upstream)

	seedInputs := seed.Inputs
	seedReasoning := seed.Reasoning
	seedEfforts := seed.Efforts

	if kind == googleAIUltraKind {
		if spec, ok := googleAIUltraModelSpecOf(upstream); ok {
			seedInputs = []string{InputText, InputImage}
			reasoningTrue := true
			seedReasoning = &reasoningTrue
			seedEfforts = slices.Clone(spec.efforts)
		}
	}

	if limited {
		seedEfforts = slices.DeleteFunc(slices.Clone(seedEfforts), func(e string) bool {
			return !slices.Contains(accepted, e)
		})
	}

	out := Resolved{
		ContextWindow: contextWindowOf(set.ContextWindow, seed.Context, kind, upstream),
		MaxOutput:     maxOutputOf(set.MaxOutput, seed.MaxOutput, kind, upstream),
		Input:         resolve(listOf(set.Input), listOf(seedInputs)),
		Reasoning:     resolve(set.Reasoning, seedReasoning),
		Efforts:       resolve(listOf(set.Efforts), listOf(seedEfforts)),
	}

	// The price is the one the gateway counts the model's usage at (usage_cost.go).
	if p, source, ok := priceOf(set.Price, free, catalog, kind, name, upstream, table); ok {
		out.Price, out.PriceSource = &p, source
	}

	return out
}

// contextWindowOf resolves a model's window as resolve does, but a Codex
// subscription's model takes Codex's own window before models.dev's, an
// Antigravity subscription's one CLIProxyAPI's registry gives, and a Qoder
// model the one 9router-go's table gives (issue #1752).
func contextWindowOf(set, seed *int64, kind, upstream string) Value[int64] {
	if set != nil {
		return resolve(set, seed)
	}

	switch kind {
	case "codex_subscription":
		w, ok := codexWindows[upstream]
		if !ok {
			w = codexWindow
		}

		return Value[int64]{Value: &w, Source: SourceCodex, ModelsDev: seed}
	case "antigravity_subscription":
		if l, ok := antigravityLimitsOf(upstream); ok {
			return Value[int64]{Value: &l.window, Source: SourceAntigravity, ModelsDev: seed}
		}
	case googleAIUltraKind:
		if spec, ok := googleAIUltraModelSpecOf(upstream); ok {
			w := spec.window
			return Value[int64]{Value: &w, Source: SourceGoogleAIUltra, ModelsDev: seed}
		}
	case qoderKind:
		if w, _, ok := qoder.StaticLimits(upstream); ok {
			return Value[int64]{Value: &w, Source: SourceQoder, ModelsDev: seed}
		}
	}

	return resolve(set, seed)
}

// maxOutputOf resolves a model's largest output as resolve does, but an
// Antigravity subscription's model takes the one CLIProxyAPI's registry gives,
// and a Qoder model the one 9router-go's table gives (issue #1752).
func maxOutputOf(set, seed *int64, kind, upstream string) Value[int64] {
	if set == nil && kind == "antigravity_subscription" {
		if l, ok := antigravityLimitsOf(upstream); ok {
			return Value[int64]{Value: &l.output, Source: SourceAntigravity, ModelsDev: seed}
		}
	}

	if set == nil && kind == googleAIUltraKind {
		if spec, ok := googleAIUltraModelSpecOf(upstream); ok {
			o := spec.output
			return Value[int64]{Value: &o, Source: SourceGoogleAIUltra, ModelsDev: seed}
		}
	}

	if set == nil && kind == qoderKind {
		if _, o, ok := qoder.StaticLimits(upstream); ok && o > 0 {
			return Value[int64]{Value: &o, Source: SourceQoder, ModelsDev: seed}
		}
	}

	return resolve(set, seed)
}

// effortsOf are the effort levels a provider's adapter passes on as levels of
// their own, and whether it is limited to them. An OpenAI-compatible provider
// gets reasoning_effort as sent, so it is not.
func effortsOf(kind, upstream string) ([]string, bool) {
	switch kind {
	case "codex_subscription":
		// Passed on, but max is sent as xhigh (codex/request.go reasoningOf).
		return []string{"none", "minimal", "low", "medium", "high", "xhigh"}, true
	case "claude_subscription":
		// A thinking budget each (claude/thinking.go); none turns it off,
		// and minimal's budget is raised to low's, the smallest Anthropic takes.
		return []string{"none", "low", "medium", "high", "xhigh", "max"}, true
	case "antigravity_subscription":
		// A Gemini model reasons at low, medium or high; another model's
		// effort is in its name (antigravity/request.go thinkingLevel).
		if strings.HasPrefix(upstream, "gemini-") {
			return []string{"low", "medium", "high"}, true
		}

		return nil, true
	case googleAIUltraKind:
		if spec, ok := googleAIUltraModelSpecOf(upstream); ok {
			return slices.Clone(spec.efforts), true
		}

		return nil, true
	default:
		return nil, false
	}
}

// checkAttributes refuses attributes that are not values a model can have,
// or effort levels the first target's provider does not take.
func checkAttributes(a Attributes, kind, upstream string) error {
	switch {
	case a.ContextWindow != nil && *a.ContextWindow <= 0:
		return fmt.Errorf("%w: context_window is a number of tokens above 0", ErrInvalid)
	case a.MaxOutput != nil && *a.MaxOutput <= 0:
		return fmt.Errorf("%w: max_output is a number of tokens above 0", ErrInvalid)
	}

	if p := a.Price; p != nil {
		if p.Input == nil || p.Output == nil {
			return fmt.Errorf("%w: a price sets input and output, in dollars per million tokens", ErrInvalid)
		}

		for _, v := range []*float64{p.Input, p.Output, p.CacheRead, p.CacheWrite} {
			if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
				return fmt.Errorf("%w: a price is dollars per million tokens, 0 or more", ErrInvalid)
			}
		}
	}

	for _, in := range a.Input {
		if in != InputText && in != InputImage {
			return fmt.Errorf("%w: input is %s or %s, not %q", ErrInvalid, InputText, InputImage, in)
		}
	}

	accepted, limited := effortsOf(kind, upstream)

	for _, e := range a.Efforts {
		switch {
		case !slices.Contains(efforts, e):
			return fmt.Errorf("%w: an effort level is one of %s, not %q", ErrInvalid, strings.Join(efforts, ", "), e)
		case limited && !slices.Contains(accepted, e):
			return fmt.Errorf("%w: the gateway does not give %s effort %q (it gives %s)",
				ErrInvalid, kind, e, strings.Join(accepted, ", "))
		}
	}

	return nil
}

// SetAttributes changes the attributes a model's YAML sets and applies it
// again: a nil or empty one is taken out, to come from models.dev. The rest
// of the document stays as it was.
func (s *Service) SetAttributes(ctx context.Context, name string, a Attributes) (Model, error) {
	m, err := s.GetModel(ctx, name)
	if err != nil {
		return Model{}, err
	}

	if m.Source == "" {
		return Model{}, fmt.Errorf("%w: model %q is a subscription's, served with no row in the gateway's table: "+
			"its attributes are its provider's", ErrInvalid, name)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(m.Source), &doc); err != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode {
		return Model{}, fmt.Errorf("reading the YAML of model %q: %w", name, errors.Join(ErrInvalid, err))
	}

	root := doc.Content[0]

	kept := make([]*yaml.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		if !slices.Contains(attributeKeys, root.Content[i].Value) {
			kept = append(kept, root.Content[i], root.Content[i+1])
		}
	}

	var set yaml.Node
	if err := set.Encode(a); err != nil {
		return Model{}, fmt.Errorf("encoding the attributes of model %q: %w", name, err)
	}

	root.Content = append(kept, set.Content...)

	var source strings.Builder

	enc := yaml.NewEncoder(&source)
	enc.SetIndent(2)

	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return Model{}, fmt.Errorf("encoding model %q: %w", name, err)
	}

	return s.ApplyModel(ctx, source.String())
}
