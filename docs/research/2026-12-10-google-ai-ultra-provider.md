# Google AI Ultra (`google-ai-ultra`) Provider Research & Design Proposal

Date: 2026-12-10

## Primary Sources Studied

All three references were updated to their latest upstream heads in `.tmp/` on 2026-12-10:

1. **`omp` (`can1357/oh-my-pi`, commit `925afcc839`)**
   - `packages/ai/src/registry/oauth/google-ai-ultra.ts`
   - `packages/ai/src/registry/oauth/dpop.ts`
   - `packages/ai/src/providers/google-interactions.ts`
   - `packages/ai/src/usage/google-ai-ultra.ts`
   - `packages/catalog/src/compat/rules/auth/google-ai-ultra.kdl`
   - `packages/catalog/src/compat/rules/providers/google-ai-ultra.kdl`
2. **`opencode` (`anomalyco/opencode`, commit `ed4b4676`)**
   - `packages/core/src/plugin/provider/google-ai-plan.ts`
   - `packages/core/src/oauth/dpop.ts`
   - `packages/ai/src/protocols/google-interactions.ts`
3. **`pi` (`badlogic/pi-mono`, commit `b097416cc`)**
   - `packages/ai/src/auth/oauth/google-ai-ultra.ts`
   - `packages/ai/src/api/google-interactions.ts`
   - `packages/ai/src/api/google-interactions-errors.ts`
   - `packages/ai/catalog/providers/google-ai-ultra.ts`
   - `packages/ai/src/providers/google-ai-ultra.ts`

---

## Cross-Reference Comparison

### 1. OAuth Flow & DPoP (RFC 9449)

| Aspect | `omp` | `opencode` | `pi` |
|---|---|---|---|
| Provider ID | `google-ai-ultra` (`google-ai-ultra.ts:38`) | `google-ai-plan` (`google-ai-plan.ts:17`) | `google-ai-ultra` (`providers/google-ai-ultra.ts:16`) |
| OAuth Client | Allowlisted Desktop client (`stencil-omp`, `google-ai-ultra.ts:39-44`); forks must register their own | Allowlisted Desktop client (`google-ai-plan.ts:26-28`) | Ships **no** client; takes `GoogleAiUltraClient { clientId, clientSecret }` (`oauth/google-ai-ultra.ts:15-22`) |
| Redirect URI | `http://127.0.0.1:<OS-port>/oauth2callback` (`google-ai-ultra.ts:314-319`), paste-code supported (`auth/google-ai-ultra.kdl:30`) | `http://127.0.0.1:<port>/oauth2callback` (`google-ai-plan.ts:263-269`) | `http://127.0.0.1:<OS-port>/oauth2callback`, plus remote paste-URL "Option B" (`oauth/google-ai-ultra.ts:160-209`) |
| PKCE + OIDC | S256 + `state` + `nonce`; validates `id_token` (`iss`, `aud`, `exp` 60s skew, `nonce`, `sub`, `email`) (`google-ai-ultra.ts:109-129,328-340`) | Same (`google-ai-plan.ts:272-284,324-334`); also sets `access_type: offline` | Same (`oauth/google-ai-ultra.ts:134-149,173-182`) |
| Scopes | `openid email profile https://www.googleapis.com/auth/generative-language.peruserquota` (`google-ai-ultra.ts:50-53`) | Same (`google-ai-plan.ts:31,276`) | Same (`oauth/google-ai-ultra.ts:26-27`) |
| Re-consent | Omit `prompt` by default; set `prompt=consent` only if prior sign-in lacked refresh token or quota scope (`google-ai-ultra.ts:342-346,370`) | Same (`google-ai-plan.ts:260,283,315-318`) | Omit `prompt` (`oauth/google-ai-ultra.ts:173-182`) |
| DPoP Key | ECDSA P-256 (`ES256`), generated per sign-in; private JWK `{kty, crv, x, y, d}` stored with credential; public JWK header has **only** `kty, crv, x, y` (no `ext`/`key_ops`); raw IEEE P1363 64-byte `r\|\|s` signature (DER rejected) (`dpop.ts:20-93`) | Identical (`oauth/dpop.ts:8-51`) | Identical (`oauth/google-ai-ultra.ts:38-98`) |
| DPoP Code Exchange | `jti = base64url(SHA-256(code))`, `htm = "POST"`, `htu = "https://oauth2.googleapis.com/token"`, no nonce, **never retried** (burns single-use code) (`google-ai-ultra.ts:189-204`) | Identical (`google-ai-plan.ts:301-311`); immediately refreshes once after sign-in (`335-346`) | Identical (`oauth/google-ai-ultra.ts:223-236`) |
| DPoP Refresh | Fresh 24-byte random `jti`, cached `DPoP-Nonce`; retries once on `use_dpop_nonce` and once on clock-skew `invalid_dpop_proof` using response `Date` header (`google-ai-ultra.ts:238-286`) | Identical 2-retry loop (`google-ai-plan.ts:351-383`) | Identical 2-retry loop (`oauth/google-ai-ultra.ts:254-287`) |
| Refresh Lead & Grant Lifetime | Access token ~1h; refresh lead 5 min (`auth/google-ai-ultra.kdl:24-26`); grant expires after **7 days** (`invalid_grant` / `unauthorized_client` = dead grant) (`google-ai-ultra.ts:15-16,60`) | Same (`google-ai-plan.ts:371-372`) | Refresh lead 5 min; 7-day grant expiry (`oauth/google-ai-ultra.ts:279-281,309-310`) |
| Revoke | `POST https://oauth2.googleapis.com/revoke` with `token=<refresh>`, **no DPoP** (`google-ai-ultra.ts:289-302`) | Same (`google-ai-plan.ts:385-394`) | Not implemented |
| API Call Auth | Plain `Authorization: Bearer <access>` (**no DPoP** on model calls) (`google-interactions.ts:824`) | Same (`google-ai-plan.ts:177-183`) | Same (`oauth/google-ai-ultra.ts:4-5,325-327`) |

### 2. Interactions API Protocol

All three use `POST https://generativelanguage.googleapis.com/v1beta/interactions:createPerUserQuota` (standard `/interactions` returns `403 ACCESS_TOKEN_SCOPE_INSUFFICIENT` for per-user quota tokens; `omp/google-interactions.ts:61-64`, `opencode/google-ai-plan.ts:180`, `pi/google-interactions.ts:111`).

- **Headers:**
  - `Authorization: Bearer <access_token>`
  - `Content-Type: application/json`
  - `Accept: text/event-stream`
  - `User-Agent: <harness>/<semver>` (Google attributes plan traffic by a plain `<name>/<semver>` UA: `omp/google-interactions.ts:822-823`, `opencode/google-ai-plan.ts:184-188`).
- **Timeouts:** Google requires clients to allow up to **60 minutes** for requests (`opencode/google-ai-plan.ts:140-141`).
- **Request Body (`store: false`, `stream: true`):**
  - `model`: model ID
  - `system_instruction`: joined system prompt string
  - `tools`: `[{ type: "function", name, description, parameters }]` (JSON Schema normalized for Google; `omp/google-interactions.ts:287-294`, `pi/google-interactions.ts:232-239`)
  - `generation_config`: `{ thinking_level?, thinking_summaries: "auto", max_output_tokens?, stop_sequences?, tool_choice? }` (`"auto" | "any" | "none" | { allowed_tools: { mode: "any", tools: [...] } }`)
  - `input`: flat ordered `Step[]`:
    - `{ type: "user_input", content: [{ type: "text", text } | { type: "image", mime_type, data }] }`
    - `{ type: "thought", signature, summary?: [{ type: "text", text }] }`
    - `{ type: "function_call", id, name, arguments, signature? }`
    - `{ type: "function_result", call_id, name, result: string | Content[], is_error }`
    - `{ type: "model_output", content: [{ type: "text", text }] }`
- **Thought Signatures:** Gemini requires a signed `thought` step (or `signature` on `function_call`) ahead of replayed tool calls in a turn; if missing (e.g. model switch or restart), send sentinel `"skip_thought_signature_validator"` (`omp/google-interactions.ts:257-268`, `pi/google-interactions.ts:246,282-286`, `opencode/google-interactions.ts:34`).
- **SSE Stream Events:**
  - `step.start` (`index`, `step`: `thought` | `model_output` | `function_call`)
  - `step.delta` (`index`, `delta`: `thought_summary` (`content.text`), `thought_signature` (`signature`), `text` (`text`), `arguments_delta` (`arguments` partial JSON))
  - `step.stop` (`index`)
  - `interaction.completed` (`interaction.status`: `"completed"` -> stop, `"requires_action"` -> tool_calls, `"incomplete"` -> length; `interaction.usage`: `total_input_tokens`, `total_cached_tokens`, `total_output_tokens`, `total_thought_tokens`, `total_tokens`)
  - `error` (`error.message`, `error.code`)
  - Terminal `[DONE]` marker (`pi/google-interactions.ts:458-459`)
- **Images & Caching:** Inline base64 images supported in both `user_input` and `function_result` (up to 100 MB request / 3,600 images; `pi/catalog/providers/google-ai-ultra.ts:60-64`). Prompt caching is implicit and reported via `usage.total_cached_tokens` (`omp/google-interactions.ts:638-642`, `pi/google-interactions.ts:423-429`).

### 3. Models & Thinking Levels

`models.list` and `models.get` return `403` on the per-user quota scope, so all three ship a fixed catalog (`omp/providers/google-ai-ultra.kdl:18-73`, `pi/catalog/providers/google-ai-ultra.ts:4-58`, `opencode/google-ai-plan.ts:36-44`):

| Model ID | Display Name | Context / Max Out | Accepted `thinking_level` | Default | Cost |
|---|---|---|---|---|---|
| `gemini-4-hydrogen` | Gemini 4 Hydrogen | 1,048,576 / 65,536 | `low`, `medium`, `high`, `xhigh` | `high` | $0 (plan) |
| `gemini-4-neon` | Gemini 4 Neon | 1,048,576 / 65,536 | `low`, `medium`, `high`, `xhigh` | `high` | $0 (plan) |
| `gemini-4-carbon` | Gemini 4 Carbon | 1,048,576 / 65,536 | `low`, `medium`, `high` | `medium` | $0 (plan) |
| `gemini-3.5-flash-lite` | Gemini 3.5 Flash-Lite | 1,048,576 / 65,536 | `minimal`, `low`, `medium`, `high` | `low` | $0 (plan) |

*(Notes: `opencode` also includes `gemini-flash-lite-latest`. Thinking cannot be turned off on these models; unsupported levels return `400 invalid_request`. Image generation models are not served on per-user quota.)*

### 4. Quota, Usage Endpoint, Errors & Separation from Antigravity

- **Shared Monthly Allowance:** All models on `google-ai-ultra` draw from **one account-wide monthly third-party allowance**, completely separate from Antigravity's weekly limits (`omp/usage/google-ai-ultra.ts:12-14,127-130`, `omp/google-interactions.ts:488`).
- **Usage Polling (`omp` only):** `GET https://generativelanguage.googleapis.com/v1alpha/models/{model}:getUsagePerUserQuota` with `Authorization: Bearer <token>` returns `{"quotaItems": [{"type": "TOKENS", "resetTime": "...", "remainingPercentage": 99.9}]}` (proto3 JSON omits `remainingPercentage` when `0`; `omp/usage/google-ai-ultra.ts:4-10,47-51,83`).
- **Error Body Shapes:** Plain JSON object, 1-element JSON array of `google.rpc.Status` (401/gateway 403), or SSE `event: error` frame (`omp/google-interactions.ts:364-380`, `pi/google-interactions-errors.ts:9-10`).
- **429 Three-Way Classifier** (all three follow Google's partner error matrix: `omp/google-interactions.ts:427-445`, `opencode/google-ai-plan.ts:438-456`, `pi/google-interactions-errors.ts:78-102`):
  1. **`unavailable` (not-on-plan):** `quotaValue == 0`, sanitized `limit: 0`, or `"upgrade your tier"` without retry time -> fail fast, do **not** cool the account.
  2. **`allowance` (monthly pool spent):** allowance message, sanitized per-month/day limit, `quotaId` matching `/Month|Per30Days|Week|PerDay/`, or `RetryInfo.retryDelay` / `Retry-After` `>= 300s` -> **cool whole account** until reset (ignore short `< 300s` default `Retry-After`).
  3. **`burst` (per-minute):** everything else -> short cooldown/retry (15s default if no `Retry-After`, `opencode/google-ai-plan.ts:217-218`).
- **403 / 401 / 503 / 504:**
  - `403` permission propagation (`"propagation of the new permission may take a few minutes"`): retry in-place `[2s, 4s, 8s, 15s, 30s]` (`omp/google-interactions.ts:317-323,863-878`).
  - `403` `ACCESS_TOKEN_SCOPE_INSUFFICIENT`: mark re-consent needed.
  - `403` `SERVICE_DISABLED` / `"OAuth client is not authorized"`: client kill switch (do not refresh or rotate).
  - Other `403`/`402`: account lacks active Google AI Ultra plan.
  - `401`: refresh access token once and replay (`opencode/google-ai-plan.ts:235-254`).
  - `503`/`504`: at most 2 retries (`2s`, `4s`) because admitted requests are charged even when they fail (`omp/google-interactions.ts:324-326`, `opencode/google-ai-plan.ts:223-233`).
- **Unpaid Services Terms Notice:** All three show the Google Unpaid Services Terms notice (`https://ai.google.dev/gemini-api/terms#unpaid-services`) before/at sign-in (`omp/auth/google-ai-ultra.kdl:18`, `opencode/google-ai-plan.ts:286-287`, `pi/oauth/google-ai-ultra.ts:186-191`).

---

## How Hypomnema Currently Pins/Runs `pi` & `omp` (and Whether Bumps Are Needed)

Verified directly in Hypomnema's codebase:

- **`pi` (Coordinator & Bots):**
  - Pinned in `deploy/coordinator/package.json` (`@earendil-works/pi-coding-agent` `1.8.0`) and updated via `internal/controlplane/agentclis/lookup.go:445-481` + `internal/controlplane/coordinatorsync/pi.go`.
  - Runs in RPC mode (`internal/controlplane/coordinator/proc.go`), configured via `hypomnema pi-models` (`internal/controlplane/clientcli/pimodels.go:87-157`).
  - **Wire to gateway:** `pi` speaks `openai-completions` (`/v1/chat/completions`) to Hypomnema's `modelgateway` for every provider except `claude_subscription` (`anthropic-messages`) and `codex_subscription` (`openai-responses`) (`clientcli/pimodels.go:25-28,138-147`), authenticating per-request via `!hypomnema model-key`.
- **`omp` (Workers):**
  - Pinned in `internal/shared/agenttool/runtimes.go:34-60` (`omp` `18.18.6`) and updated via `internal/controlplane/agentclis/lookup.go:286-294`.
  - Launched over ACP (`internal/node/acp/agents.go:97-122`), configured via `agentconfig.OmpModels` (`internal/shared/agentconfig/omp.go:11-35`).
  - **Wire to gateway:** `omp` speaks `openai-completions` (`/v1/chat/completions`) to `modelgateway` for every provider except `claude_subscription` and `codex_subscription` (`agentconfig/omp.go:11-19`).
- **`opencode` (Workers):**
  - Speaks `@opencode/ai/providers/openai-compatible` (`/v1/chat/completions`) to `modelgateway` (`internal/shared/agentconfig/opencode.go:21-25`).

**Conclusion:** **Neither `pi` nor `omp` needs a binary version bump to use `google-ai-ultra`.** Because Hypomnema's invariant is that subscription credentials never leave the control plane (`docs/internals/model-gateway.md:9-11`), both `pi` and `omp` will reach `google-ai-ultra` through `modelgateway`'s `/v1/chat/completions` endpoint (and `/v1/messages` + `/v1/responses` automatically via `chatFromMessages` in `modelgateway/messages.go:264` and `responses_translated.go`). Any future `pi`/`omp` bump stays completely independent via `agentclis`.

---

## Recommended Hypomnema Design

Every piece follows the references above and Hypomnema's existing patterns; **`antigravity_subscription` and `agy` are 100% untouched**.

1. **Vault (`internal/controlplane/vault/vault.go:75-83,855-856`)**
   - Add `KeyDPoPKey = "dpop_key"` (JSON P-256 private JWK `{kty, crv, x, y, d}`) and `KeyDPoPNonce = "dpop_nonce"` to `KindOAuthTokenSet`'s `allowed` keys.
   - *From:* `omp` (`dpop.ts:32-34`), `opencode` (`dpop.ts:11-17`), `pi` (`oauth/google-ai-ultra.ts:38-51`).

2. **Subscription Vendor (`internal/controlplane/subscription/google_ai_ultra.go`)**
   - Runtime name: `google_ai_ultra` (distinct from `antigravity`).
   - OAuth client credentials from control-plane env (`HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID`, `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET`, optional `HYPOMNEMA_GOOGLE_AI_ULTRA_USER_AGENT` defaulting to `hypomnema/<version>`), ~~never hardcoded in source~~ **(superseded, owner, 2026-12-18, issue #2856: ships opencode's built-in Desktop OAuth client as the default, base64-encoded like `omp`, with `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID` / `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET` overriding it when set)**. *From:* `pi` (`oauth/google-ai-ultra.ts:15-22`) & Hypomnema `AntigravityOptions` (`subscription/antigravity.go:71-74`).
   - Login: `Attempt{Paste: true}` with loopback `http://127.0.0.1:<ephemeral-or-fixed-port>/oauth2callback`, PKCE S256, OIDC `nonce` + ID token validation (`iss`, `aud`, `exp`, `nonce`, `sub`, `email`), Unpaid Services Terms notice shown in login instructions/UI. *From:* `pi` ("Option B" remote paste, `oauth/google-ai-ultra.ts:193-209`) & Hypomnema `Attempt.Paste` (`subscription/subscription.go:132-146`).
   - DPoP helper (`internal/controlplane/subscription/dpop.go`): Go `crypto/ecdsa` P-256 (`elliptic.P256()`), raw 64-byte big-endian `r||s` (`r.FillBytes(sig[:32]); s.FillBytes(sig[32:])`, **not** ASN.1 DER!), compact `dpop+jwt` with `jwk: {kty, crv, x, y}`. Code exchange uses `jti = base64url(SHA-256(code))` (no retry). Refresh uses random 24B `jti`, cached `dpop_nonce`, and 2-step retry (`use_dpop_nonce` + `Date`-header clock skew). *From:* `omp`, `opencode`, `pi`.
   - `RefreshLead() = 5 * time.Minute` (*From:* `omp`, `pi`), `RefreshSpacing() = 12 * time.Second` (*From:* `subscription/antigravity.go:133`), `Revoke` via `oauth2.googleapis.com/revoke` without DPoP (*From:* `omp`, `opencode`).
   - Usage/limits reader: `GET /v1alpha/models/{model}:getUsagePerUserQuota` (*From:* `omp/usage/google-ai-ultra.ts:83`).

3. **Model Gateway Adapter & Protocol Translator (`internal/controlplane/modelgateway/googleinteractions/` + `google_ai_ultra_adapter.go`)**
   - Provider kind: `google_ai_ultra_subscription`, registered in `chatAdapters`, `servingKinds`, `key_routing.go`, `attributes.go`.
   - Fixed 4-model catalog (`gemini-4-hydrogen`, `gemini-4-neon`, `gemini-4-carbon`, `gemini-3.5-flash-lite`) with `1048576` context, `65536` max output, `input: [text, image]`, `reasoning: true`, per-model `efforts` (`low..xhigh` / `low..high` / `minimal..high`), and `$0` plan cost. *From:* `omp`, `pi`.
   - Translator (`modelgateway/googleinteractions`): converts OpenAI chat request -> `InteractionsRequest` (`store: false`, `stream: true`) and SSE `step.*` / `interaction.completed` -> OpenAI chat SSE chunks (or non-streaming JSON).
   - Thought signatures: reuse the in-memory signature cache pattern from `modelgateway/antigravity_signatures.go` (keyed by tool call ID, 1h TTL, 2000 entries), falling back to `"skip_thought_signature_validator"` when absent. *From:* `omp`, `pi`, `opencode`, and Hypomnema `antigravity_signatures.go`.
   - Error & cooldown handling: 3-way 429 classifier (`unavailable` -> fail without account cooldown; `allowance` -> account-wide cooldown until reset `>= 300s`; `burst` -> short cooldown), 403 permission-propagation retry, 403 scope/kill-switch/ineligible classification, 401 refresh+replay once, 503/504 max 2 retries (`2s`, `4s`), 60-minute request timeout. *From:* `omp`, `opencode`, `pi`.
   - `/v1/messages` and `/v1/responses` work automatically via `modelgateway`'s existing chat translation (`messages.go:264`, `responses_translated.go`).

---

## Recommended Split into Small PRs

1. **PR 1 — Vault DPoP keys + `subscription` `google_ai_ultra` vendor & DPoP client**
   - Add `KeyDPoPKey` / `KeyDPoPNonce` to `vault.KindOAuthTokenSet`.
   - Implement `internal/controlplane/subscription/dpop.go` and `google_ai_ultra.go` (PKCE + DPoP exchange/refresh/revoke + ID token validation + `:getUsagePerUserQuota` + unit tests with fake Google OAuth/DPoP server).
2. **PR 2 — Interactions API translator package (`internal/controlplane/modelgateway/googleinteractions`)**
   - Pure request/response/SSE translator + 3-way error classifier + thought-signature replay + unit tests against recorded Interactions payloads.
3. **PR 3 — `google_ai_ultra_subscription` gateway adapter, catalog & control-plane wiring**
   - `google_ai_ultra_adapter.go`, fixed 4-model catalog + effort mapping in `attributes.go` / `effort.go`, account-wide allowance cooldown, `chatAdapters` / `key_routing.go` / `controlplane` env wiring (`HYPOMNEMA_GOOGLE_AI_ULTRA_*`).
   - Leaves `antigravity_subscription` and `agy` completely untouched.
4. **PR 4 — OpenAPI / Web UI & CLI login notice**
   - Expose `google_ai_ultra` in provider/account UI & OpenAPI with the required Google Unpaid Services Terms notice and monthly allowance usage bar.

### Open Question for Owner Before PR 1

- **OAuth Client Registration:** Google requires each app to use its own allowlisted `Desktop app` OAuth client (`pi` ships none; `omp` and `opencode` note forks must register their own). Does the owner already have an approved Google Desktop OAuth `client_id` + `client_secret` for Hypomnema (to set via `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_ID` / `HYPOMNEMA_GOOGLE_AI_ULTRA_CLIENT_SECRET`), or should we plan to configure it via env at deploy time?
