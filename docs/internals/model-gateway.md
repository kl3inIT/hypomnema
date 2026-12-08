# Model gateway

`internal/controlplane/modelgateway` is the control plane's unified model gateway ([ADR](../decisions/2026-11-10-model-gateway.md)).
It is the sole reader and writer of the `gateway_*` tables and serves OpenAI-compatible (`/v1/chat/completions`,
`/v1/responses`), Anthropic-compatible (`/v1/messages`), image, audio, and web-search capabilities behind virtual keys.

## Ownership and credential boundary

- **Subscription credentials never leave the control plane.** OAuth and subscription tokens (Claude, Codex, Antigravity)
  live in `vault` and are refreshed by `internal/controlplane/subscription`. Workers and Bots never receive raw
  subscription tokens; they call the gateway with a scoped virtual key (a Dispatch key or a chat's pi key).
- **Claude Code workers run through the gateway only.** Claude Code workers do not receive raw Claude subscription
  credentials on a node ([ADR](../decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md)).
- **Virtual keys are hashed and scoped.** Keys are stored as hashes (`bearertoken`), bound to allowed model names (or
  `*`), optional expiry, and limits (`key_limits.go`, `key_routing.go`). Undeclared model names are refused.

## Routing, adapters, and translation

- **Ordered target lists.** Each public model name maps to an ordered list of `(provider, upstream_model)` targets.
  Adapters translate between wire formats without leaking vendor quirks into callers:
  - `modelgateway/claude`: Claude subscription and Anthropic Messages format.
  - `modelgateway/codex`, `modelgateway/codexmodels`, `modelgateway/responseschat`: Codex subscription and Responses API
    translation.
  - `modelgateway/antigravity`, `internal/controlplane/cloudcode`, `agy_adapter.go`: Antigravity / Cloud Code format,
    schema cleaning, quota-group tracking (`antigravity_quota_group.go`), and 429 guards.
  - `modelgateway/opencodefree`, `opencode_adapter.go`, `qoder_adapter.go`, `anthropic_compatible.go`: OpenAI- and
    Anthropic-compatible providers.
- **Sticky fallback and circuit breaking.** When a target hits rate limits, transient transport failures, or quota
  exhaustion, `cooling.go`, `modelbreaker.go`, and `fallback_sticky.go` cool the failing account/target and fall back to
  the next eligible target while preserving sticky routing for healthy streams. A Bot chat is pinned to its fallback
  (`fallback_sticky.go`) only when its primary refused this request for a rate or usage limit; the pin ends 10 minutes
  idle or 30 minutes after it was made, and its use never moves that time (OpenClaw's sticky rate-limit fallback,
  issue #2282). Without a pin each request tries the primary first, which cooling skips until its rest ends.
- **A model cools for every key only when every account that serves it rests.** `gateway_model_cooling`, which the
  scheduler reads to hold work on a model, is written when no target of the model answered because every usable
  account rests (and never for a key limited to some accounts), until the first of them is free again
  (`coolingResponse`, `recordResponsesCooling`, `FirstFree`). One account at its limit while another serves writes
  nothing (issue #2401).
- **SSRF protection on compatible providers.** Custom OpenAI-/Anthropic-compatible provider base URLs pass through
  `compatible_ssrf.go` and `egress.go` so user-configured providers cannot target loopback or private networks unless
  explicitly permitted.

## Error classification and invariants

- **Context-window vs rate-limit errors.** `internal/shared/contextwindow` and `context_guard.go` detect prompt-too-long
  errors consistently across gateway adapters and node runtimes so callers compact or fail fast instead of burning
  fallback targets or retries.
- **agy's prompt cap.** `agy` keeps only the head of a prompt past about 192,000 bytes and says nothing. The node
  refuses a longer folded prompt as `context_overflow` (`internal/node/agy` `checkPromptSize`, counting the longer of
  the folds with and without images), and a model served through `agy` reports `AgyContextWindow` as its window, also
  when nothing else gives it one (`attributes.go`), so clients compact before the cap (issue #2277).
- **One agy session per conversation.** The cap is on one prompt, not on a session. A node keeps the agy session of
  each conversation (`AgyRequest.Session`, the gateway's `chatSession`) on the account's warm worker and sends it only
  the messages after those it holds (`internal/node/agy/session.go`). A history it did not see (compacted, edited), or
  a session that ended with its worker, is a full fold on a new session, under the cap. The gateway keeps a
  conversation on one account and sends its turns back to the node that served it last (`agyState.order`).
- **Reset-wait parsing.** `internal/shared/resetwait` parses provider `"Resets in ..."` notices identically on the
  gateway and on nodes (`agy`) so cooldown windows match vendor reset times.
- **Client cancellation is not an upstream fault.** `caller_left.go` distinguishes caller disconnects from upstream
  failures so an aborted client request does not trip circuit breakers or cool a healthy account.
- **Account refusal and verification.** `claude_refused.go` and orchestration's `account_refused.go` /
  `account_verification.go` isolate policy refusals and account-level blocks from transient errors so bad accounts are
  taken out of rotation instead of retried in a loop.

## Usage ledger and pricing

- **Per-key metering and By Task aggregation.** Every attempt and completed call (chat, responses, messages, images,
  audio, web search) is recorded in the usage ledger (`usage.go`, `usage_ledger.go`, `metered_*.go`) against the calling
  key, Dispatch, or chat. The By Task view (`clientapi/gateway_usage.go`, `usage_report.go`, `ListUsageByTask`)
  aggregates both `gateway` and `worker` sources per Dispatch or Bot chat over the retained 31-day window using the
  `gateway_usage_created` index. Keys of chats deleted before migration `00261_gateway_keys_deleted_chat_id.sql` have
  `deleted_chat_id = NULL` and are intentionally left unbackfilled (each chat key carries its own random `chat-*` name
  from `AddChatKeyUnder`, not the chat ID), aging out with the 31-day retention window.
- **Generated price book (`modelgateway/prices`).** Model pricing, context windows, output limits, and capabilities come
  from `models.dev` via the generator under `prices/gen/`. Do not hand-edit generated price tables.
- **Effort of a request (issue #2174).** `gateway_usage.effort` (nullable, no backfill) and `gateway_usage_daily.effort`
  (empty string for rows without one) hold the level an Antigravity variant's name states (which wins over any body
  field; `prices.AntigravityVariant`, shared with role routing, strips any `provider/` prefix and matches `-low`,
  `-medium`, `-high` or `-xhigh` for `antigravity_subscription`), else the effort the request body asked for
  (`reasoning_effort`, `reasoning.effort`, `output_config.effort`; `effort.go`). Rows keep the full upstream id. The
  Usage page groups the model breakdown by base model (`base`, `effort` on each by-model group, one group per model and
  effort in every period including 90d/12m), expands to the per-effort split, and shows a dash for no effort; filters
  still take the full id.
