# pi's history edits and the Bot models' reasoning (#945, audit finding H3-1)

Measured 2026-12-09 for issue #945. The question: do pi's tool-result pruning (`pi-tool-pruning.mts`) and its compaction
(summary plus the last 20,000 tokens kept) break the Bot models' reasoning or make it drop? The models are Claude Opus
5.5 and Fable 5.2 (thinking blocks bound to the conversation), DeepSeek v4.1 Flash (`reasoning_content` passed back
with tools) and GLM-5.3 (preserved thinking). The method is the claude-api skill's preserved-thinking guide
(anthropics/skills `skills/claude-api/shared/preserved-thinking-migration.md` and `causes.md` at c82f95b), plus the
DeepSeek and Z.ai docs. Nothing in the product was changed. The fix at the end is proposed, not applied.

Every number is marked **M** (measured, with its command in "How each number was taken") or **E** (estimated or
inferred).

## Headline

- **Bot chats on Claude never send earlier thinking back, so pruning and compaction have nothing left to drop
  there (M).** 994 of zm's 996 Bot chats run pi on the `hypomnema-fallback` provider. Every Bot has fallbacks, and only
  2 chats have a model of their own (`coordinator/model.go:46-48`). That provider speaks chat completions to the
  gateway (`clientcli/pimodels.go:138-147`). pi sends Claude's earlier reasoning back as `reasoning_content`. The
  gateway's chat-to-Messages translation reads no such field (`modelgateway/claude/request.go:347-409`), and its chat
  stream sends no signature back (`claude/stream.go:232`). Measured on that path: an assistant turn with 24,000 chars
  of `reasoning_content` costs 88 prompt tokens, the same as without it. So every Bot request on Opus 5.5 reaches the
  API with no thinking at all. That includes the next request inside one tool loop, whose turn the guide says
  "should keep its thinking" (`causes.md`, keep list). It is valid, so nothing fails, and nothing is dropped. The
  reasoning is lost on every turn, not only at a prune or a compaction. In the coordinator's own chat, pi stores 1,163
  thinking blocks and none reaches the API.
- **Where Claude thinking is sent back, every one of the three edits drops it silently (M).** That is the Messages
  path: the 2 chats with their own model, workers, and any Bot moved off fallbacks. A prune, a compaction and a Bot
  prompt changed across a pi restart each dropped every later thinking block (`thinking_dropped`,
  `prefix_binding_mismatch`), with HTTP 200, on Opus 5.5 and on Fable 5.2. With `block_binding` set to `error`, each
  is a 400.
- **DeepSeek and GLM lose nothing to these edits (M).** Their reasoning is text without a binding, and the edits leave
  it as it was.

## Per-model table

Bot traffic is the 30 days to 2026-12-09 16:20 UTC on zm, from keys with a `bot_id`. "Controlled" counts thinking
blocks dropped out of those replayed. "Unset" is the request as pi sends it today, with no `block_binding`.

| Model | Bot requests, 30 d | Prunes, compactions seen | Failed after | Thinking dropped after | Controlled result (dropped / replayed; status) | Proposed fix |
|---|---|---|---|---|---|---|
| `claude-subscription/claude-opus-5-5` | 32,141 in 874 chat keys (M), all but 2 chats on the chat path | Coordinator chat (n = 1, read by the coordinator with the count script): 36 compactions, 0 prunes, 53 prompt changes in 30 days (M). All Bot chats: 27 idle compactions in `serve.log` since 2026-12-04 (M); 87 prompt drops of more than 40% from over 30k tokens (E, heuristic). Pruning was installed on zm on 2026-12-08 (`pi-tool-pruning.mts` mtime) | 0 failed after an idle compaction (M). 0 of 19 failures mention thinking, signature or reasoning (M) | Not applicable on the chat path: 0 thinking blocks reach the API, so none can drop (M). The coordinator chat has 0 `diagnostics` in 11,745 assistant messages; 31 of its 53 prompt changes had up to 1,163 thinking blocks before them in pi's history (M) | Self-test WIRED in both modes (M). pi run, prune: 2/2, 200. pi run, compaction: 7/7, 200. pi restart with a memory line added: 2/2, 200; with the same prompt, 0 (M). Replays: honest 0/8; pruned 8/8 unset and with `drop_block`, 400 with `error`; compacted 4/4 unset, 400 with `error`; strip fix 0/8 and 0/4 (M). Chat path: `reasoning_content` costs 0 prompt tokens (M) | First, carry thinking on the Bots' path (fix 0). Then: replace pruning with server-side clearing, strip thinking from kept turns at a compaction, freeze the prompt across restarts, and set `drop_block` explicitly |
| `claude-subscription/claude-fable-5-2` | 0 (M). No Bot exposure today: the 1,909 Fable requests are workers' | none | none | none | Self-test WIRED in both modes (M). Replays: honest 0/2; pruned 2/2 **200 unset**, not the 400 the guide expects, and 400 with `error`; compacted 2/2 unset, 400 with `error`; strip fix 0/2 (M). The pi run stopped: its third request thought until `max_tokens` 16,384 (M) | Same as Opus, before any Bot uses Fable |
| `opencode-go/deepseek-v4.1-flash` | 854 in 12 chat keys (M) | 4 drops by the heuristic (E) | 2 failures, both `no_account` (M) | No signal exists: reasoning is plain text with no binding | pi run, compaction: 200, `reasoning_content` kept on the kept turns. The pi prune did not fire: no tool result over 4,000 chars. Replays: honest, pruned and compacted all 200; **omitting `reasoning_content` is 200 too**, so the 400 DeepSeek documents is not enforced through opencode-go (M) | None for the edits |
| `opencode-go/glm-5.3` | 0 (M). No Bot exposure: the 1,341 requests are workers' | none | none | No signal exists | pi run: prune 200, compaction 200. Replays: honest, pruned, compacted and `reasoning_content` omitted all 200 (M) | None for the edits. Whether preserved thinking is on at all is a separate question (below) |
| `antigravity-subscription/gemini-4-neon-high` | 1,042 (M) | 5 by the heuristic (E) | 6 failures: 5 `client_gone`, 1 "prompt is too long" (M) | No signal (no binding API) | Not reproduced (out of the task's four) | None |
| codex (`gpt-6.2-sol` 924, `gpt-6.1-sol` 766, `gpt-6-luna` 136, `gpt-6.1-terra` 81) | 1,907 (M) | 16 by the heuristic on `gpt-6-luna` (E) | `gpt-6-luna`: 115 of 136 failed, as 75 `no_account`, 35 `upstream_truncated` and 5 `client_gone`; none is about reasoning, so they are not caused by the edits. The others: 1, 4, 0 (M) | No signal (encrypted reasoning, no prefix check known) | Not reproduced | None |

Output tokens did not move in a way that 3 repetitions can see. Opus: honest 327, 316, 342; pruned and dropped 354,
325, 424; pruned with the strip 319, 297, 305; compacted and dropped 402, 448, 345; compacted with the strip 298, 343,
394. Fable: honest 197, 219, 252; pruned 309, 243, 282; strip 229, 237, 219. GLM swings between 600 and 5,300 in every
arm. On these short tasks, the cost of dropping is the lost reasoning, not a visible token jump (M, with n = 3).

## Findings

0. **Bots on the fallback provider send Claude no thinking (M).** `piModels` gives the `hypomnema-fallback` provider
   the models before it sets a Claude model's `anthropic-messages` wire (`clientcli/pimodels.go:115-147`), so every
   model there speaks `openai-completions`. The supervisor picks that provider for any Bot with fallbacks when the
   chat has no model of its own (`coordinator/model.go:46-48`). On zm, all 9 Bots have fallbacks, and 2 of 996 Bot
   chats have their own model. The gateway's translation keeps only role, content, tool calls and tool ids
   (`claude/request.go:347-409`), so pi's `reasoning_content` is dropped before Anthropic. Its chat stream returns
   thinking as `reasoning_content` text without the signature (`claude/stream.go:232`), so a signed block could not
   be rebuilt anyway. Measured: 24,000 chars of `reasoning_content` on an assistant turn, 88 prompt tokens with it and
   88 without. Removing all thinking is valid (`causes.md` keep list), which is why no Bot request fails. But it loses
   every earlier turn's reasoning, including within a tool loop, on every request. That is a larger loss than any
   edit below, and the edits cannot add to it on this path. The count script on the coordinator's chat agrees: no
   `diagnostics` in 11,745 assistant messages, though 31 prompt changes came after up to 1,163 stored thinking blocks.
1. **The check is wired through the gateway (M).** `drop_block_probe.py --self-test` went through
   `https://hypomnema.vadan.app/v1/messages` with a worker's gateway key, on the same disguised path as pi. For Opus 5.5
   and for Fable 5.2: the honest replay gave `input_transformations: []`; the edited replay gave one `thinking_dropped`
   (`prefix_binding_mismatch`) in `drop_block` mode and the 400 in `error` mode. The gateway adds a billing block to
   `system` on every request and moves pi's system prompt into the first user turn (`claude/cloak.go:151-187`). That
   is not an edit: every honest replay, and every pi turn without a prune, compaction or prompt change, came back `[]`.
   The gateway forwards neither `anthropic-thinking-prefix-mismatch` nor `request-id` (the probe printed "absent" and
   "request None").
2. **On the Messages path, pi replays signed thinking, the API reports, and only pi records it (M).** This is the
   path for a chat with its own model, as the `hypomnema` provider gives each Claude model. pi 1.8.0 replays `thinking` blocks
   with their signatures (pi-ai `api/transform-messages.js`: a signed block is kept for the same model). It sends Claude
   `thinking: {type: "enabled", budget_tokens: 8192, display: "summarized"}` with no `block_binding`, because the
   gateway's `models.json` gives no `compat` (`clientcli/pimodels.go:53-65`). pi sets `block_binding: drop_block` only
   for models with `compat.supportsMidConvoEffort` (pi-ai `api/anthropic-messages.js:1076-1084`). The gateway adds
   `thinking-binding-controls-2026-08-01` itself for Opus 5.5 and Fable 5.2 (`claude/beta.go:225-227`), so every
   response carries `input_transformations`. pi stores a non-empty one on the assistant message as an
   `anthropic_input_transformations` diagnostic (`anthropic-messages.js:793-803`). No Go code reads
   `input_transformations` (`grep -rn input_transformations internal --include=*.go` finds nothing), and
   `gateway_usage.reasoning_tokens` is 0 on every Claude row. So the only real-traffic record is in pi's session files.
3. **With the field unset, both Claude models drop rather than fail on this path (M).** The guide says Fable 5.2 gives
   a 400 for every account and Opus 5.5 may give one. Through the gateway's subscription path, both returned 200 with
   `thinking_dropped` on every unset arm, 26 requests in all. This explains why zm shows no thinking 400s while
   reasoning is still lost. The cause of this default is not known (an inference: the Claude Code subscription
   path). The guide warns that an unset default can change ("Assuming no error today means none tomorrow").
4. **A prune drops every thinking block after the pruned result, once per prune (M).** In the pi run, the real
   `pruneContext` committed at request 5 and 2 blocks were dropped; they were dropped again on all 8 later requests (one
   break, 2 distinct blocks lost). pi's protections (the last 3 assistant turns, the running turn) protect the tool
   results, not the thinking: the kept turns' thinking sits after the edit point. Guide tier 4 ("pruning old tool
   results ... No workaround exists").
5. **A compaction drops every thinking block of the kept tail (M).** pi's real compaction with `pi-compaction.mts`
   dropped 7 of 7 kept blocks on Opus, and the replay 4 of 4 on Opus and 2 of 2 on Fable. Guide tier 3 (`tail_kept` /
   `compaction_summary`). Idle compaction (`coordinator/idlecompact.go`) is the same pi compaction, sent as RPC
   `compact`.
6. **A Bot's prompt changing between pi processes drops all earlier thinking (M).** This was not in the issue.
   `hypomnema-pi` reads the Bot's instructions and memory once per pi process (`deploy/coordinator/hypomnema-pi:145-157`).
   The control plane stops an idle pi after 30 minutes (`coordinator/coordinator.go:31`). pi 1.8.0 stores a prompt
   change as a later system message, but without `compat.supportsMidConvoSystemMessages` it folds every system message
   back into the top-level prompt (pi-ai `utils/transcript.js:96-103`). The gateway then moves that prompt into the
   first user turn. A restart with the same prompt dropped nothing. With one memory line added, 2 of 2 were dropped.
   Guide tier 1 (`system_rerendered` / `first_message_rewritten`), an accidental edit. Pruning needs over an hour of
   idle, so every prune lands on a restarted pi. Where memory changed, the two causes coincide.
7. **DeepSeek and GLM have nothing to break (M).** Their reasoning is plain text, without a signature. pi replays it
   as `reasoning_content` (pi-ai `api/openai-completions.js:937-945`). The gateway passes the chat body through
   unchanged to opencode-go (`modelgateway/chat.go:275-300`, `opencode_adapter.go:156-166`). Pruning changes tool
   results only. Compaction removes the summarized turns' reasoning from the front and keeps the tail's, which DeepSeek
   reads as before. Omitting all `reasoning_content` was still 200 on both models, so the documented check is not
   visible through opencode-go.
8. **Fable 5.2 under pi's current request runs out of tokens (M; outside this issue).** With `enabled` and 8,192
   `budget_tokens` at `max_tokens` 16,384, its third request returned only thinking and stopped at `max_tokens`. That
   is worth fixing before a Bot is moved to Fable (it is in the same `compat` change as fix 4 below).

## Scope: every place that changes what was already sent

| Edit | Site | Tier and pattern (guide) | Deliberate? | Measured |
|---|---|---|---|---|
| Old tool results soft-trimmed or cleared after 1 h idle | `deploy/coordinator/pi-tool-pruning.mts:264-403` (`context` hook, 437-452) | 4, `tool_results_rewritten` | yes | Opus 2/2 (pi), 8/8 (replay); Fable 2/2 |
| Keep-tail compaction, threshold or overflow, the owner's Compact, idle compaction | pi `compaction.ts`; `pi-compaction.mts:25-29` keeps pi's `firstKeptEntryId`; `coordinator/idlecompact.go:14-18` | 3, `tail_kept` / `compaction_summary` | yes | Opus 7/7 (pi), 4/4 (replay); Fable 2/2 |
| Bot prompt and memory re-read for each pi process and folded into `system` | `hypomnema-pi:145-157`; `coordinator.go:31`; pi-ai `transcript.js:96-103`; `claude/cloak.go:151-187` | 1, `system_rerendered` / `first_message_rewritten` | no | Opus 2/2 |
| Tool list (codemode, MCP servers) different on a later pi process | `hypomnema-pi` flags; pi folds tool changes the same way | 2, `tool_set_changed` | no | Not measured (lead) |
| Old tool-result images replaced, in batches of 8, latched | `pi-image-eviction.mts:153-161` | 3, `media_stripped` | yes | Not measured: needs over 24 MB of images |
| Vault values masked in stored messages once a turn settles; a failed check replaces the whole message, thinking and tool calls included | `pi-secret-mask.mts:79-115` (`agent_settled` clears the originals, 76-77), `unchecked` 44-49 | 4 (redaction); the failure path also `predecessor_missing` | yes | Not measured (lead; rare) |
| Gateway: billing block, Claude Code identity, system moved to the first user turn, `_ide` tool renames, cache breakpoints | `modelgateway/claude/cloak.go`, `passthrough.go:108-142` | 0 (stable on every request) | - | Every honest replay `[]` |
| Gateway: chat to Messages for Claude keeps no reasoning, and the chat stream returns no signature (the Bots' path) | `claude/request.go:347-409`, `claude/stream.go:232`; chosen by `coordinator/model.go:46-48` | all thinking removed on every request (valid per the keep list, but every turn's reasoning is lost; mid-tool-loop too) | no | 24,000 chars add 0 prompt tokens |
| Gateway: chat body to opencode-go | `chat.go:275-300` | none (passed through) | - | DeepSeek and GLM 200 |
| agy's `reasoning_content` (Gemini) | `agy_adapter.go:575-700` | no binding check exists | - | Real traffic only |

Keep list, checked and fine: the gateway's per-request billing text and `metadata`, cache breakpoint moves, and the
thinking configuration itself.

## Proposed fix, per model and per edit

Learned from the guide's Step 3 recipes, its tier table and its keep list, and from the vendors' pages quoted below.

**Claude Opus 5.5 and Fable 5.2**

0. **The Bots' path first: carry signed thinking over the gateway's chat wire.** Fixes 1 to 4 matter on the chat path
   only once thinking reaches the API there. pi's chat client already keeps a `reasoning_details` array from the
   stream as the block's replay data and sends it back verbatim on the assistant message (pi-ai
   `api/openai-completions.js:99-116, 976-982`). That is the OpenRouter-style field for signed reasoning. Proposed:
   the gateway streams a Claude `thinking` block as a `reasoning_details` entry holding its text and signature (and a
   `redacted_thinking` block's data). It then turns the entries on an assistant message back into those blocks, in
   order, in front of the turn's text and tool calls. The guide's warning for a proxy applies: "Forward the caller's
   `anthropic-beta` values and `thinking.block_binding` unchanged and return `input_transformations` to them"
   (`causes.md`, failure modes). On a Bot fallback to another vendor, the gateway leaves the entries out, which is
   the model check's own rule (`causes.md`, "Switching models mid-conversation"). The other option is to serve Bot
   fallbacks on the Messages route, so that a Claude Bot speaks `anthropic-messages` like a chat with its own model.
   That moves the fallback logic (`modelgateway/chat.go:486-521`) to a second route. Either way, this fix is what
   brings Bots the reasoning they lose on every request today. Fixes 1 to 4 then keep it through the edits. The
   expected effect was not measured: it needs the change, and an eval to judge reasoning quality (the guide's Step 2.4).
1. **Pruning (tier 4): stop it on Claude and use server-side tool-result clearing instead.** The guide's row:
   "Bound outputs before the first send; later clearing through server-side context editing
   (`clear_tool_uses_20250919`, beta `context-management-2025-06-27`)". Measured through the gateway with a
   `context_management` edit on the minted conversations: Opus cleared 25,417 input tokens and Fable 25,259, with
   `input_transformations: []` even in `error` mode. Cost: #2328 measured cold wakes at 75
   for $159.86 in 1 h cache writes over a week. The client prune cuts what is rewritten cold. Server-side clearing
   cuts the same tokens, but the clearing request read only 1,665 tokens from the cache, so its cache cost must be
   measured over a week before the client prune is removed (E). DeepSeek and GLM keep the client prune: nothing
   binds their history.
   Fallback without clearing: at the prune, strip `thinking` from every assistant turn after the first pruned result,
   recorded in the same `hypomnema:cache-ttl-prune` entry. It loses the same reasoning as today's silent drop, but
   explicitly, and it does not depend on the unset default.
2. **Compaction (tier 3): strip thinking from the kept turns, deterministically.** The guide: "If the product keeps
   a verbatim tail, strip the `thinking` and `redacted_thinking` blocks from the retained turns ... and make the strip a
   deterministic function of the stored compacted transcript". Measured: 0 dropped after the strip, output within
   noise. It loses what is already lost today. The other options are the `compact-2026-09-04` beta, whose
   gateway passage was not tested and which is not in the gateway's beta list (`claude/beta.go:16-45`), or simple
   compaction (`keepRecentTokens: 0`), which changes behavior and would need an eval.
3. **Prompt across restarts (tier 1): freeze it and append the change.** The guide: "Render once, store the bytes
   with the conversation ... changes go out as appended `role: "system"` messages". pi already stores the change as
   a later system message. It folds it only because `compat.supportsMidConvoSystemMessages` is unset. Proposed: set it
   for the `claude-subscription/*` models in `pimodels.go` (and for the fallback provider's, with fix 0), after testing that the gateway's disguise keeps a mid-turn
   `role: "system"` message (the gateway lists `mid-conversation-system-2026-04-07`, `claude/beta.go:21`; untested, E).
4. **Production setting: send `drop_block` explicitly, and watch the diagnostics.** The guide: "do not leave the
   field unset, because the defaults differ by model and by surface". On this path unset already drops (finding 3).
   Setting it removes the dependence on that default. In pi it comes with `compat.supportsMidConvoEffort`, which also
   moves Claude to adaptive thinking with effort markers (`anthropic-messages.js:977-979, 1076-1088`). That also
   addresses finding 8, but it changes effort handling and needs its own measurement. Alert on the first
   `prefix_binding_mismatch` per chat, with the count script below as the starting point.

**DeepSeek v4.1 Flash: no change.** DeepSeek's Thinking Mode page
(https://api-docs.deepseek.com/guides/thinking_mode): "for requests carrying the `tools` parameter, the
`reasoning_content` must be fully passed back to the API in all subsequent requests ... If your code does not
correctly pass back `reasoning_content`, the API will return a 400 error." pi passes it back on every kept turn.
Pruning does not touch it, and compaction removes whole summarized turns. Through opencode-go even its absence was
200.

**GLM-5.3: no change for the edits.** Z.ai's Thinking Mode page (https://docs.z.ai/guides/capabilities/thinking-mode):
"you must return the complete, unmodified reasoning_content back to the API. All consecutive reasoning_content blocks
must exactly match the original sequence ... Do not reorder or edit these blocks; otherwise, performance may degrade
and cache hit rates may be affected." Neither edit changes a reasoning block. Separately, the chat-completion
reference says `clear_thinking` defaults to "`true` for earlier models" than GLM-5.4. pi sends `clear_thinking: false`
only for its own Z.ai provider (earendil-works/pi#6083), not to the gateway. So GLM-5.3's preserved thinking is
probably off on this path (E: what opencode-go's GLM endpoint defaults to was not read).

**Gemini (agy) and Codex: no change.** There is no binding check, and no failure in 30 days points at an edit.

## Real Bot sessions (n = 1)

The session files are under `/home/coordinator/.hypomnema-coordinator/sessions` (mode 750), which the worker's user
cannot read. Each Bot's sandbox sees only its own chat's sessions. So the coordinator ran
[assets/2026-12-09-pi-history-edits-count.py](assets/2026-12-09-pi-history-edits-count.py) on its own main chat:
`python3 -I 2026-12-09-pi-history-edits-count.py /home/coordinator/.hypomnema-coordinator/sessions 30`. The script
prints counts and an 8-character hash of each file path, no content. On the test sessions of this note, it
reproduces the capture: 2 blocks after the prune, 7 after the compaction, first break at turn 6 after the prompt
change.

Result on 2026-12-09, pi 1.8.0 (the only version in the chat's `pi/versions`; `agent_clis.latest` on zm is 1.8.0):

| Conversation | Assistant messages | Thinking blocks stored | Prunes | Compactions | Prompt changes | Events with thinking in the replayed history | Responses with `diagnostics` | Failures after an event |
|---|---|---|---|---|---|---|---|---|
| `1137af89` (the main Bot's main chat, Opus 5.5 on `hypomnema-fallback`) | 11,745 | 1,163 | 0 | 36 | 53 | 6 compactions (up to 13 blocks), 31 prompt changes (up to 1,163) | 0 of 89 | 0 |

Read with finding 0: no diagnostics, because no thinking reaches the API on this path. This is not "no drop
happened". 0 prunes: pruning was installed on 2026-12-08. It also needs 30% of a 400,000-token window (120,000
tokens), and idle compaction (`idlecompact.go`, over 80,000 tokens after 1 h idle) usually runs first on the same
wake (E). Covering every Bot chat needs the script run as root on zm, which only the owner can do.

## How each number was taken

- Bot traffic per model, failures and their text: zm CP database, read-only
  (`file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro`), `gateway_usage u JOIN gateway_keys k ON k.id = u.key_id
  WHERE k.bot_id != '' AND u.created_at > now - 30 d GROUP BY u.model`, with `sum(outcome != 'ok')`, `count(DISTINCT
  k.chat_id)`, `sum(reasoning_tokens > 0)`, and the failures grouped by `(model, outcome, substr(error, 1, 70))`.
- Heuristic compactions: per key in time order, a request whose `prompt_tokens` is under 60% of the previous one's
  when that was over 30,000; "failed after" is any of the next 3 requests not `ok`.
- Idle compactions: `grep 'event=coordinator.idle_compact ' /home/dat/hypomnema-cp/serve.log` (27 lines from
  2026-12-04, all Opus chats). For each, the chat key's requests in the 15 minutes after were checked for failures: 0.
  The output tokens there cannot be told apart from the summary request's without the session files.
- Self-test: `python3 -I drop_block_probe.py --self-test --model claude-subscription/claude-<opus-5-5|fable-5-2>
  --yes [--mode error]`, with `ANTHROPIC_BASE_URL` the gateway and a worker's gateway key.
- pi runs: pi 1.8.0 from `deploy/coordinator/package-lock.json`, with a `models.json` shaped as `pimodels.go` writes it
  for these four models, behind a local recording proxy. For the prune: a test extension that calls the real
  `pruneContext` with the TTL treated as expired, a 20,000-token window and `reclaimMinChars` 4,000, so a short chat
  reaches it. For the compaction: RPC `compact` with the real `pi-compaction.mts` and `keepRecentTokens` 4,000. For
  the restart: three `pi -p` processes on one session, the third with one more line in `--append-system-prompt`. Six
  prompts over a 900-row file of numbers at `--thinking high`.
- Replays: a driver mints a 4-prompt tool-using conversation through the gateway (adaptive thinking; the thinking
  configuration is outside the compared prefix). It then sends the next request in each arm, 3 times unset and once
  per mode: honest, pruned (pi's `softTrimText` on the largest tool result before the last 3 assistant turns),
  compacted (pi's summary message, then the turns from a pi cut point), and each edit with the thinking stripped
  after the edit. For Fable, the compaction cut was moved to a split-turn point (message 3, as pi's `findCutPoint`
  allows), because Fable thought only on its first turn and the turn-boundary cut replayed no thinking. DeepSeek and
  GLM: the same over `/v1/chat/completions`, plus `reasoning_content` omitted as a control.
- Server-side clearing: the minted conversations plus `context_management.edits =
  [clear_tool_uses_20250919, trigger 5,000 input tokens, keep 2]` and the `context-management-2025-06-27` beta, with
  `block_binding` unset and set to `error`.
- Chat path: two `POST /v1/chat/completions` to `claude-subscription/claude-opus-5-5` with `reasoning_effort: low` and
  the same messages, one assistant turn carrying 24,000 chars of `reasoning_content` and one without; `usage.prompt_tokens`
  was 88 both times. Bots and chats: `SELECT id, provider, model, fallbacks FROM bots` (9 Bots, all with fallbacks) and
  `SELECT count(*), sum(coalesce(model, '') != '') FROM chats WHERE bot_id IS NOT NULL` (996, 2).
- Requests spent: about 60 Claude and 120 opencode-go, all on the subscriptions through the gateway.

## Proposed diff (not applied)

One cause per diff, as the guide asks, in the order proposed. Fix 0 is a sketch of the gateway's side only; its
stream half (emitting `reasoning_details` with the signature from `claude/stream.go`) follows the same shape.

```diff
--- a/internal/controlplane/modelgateway/claude/request.go
+++ b/internal/controlplane/modelgateway/claude/request.go
@@ func convertMessages(raw []json.RawMessage) (system []any, messages []any) {
 		var msg struct {
 			Role         string          `json:"role"`
 			Content      json.RawMessage `json:"content"`
+			// The signed thinking of this turn, as the chat stream gave it to the client (#945): pi sends
+			// reasoning_details back verbatim (pi-ai openai-completions.js resolveReasoningReplay).
+			ReasoningDetails []struct {
+				Type      string `json:"type"`
+				Text      string `json:"text"`
+				Signature string `json:"signature"`
+				Data      string `json:"data"`
+			} `json:"reasoning_details"`
@@
 		case msg.Role == "assistant" && len(msg.ToolCalls) > 0:
-			blocks := contentBlocks(msg.Content)
+			blocks := append(thinkingBlocks(msg.ReasoningDetails), contentBlocks(msg.Content)...)
```

```diff
--- a/deploy/coordinator/pi-tool-pruning.mts
+++ b/deploy/coordinator/pi-tool-pruning.mts
@@ export default function toolPruning(pi: Pi, nowFn: () => number = Date.now): void {
 	pi.on("context", (event, ctx) => {
 		ensureSession(ctx);
+		// Claude binds each thinking block to the history before it: a client prune drops the reasoning of every later
+		// turn (#945). Its tool results are cleared server-side instead (before_provider_request below).
+		if (bindsThinking(ctx.model)) return undefined;
 		const sessionDir = ctx.sessionManager.getSessionDir ? ctx.sessionManager.getSessionDir() : undefined;
@@
+	// Server-side clearing does not count as an edit (claude-api preserved-thinking guide, tool_results_rewritten row).
+	// On the chat wire, the gateway must pass context_management on to the Messages body (with fix 0).
+	pi.on("before_provider_request", (event, ctx) => {
+		if (!bindsThinking(ctx.model)) return undefined;
+		return {
+			...event.payload,
+			context_management: {
+				edits: [{ type: "clear_tool_uses_20250919", trigger: { type: "input_tokens", value: 120_000 },
+					keep: { type: "tool_uses", value: 3 }, clear_at_least: { type: "input_tokens", value: 16_000 } }],
+			},
+		};
+	});
+
+// bindsThinking is a model whose thinking blocks are bound to the conversation: the gateway's Claude models, on
+// either wire (claude-subscription/claude-opus-5-5, claude-fable-5-2, a table name such as claude-opus-5-5).
+function bindsThinking(model?: { id?: string; reasoning?: boolean }): boolean {
+	return Boolean(model?.reasoning && /(^|\/)claude-/.test(model.id ?? ""));
+}
```

```diff
--- a/deploy/coordinator/pi-compaction.mts
+++ b/deploy/coordinator/pi-compaction.mts
@@ export default function compaction(pi: ExtensionAPI): void {
   pi.on("session_before_compact", (event, ctx) => summarize(event, ctx));
+  // Keep-tail compaction: the kept turns' thinking was made with the summarized turns before it and cannot verify
+  // (#945). Strip it, as a pure function of the branch, so every later request sends the same bytes.
+  pi.on("context", (event, ctx) => {
+    if (!/(^|\/)claude-/.test(ctx.model?.id ?? "")) return undefined;
+    const branch = ctx.sessionManager.getBranch();
+    const last = branch.findLastIndex((e) => e.type === "compaction");
+    if (last < 0) return undefined;
+    const before = Date.parse(branch[last].timestamp);
+    return {
+      messages: event.messages.map((m) =>
+        m.role === "assistant" && m.timestamp <= before
+          ? { ...m, content: m.content.filter((b) => b.type !== "thinking") }
+          : m),
+    };
+  });
 }
```

```diff
--- a/internal/controlplane/clientcli/pimodels.go
+++ b/internal/controlplane/clientcli/pimodels.go
@@ type piModel struct {
 	ContextWindow    int64              `json:"contextWindow,omitempty"`
 	MaxTokens        int64              `json:"maxTokens,omitempty"`
+	// Compat is pi's per-model switches (pi-ai compat-schema.ts). A Claude model gets mid-conversation system
+	// messages, so a changed Bot prompt is appended instead of re-rendered (#945), and adaptive thinking with an
+	// explicit block_binding (needs its own measurement of effort first).
+	Compat map[string]bool `json:"compat,omitempty"`
 }
@@ func piModels(ctx context.Context, e *env, _ *flag.FlagSet) error {
 		case "anthropic-messages":
 			pm.API, pm.BaseURL = wire, root
+			pm.Compat = map[string]bool{"supportsMidConvoSystemMessages": true, "supportsMidConvoEffort": true}
```
