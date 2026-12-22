# What the references changed since we last read them (issue #2894)

Date: 2026-12-22. Question: after the 14 references' last-read commits, what changed that solves a problem we have,
and what do we do today?

## What was read

Clones were fetched blob-less into the worker's scratch (`$TMPDIR`, deleted after this note); full history to
2026-12-22. No tracked file was changed. Last-read commit → commit read:

| Reference | Rev (last read → read) | What it did since | Where |
|---|---|---|---|
| omnigent | `2641a4ad8` → `471a35b48791` | Bounded deleted-task purge pages; reviewer relay only for a new head or explicit ask; 250k role compaction default (closed question #2552) | `omnigent/stores/scheduled_task_store/sqlalchemy_store.py:1298,2054`; `omnigent/factory/notifications.py:2808-2827`; #16871, #18439 |
| codex | `c32c14c4a` → `566863770c3e` | SQLite incremental auto-vacuum default on Windows; compaction keeps pending input/steers, excludes reasoning from the retained suffix | `codex-rs/.cargo/config.toml:7-10`; #67795, #68315, #68319, #66531, #68618 |
| coder | `d198b7b72` → `59416e2675ae` | PostgreSQL product work and UI | — |
| CLIProxyAPI | `c5e4a6d61` → `49290bdec9e0` | Claude 5.6 shaping: adaptive-only `block_binding`, progress/per-turn betas, forced `tool_choice` downgrade on 5.5/5.6 | `internal/runtime/executor/claude_executor_request.go:386-399,479-485,527-533`; `internal/runtime/executor/helps/claude_tool_choice.go:11-43`; `0a50e349` |
| omnara | `390ca92a3` → `b125b530be0c` | Postgres query work on long agent histories; product/web | `1e50a26a` |
| orca | `686ad62de` → `b1245c525c59` | UI, mobile, ACP and orchestration polish | — |
| openclaw | `43b561c8e` → `72c9deb02e6d` | Slow SQLite transaction operation labels and statement timing; WAL filesystem policy; retention sweeps; SQLite compaction docs | `src/infra/client-credential-store.ts:199-219,325-327`; #229553, #229362, #230022, #209969 |
| hermes-agent | `3de79b08f` → `e0ddf47d2d1e` | Chunked SQLite prunes; read before taking the writer; blank stop/metered empty reply; Claude 5.6 mandatory thinking | `persistence/sqlite/housekeeping/maintenance.py:62,385-390`; `persistence/sqlite/conversation/_store/detached_results.py:52-67,100-108`; `agent/turn_response_check.py:90-124,206-215`; `agent/anthropic_adapter.py:104-118,200-205` |
| opencode | `ed4b46763` → `394524c50432` | ACP quota exhaustion gets error `-32003` with reset/usage data; removed idle compaction | `packages/cli/src/acp/error.ts:121-130`; `packages/core/src/plugin/provider/claude-agent/language-model/claude-agent-error.ts:49-58`; #73743, #72241, #74413 |
| oh-my-pi | `925afcc83` → `acf6d9ef279a` | Claude 5.6 cannot turn thinking off; `schema_enforcement_failed` own error/retry; forced tool choice unsupported; shared GPT-5.6+ prompt cache head | `packages/catalog/src/compat/rules/classes/anthropic.kdl:246,252,261,267,271`; `packages/ai/src/error/flags.ts:257-260`; `packages/ai/src/providers/anthropic.ts:2706-2707` |
| pi (pi-mono) | `b097416cc` → `fae3cd3f980d` | Claude 5.6 strict-tool 400 → send non-strict and retry; `schema_enforcement_failed` retryable; model section patched in system prompt | `packages/ai/src/api/strict-tool-rejections.ts:22-38`; `packages/ai/src/utils/retry.ts:125`; #12969 |
| 9router | `44e0aa4ff` → `e6214d74f583` | Persisted signed-thinking replay in SQLite, scoped by provider/model/connection/session | `src/lib/db/schema.js:119-127`; `src/lib/db/repos/thinkingRepo.js:47-105`; `open-sse/services/claudeThinkingStore.js:19-24,96-105`; `2156c989`, `128e7a34` |
| t3code | `68d4f9860` → `17fe0204405c` | Batched WAL checkpoint worker off the event loop; purge scans backed by fork-chain indexes | `packages/shared/src/nodeSqliteClient.ts:38,456-490`; #56063, #58958, #58492, #60161 |
| 9router-go | `03d58c54e` → `9d407bda5589` | Claude 5.5/5.6 forced `tool_choice` unsupported in caps; header-quota cache pruning; SQLite read-modify-write fixes | `internal/providers/caps_tables.go:32,59-70`; `internal/headerquota/headerquota.go:281-322`; `bf89c7e3`, `1da63046` |

## Candidates

### 1. ACP quota exhaustion: own error code and reset time

- **What changed:** opencode classifies an ACP `ACPServiceFailureError` with `service=session`,
  `errorName=provider.quota` as JSON-RPC error `-32003` instead of an internal error, keeping `status` and
  `retryAfterMs` in `data` (`opencode/packages/cli/src/acp/error.ts:121-130` @ `a5dcc7b583`, PR #73743). Its
  Claude Agent provider also keeps the rejected usage window (`resetsAt`) as JSON on `AIError.QuotaExceeded`
  (`opencode/packages/core/src/plugin/provider/claude-agent/language-model/claude-agent-error.ts:49-58`,
  `convert-claude-stream.ts:33-37` @ `4fecc60d52`, PR #72241).
- **Ours today:** every ACP request error is flattened to message + raw data text
  (`internal/node/acp/runner.go:564-568`), and classification is substring search
  (`internal/node/acp/runner.go:1961-1980`: only text containing "usage limit/429/rate limit/quota" becomes
  `rate_limited`). A structured `-32003` with `retryAfterMs` is not read, so an opencode quota stop either
  lands as `worker_error` or gets the default cooldown (`internal/controlplane/orchestration/dispatch.go:1452-1463`)
  instead of the reset time; only agy sets `ResetsAt`/`CoolingCode` (`internal/node/acp/runner.go:1987-2058`).
- **Recommendation:** **learn**. Parse the ACP error code/data (and the usage window if present) to classify
  quota exhaustion and park the account until its reset, so the Task moves on. Not covered by #2895 (auth)
  or #2868 (combos).
- **From:** opencode `#73743`, `#72241`.

### 2. Retention purge in bounded batches

- **What changed:** Hermes chunks bulk session prunes into lineage-grouped batches, each in its own short write
  transaction, so concurrent writers interleave between batches
  (`hermes-agent/persistence/sqlite/housekeeping/maintenance.py:62,385-390` @ `e0ddf47d2d1e`, commit `6ec48db36b`).
  omnigent bounds deleted-task history purge pages to 20 runs
  (`omnigent/stores/scheduled_task_store/sqlalchemy_store.py:1298,2054` @ `471a35b48791`, #16871).
- **Ours today:** the daily gateway purge deletes every `gateway_usage` row older than 31 days, leftover revoked
  keys, and all old `subscription_limit_readings` inside one `s.write` transaction
  (`internal/controlplane/modelgateway/purge.go:15-19,27-49`). The control-plane DB allows one writer connection
  (`internal/shared/sqlite/sqlite.go:229-232`), so the whole delete holds every other writer
  (`internal/controlplane/modelgateway/gateway.go:287-305`). On the 2.8 GB DB of #2892 this is a long writer
  hold; the bursts in #2892 happen while pins/limit-history writes time out.
- **Recommendation:** **learn**, and put the retention design in #2892 first (that issue asks for a retention
  proposal before code). Batch by rows (id/created_at page) and commit each batch, with the same index the
  delete uses today (`gateway_usage_created`).
- **From:** Hermes `6ec48db36b`; omnigent #16871.

### 3. Name the slow SQLite transaction and its statement

- **What changed:** openclaw labels each credential transaction with a fixed operation name for slow-transaction
  diagnostics (`openclaw/src/infra/client-credential-store.ts:192-219,325-327` @ `72c9deb02e6d`, PR #229553),
  and attributes statement time inside slow appends (`a34ffd16b8c`, #229362).
- **Ours today:** `writeTx` opens a transaction, calls an anonymous callback, commits, and returns only an error
  (`internal/controlplane/modelgateway/gateway.go:291-305`); there is no operation label or slow-transaction
  log in the SQLite wrapper (`internal/shared/sqlite/sqlite.go` has no timing/logging). #2892 reports bursts of
  timeouts with the cause still unknown.
- **Recommendation:** **learn**: one fixed operation label plus duration on `writeTx` / `recordUsage` / pin and
  limit-history writes, logged only when above a threshold. Cheap, and answers which transaction holds the
  writer.
- **From:** openclaw #229553, #229362.

### 4. Do long reads outside the single writer transaction

- **What changed:** Hermes reads a detached-result dedupe lineage on a pooled reader first, records the
  `messages.id` horizon, then inside the writer transaction re-checks only rows above the horizon
  (`hermes-agent/persistence/sqlite/conversation/_store/detached_results.py:52-67,100-108` @ `e0ddf47d2d1e`,
  #157132), waiting for a pooled reader rather than degrading to the writer
  (`persistence/sqlite/_holder.py:763-776,823-826`, commit `c566a23edc`). The commit exists because a slow read
  inside the writer transaction blocked every other writer until timeout.
- **Ours today:** one writer connection serializes all writes (`internal/shared/sqlite/sqlite.go:229-232`), and
  any read inside a `write` callback holds it (`internal/controlplane/modelgateway/gateway.go:287-305`).
  There is no pre-read/horizon pattern. We have not identified a long read inside a write transaction; if the
  #2892 investigation finds one, this is the pattern to apply.
- **Recommendation:** **later**, if #2892 points at a read held inside a write transaction.
- **From:** Hermes #157132.

### 5. Claude 5.6: forced tool choice, mandatory thinking, strict tools

- **What changed:** Anthropic's 5.6 models accept `block_binding` only with adaptive thinking and cannot turn
  thinking off: `disabled` and `between_tools` are 400s, and an omitted `thinking` is adaptive. They also reject
  forced tool selection (`tool_choice` type `tool`/`any`).
  - CLIProxyAPI downgrades forced tool choice to `auto` on 5.5/5.6
    (`CLIProxyAPI/internal/runtime/executor/helps/claude_tool_choice.go:11-43` @ `49290bdec9e0`, commit `0a50e349`)
    and checks adaptive-only `block_binding` (`claude_executor_request.go:386-399`).
  - 9router-go marks `ForcedToolChoice: false` for 5.6 (and 5.5) caps
    (`9router-go/internal/providers/caps_tables.go:32,59-70` @ `9d407bda5589`, `bf89c7e3`).
  - Hermes omits `thinking` entirely on mandatory-thinking Claude 5.6 when the client asks for off
    (`hermes-agent/agent/anthropic_adapter.py:104-118,200-205` @ `e0ddf47d2d1e`, `f586bcb245`).
  - omp marks 5.6 `thinking-requires-effort` and `supports-forced-tool-choice #false`, resolves an explicit off
    to the lowest effort (`oh-my-pi/packages/catalog/src/compat/rules/classes/anthropic.kdl:246,252,261,267,271`;
    `packages/coding-agent/src/thinking/levels.ts:146-166` @ `acf6d9ef279a`, `1810e9cf95`/`2d96579ee9`), and
    maps `schema_enforcement_failed` to its bounded retry (`packages/ai/src/error/flags.ts:257-260`).
  - pi makes `schema_enforcement_failed` retryable and, on a 5.6 strict-tool 400 for non-JSON-Schema keywords
    (`nullable`, `x-order`), sends strict tools non-strict and retries
    (`pi/packages/ai/src/api/strict-tool-rejections.ts:22-38`, `packages/ai/src/utils/retry.ts:125` @
    `fae3cd3f980d`, `0f4cef67b`).
- **Ours today:** 5.6 is absent from the progress-display/per-turn-effort model checks
  (`internal/controlplane/modelgateway/claude/beta.go:612-620`) and from `SupportsJSONSchema`
  (`internal/controlplane/modelgateway/claude/request.go:245`); `applyThinking` returns with no thinking or
  effort for `off`/`none` (`internal/controlplane/modelgateway/claude/thinking.go:90-98`), so a 5.6 request that
  asks off gets omitted thinking (adaptive default) instead of the lowest effort, and a caller-sent
  `thinking: disabled/between_tools` is forwarded as-is (`claude/request.go:137-138`, `claude/wire.go:352-358`).
  Forced tool choice is forwarded unchanged from chat (`claude/frommessages.go:157-163`, `:489-496`).
- **Recommendation:** **learn** the parts not already listed in #2890: downgrade forced tool choice on 5.5/5.6,
  map off to the lowest effort for mandatory-thinking 5.6 (never send `disabled`/`between_tools`), and the
  strict-tool 400 fallback. #2890 already holds the 5.6 beta capability tables and the JSON-schema /
  `schema_enforcement_failed` row, so do not re-file those.
- **From:** CLIProxyAPI `0a50e349`; 9router-go `bf89c7e3`; Hermes `f586bcb245`; omp `1810e9cf95`/`2d96579ee9`;
  pi `0f4cef67b`.

### 6. Return purged space on disk with incremental auto-vacuum

- **What changed:** Codex defaults new SQLite databases to incremental auto-vacuum (`SQLITE_DEFAULT_AUTOVACUUM=2`)
  on Windows builds (`codex-rs/.cargo/config.toml:7-10` @ `566863770c3e`, #67795). OpenClaw's SQLite maintenance
  page records that databases left on `auto_vacuum=NONE` never shrink through routine cleanup; converting needs
  a full compaction, which startup/doctor does not do (`openclaw/docs/cli/doctor/sqlite-maintenance.md:15-24` @
  `72c9deb02e6d`, #209969 / `8af721c67a1`).
- **Ours today:** the pragmas set cache, mmap, journal limit, synchronous and busy timeout but no `auto_vacuum`
  (`internal/shared/sqlite/sqlite.go:53-61`); no `VACUUM` appears in `internal/` (grep). #2892 measured the DB
  at 2.8 GB with disk 95% full and almost no free pages, so deleted usage keeps occupying disk.
- **Recommendation:** **later**: enabling incremental auto-vacuum on new DBs and converting the existing one
  requires an offline/quiet `VACUUM` with free disk (95% full today). Decide with #2892.
- **From:** codex #67795; openclaw #209969.

### 7. A blank model stop is not a prose finish; keep metered empties booked

- **What changed:** Hermes treats a Chat `stop` with no tool call, no reasoning and no visible text as
  `blank_stop`, sends it to the empty-response retry, and books its usage ledger-only rather than accepting it as
  the context anchor (`hermes-agent/agent/turn_response_check.py:90-124,206-215` @ `e0ddf47d2d1e`, `994ac8caa0`).
  A metered reply with `choices=[]` is booked on the original route before retry/fallback.
- **Ours today:** a blank `end_turn` from an ACP worker reaches the finish nudge because `outcomeOf` returns
  `prose=true` for empty text (`internal/node/acp/runner.go:1955-1980`), and the nudge sent is the normal
  "Your last turn ended without calling the `finish` tool" message
  (`internal/node/acp/runner.go:1306-1331`, `internal/node/runner/finish_nudge.go:6-10`) — a wrong premise when
  the model said nothing. #2626 (closed) introduced that one nudge; this is a refinement, not a duplicate.
- **Recommendation:** **learn**: classify blank stops separately, retry once as an empty/malformed answer rather
  than the finish nudge wording, and confirm an empty metered reply still counts toward usage before any retry.
- **From:** Hermes `994ac8caa0`.

### 8. Persisted, scoped signed-thinking replay store

- **What changed:** 9router persists Claude/Codex replay data (signed thinking blocks and tool-use ids) in
  SQLite, bounded by TTL/size (`9router/src/lib/db/schema.js:119-127`,
  `src/lib/db/repos/thinkingRepo.js:47-105` @ `e6214d74f583`, `2156c989`). Replay is bound to
  provider + model + connection + session (`open-sse/services/claudeThinkingStore.js:19-24,96-105`) and the
  replay scope/recovery is configurable per provider/endpoint (`128e7a34`).
- **Ours today:** `applyBlockBinding` only forwards the caller's `block_binding` unchanged
  (`internal/controlplane/modelgateway/claude/reasoning.go:171-189`); there is no server-side Claude thinking
  store. Antigravity thought signatures already have an in-memory store
  (`internal/controlplane/modelgateway/antigravity_signatures.go:8-18`).
- **Recommendation:** **later**: overlaps open #2890 (5.6 `block_binding`) and closed #2528 (signed thinking over
  the chat route); only take this if forward-only binding proves insufficient across turns/connections.
- **From:** 9router `2156c989`, `128e7a34`.

### 9. Reviewer is woken only for a new head or an explicit ask

- **What changed:** omnigent's Factory relays a worker's comment in review to the Reviewer only when it cites a
  head other than the approved one, asks for a review, or mentions the Reviewer; the approved label (not gate
  labels) marks the reviewed head (`omnigent/omnigent/factory/notifications.py:387-390,2808-2827` @
  `471a35b48791`, #18439).
- **Ours today:** Hypomnema has no automatic ticket-comment relay to a reviewer role: review is a Task with a
  reviewer profile plus GitHub review statuses (`internal/controlplane/orchestration/autofinish_review.go:12-28`,
  `followups.go:156-161`). There is no counterpart code site to change.
- **Recommendation:** **skip** for now; revisit only if a reviewer-role relay is added.
- **From:** omnigent #18439.

### 10. Keep the cached prompt head stable for newer models

- **What changed:** pi adds a `<model>` section to the system prompt and updates it by a section patch on a
  model switch, so the cached prompt head does not change
  (`pi/packages/coding-agent/src/core/system-prompt.ts:234-248` @ `fae3cd3f980d`, #12969). omp marks the tools
  and static system prompt as one cache head for GPT-5.6+ Responses requests and shares it across sessions,
  subagents and forks (`oh-my-pi/packages/ai/src/providers/openai-responses.ts:1711,1796-1797` @
  `acf6d9ef279a`, `e68c89a358`).
- **Ours today:** a worker's prompt is built per Dispatch (`internal/node/runner/prompt.go:257-259` names the
  gateway models, no model identity section); an ACP
  `session/set_model` switches the model without rebuilding the prompt (`internal/node/acp/runner.go:553-568`). The gateway only places caller-supplied Claude
  `cache_control` breakpoints (`internal/controlplane/modelgateway/claude/cache.go:58-66`) and had no `prompt_cache_key`
  handling in Go (grep). The prompt surface was audited in
  closed #2498.
- **Recommendation:** **later**; the changes live in the pi/omp CLIs we spawn, and our worker prompt does not
  change with the model.
- **From:** pi #12969; omp `e68c89a358`.

## Nothing worth taking

- **coder:** PostgreSQL product/UI changes (e.g. #33731 purge tests, #33863 rate-limit reports); no change in
  the areas read.
- **omnara:** Postgres query/index work and product changes (`1e50a26a` #1034, `7a667f2f` #1028); no transferable
  change for our SQLite scope.
- **orca:** mostly UI/mobile and provider/protocol polish (`b1245c525c5`); no change worth a candidate.
- **t3code:** batched WAL checkpoint worker (#56063/#58958) and fork-chain-backed purge scans (#58492/#60161);
  our WAL was 12 MB and the purge uses the `gateway_usage_created` index, so neither problem is shown.
- **opencode (idle compaction):** `8193043734` (#74413) removes idle compaction; our coordinator's idle
  compaction is issue #1928 and recent closed work (#2550). No change proposed.
- **Compaction generally:** lower compaction triggers were measured and closed by #2552 ("nothing to be built");
  codex's compaction fixes (#68315, #68319, #66531, #68618) are inside the Codex CLI we spawn, not gateway or
  orchestration code.

## Issues checked before proposing

#2890 (open: 5.6 gateway items), #2895 (open: auth-error fallback), #2868 (open: combos free→paid), #2892 (open:
SQLite deadlines/retention), #2830 (open: draft PRs), #2626 (closed: finish nudge), #2552 (closed: lower
compaction trigger), #2550 (closed: idle compaction), #2528 (closed: signed thinking over chat route), #2539
(closed: cost audit), #2498 (closed: prompt/harness audit), #1919 (closed: SQLite statement cache/PRAGMAs).
