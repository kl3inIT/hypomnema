package modelgateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

// Outcome is how a request to the gateway ended.
type Outcome string

// Outcomes.
const (
	// OutcomeOK: the provider answered and the answer reached the client.
	OutcomeOK Outcome = "ok"
	// OutcomeUpstreamError: the provider answered with an error.
	OutcomeUpstreamError Outcome = "upstream_error"
	// OutcomeTransportError: no provider gave an answer.
	OutcomeTransportError Outcome = "transport_error"
	// OutcomeTruncated: a stream ended without its end mark.
	OutcomeTruncated Outcome = "truncated"
	// OutcomeClientGone: the client left before the answer ended.
	OutcomeClientGone Outcome = "client_gone"
	OutcomeNoAccount  Outcome = "no_account"
)

// RefusalPolicy is a usage row's refusal when the provider refused the request for its safety policy (issue #1413).
const RefusalPolicy = policyrefusal.Class

// Tokens are the counts a provider reports for one request.
type Tokens struct {
	Prompt     int64
	Completion int64
	// Cached and Reasoning are parts of Prompt and Completion, when the
	// provider says; CacheWrite is the part of Prompt written to the cache,
	// and CacheWrite1h the part of CacheWrite written for an hour (issue
	// #448).
	Cached       int64
	CacheWrite   int64
	CacheWrite1h int64
	Reasoning    int64
	// ThinkingDropped counts the earlier thinking blocks Claude left unread because the history before them changed
	// (its input_transformations' thinking_dropped entries; issue #2528); nil when the answer named none.
	ThinkingDropped *int64
	// Estimated says the provider reported none and the counts are bytes
	// divided by four, as 9router-go estimates
	// (internal/handlers/chat/usage.go): a rough size, not a bill.
	Estimated bool
}

// Usage is the record of one request the gateway served.
type Usage struct {
	ID      string
	KeyID   string
	KeyName string
	// Model is the public model name. Provider and UpstreamModel identify
	// the target whose result was kept.
	Model         string
	Provider      string
	UpstreamModel string
	Stream        bool
	Attempts      int
	Outcome       Outcome
	// Status is the provider's HTTP status, 0 when it gave none.
	Status int
	// AccountID is the subscription account of the recorded attempt, empty
	// for an API provider.
	AccountID string
	// Error is the provider's message for a request that failed.
	Error string
	// CoolingCode is why the request last moved on to the next target or the Bot's fallback (issue #1335, row 6);
	// empty when it did not move on.
	CoolingCode CoolingCode
	// MovedOnReason is each failure the request moved on from, in attempt order joined by "; ": a network failure or a
	// missed first event (issue #1550), a refusal with its status and text, or every account of a target resting
	// (issue #2282), such as `provider of model "primary": no first event for 2m; provider of model "backup": HTTP
	// 503 (overloaded): busy`; repeated reasons are counted (`×N`) and a missed first-event deadline is kept within
	// the stored limit (issue #1817); empty when it moved on from none.
	MovedOnReason string
	// Refusal is RefusalPolicy when the provider refused the request for its safety policy (issue #1413), with the
	// account that served it in AccountID; empty otherwise.
	Refusal string
	// Effort is the reasoning effort the request asked for (issue #2174), lower case, or the level an Antigravity
	// variant's name states (which wins for a known variant); empty when there is none. ModelBase is the variant's
	// base model id for display, empty when the model is not a variant.
	Effort    string
	ModelBase string
	// CostMicros is what the tokens cost at the vendor's API, in
	// micro-dollars, and PricedModel the model priced; nil and empty when the
	// price book has none (issue #304).
	CostMicros  *int64
	PricedModel string
	Tokens      Tokens
	// Audio is the length of the recording a transcription heard, and
	// Characters what speech spoke (issue #694); zero for every other request.
	Audio      time.Duration
	Characters int64
	VideoID    string
	VideoRev   int
	// WebSearches are the searches a request made (issue #723): one for a
	// web/search, and a model's own, which its provider reports beside the
	// tokens; Images are the images an image request made.
	WebSearches int64
	Images      int64
	Duration    time.Duration
	// TTFT is the time to first token (issues #856, #2594): from the gateway receiving the request to the first chunk
	// it streamed that carried output of any kind, reasoning, answer text or a tool call, as vLLM's benchmark times
	// the first token (benchmarks/lib/endpoint_request_func.py, _choice_has_streamed_output) and Artificial
	// Analysis counts the first reasoning token; a chunk with only a role or metadata does not count. nil for an
	// answer that is not a stream, or a stream that sent no output.
	TTFT *time.Duration
	// FirstAnswer is the time to first answer token (issue #2594, Artificial Analysis methodology v3.0): to the first
	// chunk of answer text or a tool call, recorded only when reasoning chunks came before it; nil otherwise, when
	// it equals TTFT or the stream did not show its reasoning.
	FirstAnswer *time.Duration
	// reasoned says a reasoning chunk was streamed, for FirstAnswer.
	reasoned bool
	// noAccount says no target was tried for want of an account left (ErrNoAccount), for CompleteStream's caller.
	noAccount bool
	CreatedAt time.Time
	// started is when the gateway received the request, for TTFT.
	started time.Time
	// PrefixDivergedAt is the 0-based index of the first message whose hash differed from the previous Claude chat
	// request on the same key and account within the hour (issue #2549); nil when there was no prior request or the
	// shared prefix was identical. PromptMessages is the number of messages in that request.
	PrefixDivergedAt *int64
	PromptMessages   *int64
	// Kind tells an agent's turn from a side request and the control plane's own call (issue #2661); empty for a
	// request that is not a model's turn (speech, an image, a search).
	Kind RequestKind
	// Source says who reported the row (issue #2118): UsageSourceGateway for a request the gateway served, UsageSourceWorker for
	// a turn of a worker that called its model from its node.
	Source UsageSource
	// serving is the model Model names, as the request read it; nil for one that names none of the gateway's models. The
	// owner may edit or delete it before the row is priced (issue #2872).
	serving *Model
	// cut is a plain answer's body ending before its length, which the in-process caller is told (CompleteStream).
	cut error
	// failure is why the attempt just made failed, which MovedOnReason keeps if the request moves on.
	failure string
	// trackTPM says this key has a configured TPM limit so recordUsage updates the in-memory sliding window.
	trackTPM bool
	// omitErrorText suppresses upstream error text and moved-on reasons when persisting this row (issue #2008).
	omitErrorText bool
}

// streamed notes a chunk of a streamed answer that reached the client at now, with the output it carried.
func (u *Usage) streamed(now time.Time, out streamOutput) {
	if out == outputNone || u.started.IsZero() {
		return
	}

	at := max(now.Sub(u.started), 0)
	if u.TTFT == nil {
		u.TTFT = &at
	}

	switch {
	case out == outputReasoning:
		u.reasoned = true
	case u.reasoned && u.FirstAnswer == nil:
		u.FirstAnswer = &at
	}
}

// MinThroughputTokens is the fewest output tokens an answer has to count toward the aggregate tokens a second:
// OpenRouter leaves "very short completions" out of its throughput aggregates without saying how short
// (docs, Latency and Performance), and InferenceBench, the one methodology found that names a number, excludes
// "responses shorter than 20 output tokens" (inferencebench.dev/methodology).
const MinThroughputTokens = 20

// TokensPerSecond is the output tokens, reasoning included, over the request's full duration, its time to first
// token included, as OpenRouter's throughput ("output tokens divided by the time from sending the request to the
// provider until the response ends") and Artificial Analysis's output speed (methodology v3.0) measure one request;
// false when the request was not a stream, its counts were estimated, it had no output, or it took no time.
func (u *Usage) TokensPerSecond() (float64, bool) {
	if !measuredSpeed(u.Duration, u.TTFT, u.Tokens.Estimated, u.Tokens.Completion) {
		return 0, false
	}

	return float64(u.Tokens.Completion) / u.Duration.Seconds(), true
}

// measuredSpeed says a request's tokens a second is a measurement: a stream with output whose tokens were reported.
func measuredSpeed(duration time.Duration, ttft *time.Duration, estimated bool, completion int64) bool {
	return ttft != nil && !estimated && completion > 0 && duration.Milliseconds() > 0
}

// countsTowardThroughput says an answered request counts toward the aggregate tokens a second.
func countsTowardThroughput(duration time.Duration, ttft *time.Duration, estimated bool, completion int64) bool {
	return measuredSpeed(duration, ttft, estimated, completion) && completion >= MinThroughputTokens
}

func flag(b bool) int64 {
	if b {
		return 1
	}

	return 0
}

// refusedForPolicy says a provider's error body is its refusal for its safety policy (issue #1413), read from the
// parsed body: one of its codes, else the refusal words of its structured message (issue #1717).
func refusedForPolicy(body []byte) bool {
	return policyrefusal.OfCodes(providerCodes(body)...) != policyrefusal.None ||
		policyrefusal.OfWords(structuredErrorText(string(body))) != policyrefusal.None
}

// recordUsage stores one request's record.
func (s *Service) recordUsage(ctx context.Context, u Usage) error {
	if u.omitErrorText {
		ctx = context.WithValue(ctx, omitErrorTextKey{}, true)
	}

	u.Error = persistedUpstreamText(ctx, u.Error)
	u.MovedOnReason = persistedUpstreamText(ctx, u.MovedOnReason)
	if !omitUpstreamText(ctx) && u.Error == "" {
		u.Error = defaultError(u.Outcome)
	}

	s.price(ctx, &u)
	u.Effort = usageEffort(s.providerKindFor(ctx, nil, u.Provider, u.Model), u.Effort, u.UpstreamModel, u.Model)

	if s.limiter != nil && u.trackTPM {
		s.limiter.recordTokens(u.KeyID, s.clock.Now(), u.Tokens.Prompt+u.Tokens.Completion)
	}

	ended := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ended = false

		if err := q.InsertGatewayUsage(ctx, store.InsertGatewayUsageParams{
			ID: s.newID("gwu"), KeyID: u.KeyID, Model: u.Model, Provider: u.Provider, UpstreamModel: u.UpstreamModel,
			Stream: flag(u.Stream), Attempts: int64(u.Attempts), Outcome: string(u.Outcome), Status: int64(u.Status),
			PromptTokens: u.Tokens.Prompt, CompletionTokens: u.Tokens.Completion, CachedTokens: u.Tokens.Cached,
			ReasoningTokens: u.Tokens.Reasoning, Estimated: flag(u.Tokens.Estimated),
			DurationMs: u.Duration.Milliseconds(), AccountID: u.AccountID, Error: clip(u.Error, maxErrorText),
			CacheWriteTokens: u.Tokens.CacheWrite, CacheWrite1hTokens: u.Tokens.CacheWrite1h,
			CostMicros: nullable(u.CostMicros), PricedModel: u.PricedModel, AudioMs: u.Audio.Milliseconds(),
			Characters: u.Characters, WebSearches: u.WebSearches, Images: u.Images, TtftMs: ttftMs(u.TTFT),
			FirstAnswerMs: ttftMs(u.FirstAnswer),
			VideoID:       u.VideoID, VideoRev: int64(u.VideoRev), CoolingCode: string(u.CoolingCode), Refusal: u.Refusal,
			MovedOnReason: clipMovedOnReason(u.MovedOnReason, maxErrorText), Now: now,
			Effort: nullableText(u.Effort), ThinkingDropped: nullable(u.Tokens.ThinkingDropped),
			PrefixDivergedAt: nullable(u.PrefixDivergedAt), PromptMessages: nullable(u.PromptMessages),
			RequestKind: string(u.Kind),
		}); err != nil {
			return fmt.Errorf("recording usage: %w", err)
		}

		if err := q.AddGatewayUsageDaily(ctx, daily(u, now)); err != nil {
			return fmt.Errorf("adding usage to the daily ledger: %w", err)
		}

		// An answer ends the word that every account of its model rests, as CLIProxyAPI clears an auth's cooldown on
		// its first success (sdk/cliproxy/auth/conductor_cooldown.go, clearAuthStateOnSuccess; issue #2401).
		if u.Outcome == OutcomeOK && u.Model != "" {
			n, err := q.EndModelCooling(ctx, store.EndModelCoolingParams{
				Model: u.Model, Started: now - u.Duration.Milliseconds(),
			})
			if err != nil {
				return fmt.Errorf("ending the wait of model %s: %w", u.Model, err)
			}

			ended = n > 0
		}

		return nil
	})
	if err == nil && ended && u.AccountID != "" && s.modelServed != nil {
		s.modelServed(ctx, u.AccountID)
	}

	return err
}

// clipMovedOnReason compacts a request's moved-on reasons to fit within limit runes: identical reasons are counted in
// first-seen order (`reason ×N`), and if the joined reasons still exceed limit, any missed first-event deadline that
// clipping would drop is kept at the end within the limit (issue #1817).
func clipMovedOnReason(raw string, limit int) string {
	if raw == "" {
		return ""
	}

	entries := countMovedOnReasons(raw)
	joined := strings.Join(entries, movedOnSeparator)
	if utf8.RuneCountInString(joined) <= limit {
		return joined
	}

	sepRunes := utf8.RuneCountInString(movedOnSeparator)
	var kept, lostDeadlines []string
	offset := 0
	for i, entry := range entries {
		if i > 0 {
			offset += sepRunes
		}
		offset += utf8.RuneCountInString(entry)
		if offset > limit && strings.Contains(entry, errNoFirstEvent.Error()) {
			lostDeadlines = append(lostDeadlines, entry)
			continue
		}
		kept = append(kept, entry)
	}

	if len(lostDeadlines) == 0 {
		return clip(joined, limit)
	}

	suffix := lostDeadlines[0]
	suffixRunes := utf8.RuneCountInString(suffix)
	for _, d := range lostDeadlines[1:] {
		add := sepRunes + utf8.RuneCountInString(d)
		if suffixRunes+add+sepRunes+1 > limit {
			break
		}
		suffix += movedOnSeparator + d
		suffixRunes += add
	}

	prefixLimit := limit - sepRunes - suffixRunes - 1
	prefix := strings.Join(kept, movedOnSeparator)
	if prefixLimit <= 0 || prefix == "" {
		return clip(suffix, limit)
	}
	if utf8.RuneCountInString(prefix) <= prefixLimit {
		return prefix + movedOnSeparator + suffix
	}

	return clip(prefix, prefixLimit) + movedOnSeparator + suffix
}

func countMovedOnReasons(raw string) []string {
	parts := strings.Split(raw, movedOnSeparator)
	order := make([]string, 0, len(parts))
	counts := make(map[string]int, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		if counts[part] == 0 {
			order = append(order, part)
		}
		counts[part]++
	}

	out := make([]string, 0, len(order))
	for _, reason := range order {
		if counts[reason] > 1 {
			out = append(out, fmt.Sprintf("%s ×%d", reason, counts[reason]))
		} else {
			out = append(out, reason)
		}
	}

	return out
}

const dayMs = int64(24 * time.Hour / time.Millisecond)

// daily is one request as the ledger counts it (issue #856): on its UTC day,
// and its speed only when it was answered.
func daily(u Usage, now int64) store.AddGatewayUsageDailyParams {
	p := store.AddGatewayUsageDailyParams{
		Day: now - now%dayMs, KeyID: u.KeyID, Model: u.Model, Provider: u.Provider, UpstreamModel: u.UpstreamModel,
		AccountID: u.AccountID, Effort: u.Effort, Failed: flag(u.Outcome.failed()),
		ClientGone: flag(u.Outcome == OutcomeClientGone),
		NoAccount:  flag(u.Outcome == OutcomeNoAccount), Estimated: flag(u.Tokens.Estimated),
		PromptTokens: u.Tokens.Prompt, CompletionTokens: u.Tokens.Completion, CachedTokens: u.Tokens.Cached,
		ReasoningTokens: u.Tokens.Reasoning, CacheWriteTokens: u.Tokens.CacheWrite, WebSearches: u.WebSearches,
		AudioMs: u.Audio.Milliseconds(), Characters: u.Characters, Images: u.Images,
		PolicyRefusals: flag(u.Refusal == RefusalPolicy),
	}

	if u.CostMicros != nil {
		p.CostMicros = *u.CostMicros
	} else if u.Tokens.Prompt+u.Tokens.Completion+u.WebSearches+u.Audio.Milliseconds()+u.Characters > 0 {
		p.Unpriced = 1
	}

	if u.Outcome != OutcomeOK {
		return p
	}

	p.Ok, p.OkDurationMs = 1, u.Duration.Milliseconds()

	if u.TTFT != nil {
		p.TtftMs, p.TtftCount = u.TTFT.Milliseconds(), 1
	}

	if countsTowardThroughput(u.Duration, u.TTFT, u.Tokens.Estimated, u.Tokens.Completion) {
		p.ThroughputMs, p.ThroughputTokens = u.Duration.Milliseconds(), u.Tokens.Completion
	}

	return p
}

// failed says the request failed: the provider refused it, none answered, or
// the answer ended early. A client that left is not the gateway's failure.
func (o Outcome) failed() bool {
	return o == OutcomeUpstreamError || o == OutcomeTransportError || o == OutcomeTruncated
}

func ttftMs(d *time.Duration) sql.NullInt64 {
	if d == nil {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: d.Milliseconds(), Valid: true}
}

// ListUsage returns the latest requests the gateway served, newest first.
func (s *Service) ListUsage(ctx context.Context, limit int) ([]Usage, error) {
	if limit <= 0 {
		limit = 50
	}

	rows, err := s.read().ListGatewayUsage(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("listing usage: %w", err)
	}

	out := make([]Usage, 0, len(rows))
	kinds := map[string]string{}
	for _, r := range rows {
		kind := s.providerKindFor(ctx, kinds, r.Provider, r.Model)
		out = append(out, usageOf(r, kind))
	}

	return out, nil
}

// usageOf is a stored row as a record.
func usageOf(r store.ListGatewayUsageRow, kind string) Usage {
	modelBase := ""
	if base, _, ok := prices.AntigravityVariant(kind, r.Model); ok {
		modelBase = base
	}

	return Usage{
		ID: r.ID, KeyID: r.KeyID, KeyName: r.KeyName, Model: r.Model, Provider: r.Provider,
		UpstreamModel: r.UpstreamModel, Stream: r.Stream == 1, Attempts: int(r.Attempts),
		Outcome: Outcome(r.Outcome), Status: int(r.Status), AccountID: r.AccountID, Error: r.Error,
		CostMicros: fromNullable(r.CostMicros), PricedModel: r.PricedModel,
		Tokens: Tokens{
			Prompt: r.PromptTokens, Completion: r.CompletionTokens, Cached: r.CachedTokens,
			CacheWrite: r.CacheWriteTokens, CacheWrite1h: r.CacheWrite1hTokens, Reasoning: r.ReasoningTokens,
			Estimated: r.Estimated == 1, ThinkingDropped: fromNullable(r.ThinkingDropped),
		},
		Audio:            time.Duration(r.AudioMs) * time.Millisecond,
		Characters:       r.Characters,
		VideoID:          r.VideoID,
		VideoRev:         int(r.VideoRev),
		WebSearches:      r.WebSearches,
		Images:           r.Images,
		Duration:         time.Duration(r.DurationMs) * time.Millisecond,
		TTFT:             ttftOf(r.TtftMs),
		FirstAnswer:      ttftOf(r.FirstAnswerMs),
		CoolingCode:      CoolingCode(r.CoolingCode),
		MovedOnReason:    r.MovedOnReason,
		Refusal:          r.Refusal,
		Effort:           usageEffort(kind, r.Effort.String, r.UpstreamModel, r.Model),
		ModelBase:        modelBase,
		PrefixDivergedAt: fromNullable(r.PrefixDivergedAt),
		PromptMessages:   fromNullable(r.PromptMessages),
		Source:           UsageSource(r.Source),
		Kind:             RequestKind(r.RequestKind),
		CreatedAt:        time.UnixMilli(r.CreatedAt).UTC(),
	}
}

func ttftOf(ms sql.NullInt64) *time.Duration {
	if !ms.Valid {
		return nil
	}

	d := time.Duration(ms.Int64) * time.Millisecond

	return &d
}

// openAIUsage is the usage object of an OpenAI chat completion or chunk.
type openAIUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
		// The one-hour part of the cache write, where the chat route's
		// Claude usage and LiteLLM carry it (issue #448).
		CacheCreationTokenDetails struct {
			Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation_token_details"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	// ThinkingDropped is the chat route's Claude count (claude.Usage), outside OpenAI's shape.
	ThinkingDropped *int64 `json:"thinking_dropped"`
}

// merge keeps the largest count seen and reports whether raw held a usage
// object. Some OpenAI-compatible upstreams report usage on every chunk as it
// grows (vLLM's continuous usage), so the last frame is not always the total
// (Bifrost, core/providers/openai/openai.go).
func (t *Tokens) merge(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}

	var u openAIUsage
	if json.Unmarshal(trimmed, &u) != nil {
		return false
	}

	t.Prompt = max(t.Prompt, u.PromptTokens)
	t.Completion = max(t.Completion, u.CompletionTokens)
	t.Cached = max(t.Cached, u.PromptTokensDetails.CachedTokens)
	t.Reasoning = max(t.Reasoning, u.CompletionTokensDetails.ReasoningTokens)
	t.CacheWrite = max(t.CacheWrite, u.CacheCreationInputTokens)
	t.CacheWrite1h = max(t.CacheWrite1h, u.PromptTokensDetails.CacheCreationTokenDetails.Ephemeral1hInputTokens)

	if u.ThinkingDropped != nil && (t.ThinkingDropped == nil || *u.ThinkingDropped > *t.ThinkingDropped) {
		dropped := *u.ThinkingDropped
		t.ThinkingDropped = &dropped
	}

	return true
}

// estimate fills counts the provider did not report from the sizes of what
// was sent and received: bytes divided by four, at least one.
func (t *Tokens) estimate(requestBytes, responseBytes int) {
	rough := func(n int) int64 {
		if n == 0 {
			return 0
		}

		return max(int64(n/4), 1)
	}

	if t.Prompt == 0 && rough(requestBytes) > 0 {
		t.Prompt, t.Estimated = rough(requestBytes), true
	}

	if t.Completion == 0 && rough(responseBytes) > 0 {
		t.Completion, t.Estimated = rough(responseBytes), true
	}
}
