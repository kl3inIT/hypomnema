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
  `*`), optional expiry, and limits (`key_limits.go`, `key_routing.go`). Undeclared model names are refused. A
  Dispatch's key covers every gateway model (`*`, issue #2400), as a chat's key does when the Bot names none; the
  worker's runtime still starts with the Dispatch's own model, and each request's usage is recorded under the Dispatch
  with the model actually called. Every Dispatch gets its key, whatever its runtime: a native agy worker, which signs
  in to Google itself, too (issue #2557). The node puts it in every worker's environment as `HYPOMNEMA_GATEWAY_URL`
  and `HYPOMNEMA_GATEWAY_KEY` (`runner.GatewayEnv`), for evals and scripts; agy's own CLI gets no model key.
  Offline benchmark keys (`AddBenchmarkKey`) remain explicit-only.

## Routing, adapters, and translation

- **Ordered target lists.** Each public model name maps to an ordered list of `(provider, upstream_model)` targets.
  Adapters translate between wire formats without leaking vendor quirks into callers:
  - `modelgateway/claude`: Claude subscription and Anthropic Messages format.
  - `modelgateway/codex`, `modelgateway/codexmodels`, `modelgateway/responseschat`: Codex subscription and Responses API
    translation.
  - `modelgateway/antigravity`, `internal/controlplane/cloudcode`, `agy_adapter.go`: Antigravity / Cloud Code format,
    schema cleaning, quota-group tracking (`antigravity_quota_group.go`), and 429 guards.
  - `modelgateway/googleinteractions`, `google_ai_ultra_adapter.go`: Google AI Ultra per-user quota Interactions API
    (`/v1beta/interactions:createPerUserQuota`), RFC 9449 DPoP-bound refresh tokens (`subscription/dpop.go`,
    `subscription/google_ai_ultra.go`), 3-way 429 allowance cooldown, and fixed 5-model catalog (separate from
    Antigravity). Sign-in ships opencode's Desktop OAuth client as a built-in default (issue #2856);
    `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID` and `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET` override it when set.
  - `modelgateway/opencodefree`, `opencode_adapter.go`, `qoder_adapter.go`, `anthropic_compatible.go`: OpenAI- and
    Anthropic-compatible providers.
- **OpenRouter's chat models are served beside its decision models** (issue #2679). `openrouter_adapter.go` passes a
  chat body to OpenRouter's `/api/v1/chat/completions` with the account's Bearer key, as 9router-go and OmniRoute do,
  and a model OpenRouter's catalog says is free costs 0. A 429 rests that model on the key until the later of
  `X-RateLimit-Reset` and `Retry-After` (issue #2683), kept whole rather than cut to two hours since the free daily
  quota resets up to a day on, the key
  still serving its other models, as OmniRoute locks the exact model on a connection; a refused key or spent credit
  rests the key, and a 401 marks it refused. The key's free models' daily requests
  (`free_model_daily_requests` of `GET /api/v1/key`) are the account's **day** window, resetting at midnight UTC.
- **An OpenRouter provider serves free models only, by default** (issue #2684). One check says a catalog row is
  free (`prices.CatalogFree`, OmniRoute's `payloadFreeEvidence.ts` order): an explicit `isFree`/`is_free`/`free` flag
  wins both ways, else a `:free` id, else a zero `prompt` and `completion` price with no positive price elsewhere in
  `pricing`. While the provider's option is on (it is unless listed in `paid_model_providers`), the hourly update
  makes its list only the free models, paid ones going even when a profile uses one (`ReplaceProviderModels`); until
  then every listing (the provider page, the pickers, `GET /v1/models`) leaves out a stored provider model the catalog
  does not say is free, as OmniRoute filters a free-only connection when it reads it. A gateway alias whose targets are
  all refused by a free-only OpenRouter provider is left out of `ModelsFor` / `GET /v1/models` and the pickers, while
  the owner's own lists (`GET /gateway/models`, the provider page, `gateway models list`) keep it marked
  `hidden_by_free_models_only` (issues #2688, #2707). The gateway refuses any other model of
  it before OpenRouter is asked (`upstreamFor`, `model_not_served`), a model the catalog does not name too, and a
  request whose OpenRouter fallback list (`models`) names one (`freeFallbacks`), since OpenRouter bills the model it
  falls back to. The option is the "Free models only" switch on the provider's page, or
  `PUT /providers/{name}/free-models-only`, which makes the list again at once.
- **Combos (issue #2868).** A combo is a model of the gateway's table whose targets fall from one provider to the
  next, such as OpenCode Free and then OpenCode Go for the same model. A new name made in the table is bare
  (`^[A-Za-z0-9_.-]{1,100}$`, `newModelNamePattern`; not `.` or `..`, `isModelName`), since a slash
  reads as `<provider>/<model>` to a worker's wire (`profilestore.ModelAPITx`); a name the table already holds with
  one stays. A key takes every name a model may have (`isModelName`). The owner makes one with
  `gateway models apply`, `POST /gateway/models` (`CreateTargets`: a new name only, 409 for one the table holds,
  checked by the write itself, issue #2923) or `PUT /gateway/models/{model}` (`SetTargets`: makes it, or gives it the
  targets in order and keeps the rest of its YAML) and removes it with `DELETE /gateway/models/{model}`;
  `GatewayModel.in_table` says a model is a table row. An edit of targets or attributes is stored only over the YAML it read, and made again otherwise
  (`editModel`), and a write that breaks a reviewer's chain naming the combo is refused (`CheckReviewerComboTx`). On
  the web, Settings → Combos (`web/src/features/models/combos-*.tsx`, issue #2052) lists, makes, reorders and deletes
  them; a target whose provider's catalog (its own models in `GET /gateway/models`) lists other models but not it is
  marked "Not offered", and nothing is marked for a provider the catalog lists none of (OmniRoute's fail-open rule).
  The profile and Bot model pickers offer each combo under every `model_gateway` provider. Every request starts at
  target 0; a resting target is skipped and counts as an attempt. The move happens only before the first SSE event
  (`first_event.go`) and only on a code that moves on (`codeMovesOn`), never on a plain 400 or a context-too-long.
  Free answers chat-only models on chat completions and Muse Ember on Responses, and Go serves the client's chat
  request on the model's own wire, so a combo works for omp, which speaks chat completions for a bare name.
  `/v1/responses` does not serve OpenCode Free targets, so a Codex client of a combo reaches only its Go target. How a
  chain entry names one: [orchestration.md](orchestration.md).
- **In-process calls** (`complete.go`, `complete_stream.go`): `Complete` returns a whole answer through its own walk
  of the targets; `CompleteStream` (issue #3006) is served by the streamed chat route itself (`serveChat`), reading
  what the route writes, so targets, breakers and the move before the first event are an HTTP client's, except that a stream that ends before
  its first event also moves on: the caller has been told nothing yet. A stream that fails after its first event is an
  error even when no text came. It adds no time limit to the caller's context.
- **Sticky fallback and circuit breaking.** When a target hits rate limits, transient transport failures, or quota
  exhaustion, `cooling.go`, `modelbreaker.go`, and `fallback_sticky.go` cool the failing account/target and fall back to
  the next eligible target while preserving sticky routing for healthy streams. A Bot chat is pinned to its fallback
  (`fallback_sticky.go`) only when its primary refused this request for a rate or usage limit; the pin ends 10 minutes
  idle or 30 minutes after it was made, and its use never moves that time (OpenClaw's sticky rate-limit fallback,
  issue #2282). Without a pin each request tries the primary first, which cooling skips until its rest ends.
- **A model-wide wait ends when the model can serve again** (issue #2401). `gateway_model_cooling`, which the
  scheduler reads to hold work on a model, is written when every account of the model rests, until the first is free.
  It ends early when a request on the model is answered (`recordUsage`, `EndModelCooling`, as CLIProxyAPI's
  `clearAuthStateOnSuccess`), or when an account serving it becomes usable again: its usage-limit rest ended by the
  owner, a reset or a fresh limits reading (`orchestration.EndUsageCooldown`), or a fresh reading with every window
  below 100 % while it rests for nothing (`orchestration.AccountUsableAgain`). The Tasks the wait held through their
  own Dispatch's reset go on too: the answering account (`WithModelServed`, `orchestration.AccountServed`), or the
  usable one while a Task is still held, is marked freed, which makes their wait stale (`placement.freedSince`). A
  wrong release costs one refused request, which writes the wait again.
- **One store for an account's rest** (issue #2401). A limits reading, an answer's rate-limit headers (`NoteAnswer`)
  or the history read back at startup (`LoadLimitHistory`) with the 5-hour or weekly window used up writes a
  `usage_limit` rest until that window's reset into `account_cooldowns`, its reason naming the window
  (`subscription.keepExhaustedRest`), so the scheduler and `accounts list` show what the page and the gateway use.
  A fresh reading with every window below 100 % ends a `usage_limit` rest by itself, with the effects of "Use again
  now" (#1438, `subscription.afterReading`). Antigravity quota refusals with a known group also write to
  `account_group_cooldowns`, the same store workers use. The owner or a fresh reading can end each group's
  `usage_limit` rest once its own windows have quota left. The release compares the stored revision and clears that
  group's waits. Automatic release allows one attempt for the same reset window, with five minutes of tolerance
  for relative reset times, until a fresh reading observes exhaustion or a new reset cycle (#3052).
  Refusal-time readings (`RefreshLimits`, `QuotaCutoffUntil`, `UsedUpUntil`) leave cooldowns alone.
- **A warm Claude conversation stays on its account** (issue #2547). Its account leaves it only on a refusal or a
  used-up window; the reserve steers only new conversations (`subscription/rank.go`; other runtimes keep omp's
  reserve eviction). Its pin, by session and by the digest of its newest prefix, is stored in `subscription_pins`
  (`subscription/pins.go`), so a restart, or a resumed Bot chat under a new pi key, finds the account by session or
  by prefix (`modelgateway/prefix.go`). Each choice logs `subscription.account_chosen` with its reason, and each
  refusal by the provider that sends a request on to the next account logs `modelgateway.account_refused` with its
  status and one of the gateway's own codes (`unknown` for any other). An account passed over without asking the
  provider, as while its model rests, logs none.
- **A list of models read again holds no request** (issue #3018, `subscription.TokenFor`). A Codex or Antigravity
  request goes only to accounts whose own list has its model. After a start no list is known: the first request has
  them all read at once and waits for them. Later a list is read again after an hour, or five minutes after a read
  that failed. A pick first tries the accounts known to have the model, and waits for no list when one of them can be
  used. When none can (none has the model, or each was tried by this request, rests or cannot be renewed), it waits
  for the lists it had read again itself, and for those another pick or request has being read
  (`subscription.waitedAgain`), unless that account was tried or its last list has the model. An account Google wants
  verified is taken only once the read of its own list in flight ends, since that read uses its one retry. A read the
  request started is also waited for before an account in reserve is taken. A conversation waits rather than leave its
  account when that account is held back so, or when its own list is being read and the last one lacks the model or its
  token is due (`subscription.heldBack`). An Antigravity
  account near the end of its quota that the gateway holds back for last counts as tried. Every wait ends at the
  request's one deadline (`WithListDeadline`), and a refresh that failed before the wait is not tried again after it.
  An account whose list was never read is not a candidate until it is. A failed read logs
  `subscription.models_failed`.
- **A banned Antigravity account is off** (issue #2401). agy's policy failure takes the one account off
  (`account_refused`) with agy's own words, as a typed `TOS_VIOLATION` does (#1841); only an account that cannot be
  taken off rests a day.
- **Claude's signed thinking crosses the chat route** (issue #2528, `claude/reasoning.go`). The chat stream gives each
  `thinking` block as OpenRouter's `reasoning_details` entries (`reasoning.text` with its text and signature,
  `reasoning.encrypted` with a redacted block's data, format `anthropic-claude-v1`, and the `model` that wrote it), as
  well as `reasoning_content`. Entries on an assistant message become those blocks again, in order, before its text and
  tool calls; an entry without a signature or data, of another format, or of another model (a snapshot such as
  `claude-haiku-4-5-20251001` counts as its alias, though not as another dated snapshot) is dropped, so a fallback
  back to Claude sends only that model's blocks. A target of another vendor gets the request without the Claude entries
  (`forUpstream`). The caller's `anthropic-beta` lines (all of them) and `thinking.block_binding` are forwarded;
  Claude's `input_transformations` come back on the stream's finish frame, which every caller gets, and on the whole
  completion.
- **Opus 5.6 and Sonnet 5.6 drop thinking bound to a changed prefix** (issue #2890). Their API answers 400 when what
  comes before a thinking block has changed, so the gateway sends `thinking.block_binding.prefix_mismatch_behavior:
  "drop_block"` with its beta, on the chat route and on the Messages route of a client that is not Claude Code
  (`defaultBlockBinding`, `claude/reasoning.go`). A caller's own `block_binding` stays. Only adaptive thinking takes the
  field: a Messages caller's budget passes as it came and Claude refuses it, so `pi-models` tells pi to think
  adaptively on these two models and that thinking cannot be off (`forceAdaptiveThinking`, `clientcli/pimodels.go`).
  Another vendor's Messages API (`Plain`) is sent no beta and so no default.
- **Newer Claude models refuse what older ones took** (issue #2903, `claude/refusals.go`). On a Claude subscription:
  - A forced `tool_choice` (`any`, or a named tool) becomes `auto` on Opus and Sonnet 5.5 and 5.6, Fable and Mythos,
    keeping `disable_parallel_tool_use` (CLIProxyAPI, omp). The chat route also does this for another vendor's
    Messages API. A chat choice forced on an older model is sent with no thinking and no effort, as CLIProxyAPI does,
    since Claude refuses the two together; a Messages caller's own pair passes as it came.
  - On Opus 5.5, Opus and Sonnet 5.6 and Fable, which cannot stop thinking, the chat route's effort `none`/`off` is
    `low` (omp), and a Messages caller's `thinking: disabled` becomes adaptive at effort `low`, display omitted
    (CLIProxyAPI).
  - A 400 about strict tools (the schema keyword, or a strict-tool limit) is asked once more with no tool strict (pi).
    Only tools in Messages' shape can be strict here: the chat route sends no `function.strict`.
- **An answer that never matched its schema is not whole** (issue #2890). Claude's `schema_enforcement_failed` is
  `finish_reason: "length"` on the chat route, as on Anthropic's own chat completions API; the Messages route passes
  the stop reason as it is.
- **Opting out of Claude's automatic cache breakpoints** (issue #2551, `claude/cache.go`). A chat request carrying
  OpenRouter's `prompt_cache_options: {"mode": "explicit"}` (used by `deploy/coordinator/pi-compaction.mts` for one-off
  compaction summaries) skips the gateway's automatic 1-hour breakpoints while keeping any client-placed marks;
  `forUpstreamWith` keeps `prompt_cache_options` for OpenRouter (which supports it, issue #2572) and strips it before
  forwarding to other OpenAI-compatible vendors.
- **SSRF protection on compatible providers.** Custom OpenAI-/Anthropic-compatible provider base URLs pass through
  `compatible_ssrf.go` and `egress.go` so user-configured providers cannot target loopback or private networks unless
  explicitly permitted.
- **The client versions announced to vendors are bumped by hand** (issues #795, #2772), each with the headers and
  body its release changed, read in that release's code: Codex `codexCLIVersion` (`codex_adapter.go`) with
  `codexClientVersion` (`subscription/models.go`) and the bundled `codexmodels/models.json`; Claude Code
  `claude.CLIVersion` (`claude/cloak.go`, which the User-Agent and `cc_version` name) with
  `subscription/limits.go` `claudeLimitsUserAgent`; OpenCode Free `opencodefree.Version`; Antigravity
  `cloudcode` `fallbackVersion` and `changelists`, used only until the IDE's update manifest is read. Qoder's
  `qodercli/1.0.0` identity is 9router-go's, kept while qodercli 1.1's new protocol is not ported. Nothing updates
  them at run time.

## Error classification and invariants

- **Context-window vs rate-limit errors.** `internal/shared/contextwindow` and `context_guard.go` detect prompt-too-long
  errors consistently across gateway adapters and node runtimes so callers compact or fail fast instead of burning
  fallback targets or retries.
- **agy's prompt cap is on one prompt.** `agy` keeps only the head of one prompt past about 192,000 bytes and says
  nothing (`agyPromptWhole` in `internal/node/agy/turn.go`, measured, issue #2277). A session takes many prompts each
  under it, so a folded prompt longer than `agyPromptLimit` is **sent in parts on one session** (issue #2574,
  `segment.go`, from soyelmismo/hermes-antigravity-subscription `prompt.py`): cut on message boundaries, a message
  longer than a part cut at line boundaries with continuation markers; parts `1..N-1` ask for a bare `ACK`, which the
  node reads and drops, and part `N` is the turn, so only its answer and usage reach the client. A prompt of more
  than `maxSegments` (12) parts is `context_overflow`, as is one agy reports as too long, and the client compacts.
  The size is counted on the longer of the folds with and without images (`checkPromptSize`).
- **One agy session per conversation, resumed after its worker.** A node keeps the agy session of each conversation
  (`AgyRequest.Session`, the gateway's `chatSession`) on the account's warm worker and sends it only the messages
  after those it holds (`internal/node/agy/session.go`). It also writes each held session (id, model, tool-set digest,
  digests of the messages it holds, its last reply) to `hypomnema-agy-sessions.json` in the account's home, at most
  64 in all and 3 per conversation, for 6 hours (`resume.go`, from `session_registry.py`). A worker that ends (idle,
  a refreshed token, the node's restart) is followed by one that resumes the conversation's session, with
  `session/resume` where agy declares it, else `session/load` with its replay dropped (as `internal/node/acp`), and
  sends only the new messages. A resume that fails, names another session, or finds a history that was compacted or
  edited is a full fold on a new session, in parts when it is long. The gateway keeps a conversation on one account
  and sends its turns back to the node that served it last (`agyState.order`).
- **The gateway reports the provider's context window.** The Models page and `/v1/models` show the resolved window
  (`attributes.go`, issue #2657). Bot and Worker client configuration applies the 400,000-token cap (#1930).
  An agy route reports up to 460,000 for Gemini and 239,000 for other models, following agy's own checkpoint
  limits (#2574; soyelmismo/hermes-antigravity-subscription `README.md:58-60`).
- **Reset-wait parsing.** `internal/shared/resetwait` parses provider `"Resets in ..."` notices identically on the
  gateway and on nodes (`agy`) so cooldown windows match vendor reset times.
- **Client cancellation is not an upstream fault.** `caller_left.go` distinguishes caller disconnects from upstream
  failures so an aborted client request does not trip circuit breakers or cool a healthy account.
- **Account refusal and verification.** `claude_refused.go` and orchestration's `account_refused.go` /
  `account_verification.go` isolate policy refusals and account-level blocks from transient errors so bad accounts are
  taken out of rotation instead of retried in a loop. A disabled organization is read on a 400 as on a 403 (issue
  #2895).
- **A refusal of one model rests that model, not the account** (issue #2895). Claude's 429 "Usage credits are required
  for this model" (`claudeNeedsCredits`, code `billing`) and OpenCode Go's 400 for a model hosted outside the allowed
  regions (`openCodeRegionText`, code `auth`) rest the model on that account for an hour (`restModel`); the account
  serves its other models, and the resting one is not asked again meanwhile. An answer whose adapter read `auth` or
  `billing` sends the request to the next account whatever its status.

## Usage ledger and pricing

- **Per-key metering and By Task aggregation.** Every attempt and completed call (chat, responses, messages, images,
  audio, web search) is recorded in the usage ledger (`usage.go`, `usage_ledger.go`, `metered_*.go`) against the calling
  key, Dispatch, or chat. The By Task view (`clientapi/gateway_usage.go`, `usage_report.go`, `ListUsageByTask`)
  aggregates both `gateway` and `worker` sources per Dispatch or Bot chat over the retained 31-day window using the
  `gateway_usage_created` index. Keys of chats deleted before migration `00261_gateway_keys_deleted_chat_id.sql` have
  `deleted_chat_id = NULL` and are intentionally left unbackfilled (each chat key carries its own random `chat-*` name
  from `AddChatKeyUnder`, not the chat ID), aging out with the 31-day retention window.
- **Tokens by billing class and first-request size (issue #2518, `usage_tokens.go`).** `GET
  /gateway/usage/tokens?period=` and `hypomnema usage tokens` read the request rows (24h, 7d, 30d) and split each role
  × runtime × model and each Bot × model into uncached input (`prompt_tokens` less cache reads and writes, which it
  includes), cache writes for 5 minutes and for an hour, cache reads and output. Rows a node reported (the native agy
  worker, source `worker`) count there, marked `reported`. The first request of each new Dispatch (role × runtime ×
  the Dispatch's model) and Bot chat is #2497's starting-cost query (`docs/research/2026-12-09-starting-cost.md`):
  answered, through the gateway, on the Dispatch's model, at least 1,000 prompt tokens, which skips omp's ~44-token
  side calls. A native agy Dispatch has no such request and counts as `unmeasured`. Codex's first request usually
  reads 0 from the cache because its cache is keyed by the session (`prompt_cache_key`, `codex/passthrough.go`), new
  for a new Dispatch; its later requests report cache reads (zm, 2026-12-09, 14 days: 686 of 1,033 first requests
  read 0, 2,635 of 45,549 later ones). The daily ledger still counts all workers under `workers`.
- **Generated price book (`modelgateway/prices`).** Model pricing, context windows, output limits, and capabilities come
  from `models.dev` via the generator under `prices/gen/`. Do not hand-edit generated price tables. Refresh it with
  `curl -sSo "$TMPDIR/api.json" https://models.dev/api.json` and `go run ./internal/controlplane/modelgateway/prices/gen
  "$TMPDIR/api.json" > internal/controlplane/modelgateway/prices/prices.json`; a model models.dev drops leaves the book.
- **Which price a request is counted at (issue #2405, `priceOf` in `attributes.go`).** A request's `cost_micros` is
  fixed when it is recorded (no repricing of old rows), at the first of: the model's own price (`price:` in a gateway
  model's YAML, dollars per million tokens, `0` included; a cache price left out is the input's); `0` when the
  target's provider is marked free (the `free_providers` table, kept apart from its YAML, shown as `Provider.free` in
  the API) or is OpenCode Free; the book's price for the public name, then the upstream model; `0` for an OpenRouter
  model its catalog says is free (`prices.CatalogFree`), or, where no catalog says, a model whose name says it is
  free (`opencode-free/…`, or ending `-free` or `:free`, `prices.IsFree`); else it stays unpriced. A model of the
  gateway's table is priced at the target that served (issue #2868): the book is read for the served upstream alone,
  and the alias's name neither prices it nor makes it free (issue #2872). A combo named `x-free` served by its paid Go
  target is counted at Go's price, and a paid target the book has no row for stays unpriced, never 0. The model is the
  one the request read, so a combo edited or deleted while it answers is priced as it was. The model's settings show
  the price with its `source` (`set`, `free_provider`, `models_dev`, `free_model`). Only a model of the gateway's
  table can set a price; a subscription's or a compatible provider's `<provider>/<model>` name takes its provider's
  mark instead. Search, audio and Qoder stay unpriced (per-request units, #304). From the owner's terminal: `hypomnema
  models price <gateway model> --input 0.5 --output 2 [--cache-read D] [--cache-write D]`, `hypomnema models price
  <gateway model> --clear`, and `hypomnema providers free <provider> on|off`; on the web, the model's Edit dialog and
  the "Free" switch on an API provider's page.
- **Effort of a request (issue #2174).** `gateway_usage.effort` (nullable, no backfill) and `gateway_usage_daily.effort`
  (empty string for rows without one) hold the level an Antigravity variant's name states (which wins over any body
  field; `prices.AntigravityVariant`, shared with role routing, strips any `provider/` prefix and matches `-low`,
  `-medium`, `-high` or `-xhigh` for `antigravity_subscription`), else the effort the request body asked for
  (`reasoning_effort`, `reasoning.effort`, `output_config.effort`; `effort.go`). A Messages body without
  `output_config.effort` gives it by its thinking: a budget's level (`claude.BudgetLevel`), `high` for adaptive
  (issue #2661). `Complete()` and `CompleteStream()` record their body's effort too. Rows keep the full upstream id. The
  Usage page groups the model breakdown by base model (`base`, `effort` on each by-model group, one group per model and
  effort in every period including 90d/12m), expands to the per-effort split, and shows a dash for no effort; filters
  still take the full id.
- **Kind of a request (issue #2661).** `gateway_usage.request_kind`: `turn` for a client's request that may use its
  tools and a worker's reported turn, `side` for one that offers none or bars them with `tool_choice: "none"`
  (string on chat/Responses, `{"type":"none"}` on Messages; omp's titles, compaction summaries and handoffs,
  first-use thinking probes), `internal` for `Complete()` and `CompleteStream()`, empty for older rows and non-chat endpoints. A check of
  launched vs recorded effort counts `turn` rows only. A turn run with tools disabled sends no tools and reads
  `side`; the body carries nothing to tell it from a side request.
- **A worker's effort ladder (issue #2661).** The node API puts the model's effort levels on the offer
  (`ModelEfforts`, `Service.WorkerEfforts`: the resolved attributes, else OpenCode's live list
  `capabilities.reasoning.effort`, else models.dev's OpenCode Go row). omp's `models.yml` declares them as
  `thinking: {mode: effort, efforts}` on chat/Responses and `{mode: anthropic-adaptive, efforts}` on Messages,
  in both cases only when the ladder is known, with `effortMap: {medium: high}` when the ladder has high but no
  medium (owner, 2026-12-12). The Messages mode is the one omp resolves for a Claude generation serving effort
  natively (omp `anthropic.kdl`, revision >=4.7); without a declared ladder it is left to omp's own derivation.
- **Thinking Claude dropped (issue #2528).** `gateway_usage.thinking_dropped` (nullable, no backfill) counts the
  `thinking_dropped` entries of a Claude chat answer's `input_transformations`: 0 when Claude read the whole history,
  NULL when the answer named none (another vendor, the Messages route).
- **Claude chat prefix divergence (issue #2549).** `claudePrefixes` (`claude_prefix.go`) keeps only per-message SHA-256
  hashes (never text, with `cache_control` stripped) for each `(key_id, account_id)` for an hour (matching Claude's warm
  window). `gateway_usage.prefix_diverged_at` (nullable, no backfill) records the 0-based index of the first message
  whose hash differed from the previous Claude chat request on the same key and account within the hour (NULL when
  there was no prior request or the shared prefix was identical); `gateway_usage.prompt_messages` records the request's
  message count.
- The daily clean-up (`Purge`) deletes in batches of 200, each its own transaction, so other writers get in between.
  It reads the revoked keys no request names on a read connection and checks the rule again in each batch. A batch
  stays deleted when a later one fails; the next clean-up does the rest. `gateway.purged` carries `duration_ms`.

