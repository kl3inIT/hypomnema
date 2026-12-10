# Cost and efficiency audit of model use on real traffic (2026-12-10)

Issue #2539, part of #945. Method: the `claude-api` skill's `cost-optimize` workflow
(anthropics/skills `skills/claude-api/shared/cost-optimization.md` at `c82f95b`) and, where a finding is a harness
setting, `harness-audit.md` groups H1-H4 at the same commit. Every figure is from zm's control plane database, read
only (`file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro`, SELECT only), and `serve.log`, read with grep, at
control plane v0.9.191. The window is the 14 days from 2026-11-26 04:32 to 2026-12-10 04:32 UTC. Weekly figures are
the 14-day figure halved, except where a feature or fix went live inside the window: those findings count only the
days after it started on zm (`platform.server.started` lines of `serve.log`) and scale them to a week. Nothing in the
product was changed, and no issue was filed or edited.

## Step 0: scope, quality bar, baseline, pages fetched

- **Scope.** Every model request through the gateway (`gateway_usage`), split into traffic classes: workers by role
  (Task profile) and runtime, Bots by Bot, and other keys (the owner's external keys).
- **Platform.** Subscription plans: Claude (about 70 account ids in the window), Codex, Antigravity, OpenCode Go and
  OpenCode Free. No traffic is billed per token. The **dollars below are API-equivalent**: `gateway_usage.cost_micros`,
  the gateway's price at the vendor's API rate (`prices/prices.go:295-296`; a 1-hour cache write is 2× input).
  Checked against Anthropic's Pricing page (fetched 2026-12-10): Claude Opus 5.5 is $4 input, $5 5-minute write,
  $8 1-hour write, $0.20 cache read and $20 output per million tokens, as the gateway's book (`prices.json:261-266`).
  A subscription's quota is spent by the same tokens, but how Anthropic weighs each class against a plan's windows is
  not published: the dollar figure is the ranking unit, not a bill (inference).
- **Quality bar.** The evals of PR #2493 (`evals/`) cover workers, reviewers, the coordinator and Bots. No eval
  covers a cache or routing change, which is cost-only: those are free wins, measured on cost. Every trade-off below
  is marked "needs an eval".
- **Replays.** None. No request that spends money or quota was sent: **replay spend is $0, 0 tokens, 0 quota.** All
  numbers come from rows already recorded.
- **Changes inside the window** (each finding that depends on one says so):
  - idle compaction (`coordinator/idlecompact.go`, #1928, commit `592fb87fa`) first ran on zm in v0.9.165, started
    2026-12-04 08:47:56 UTC;
  - the review round hold of #1891 (`reviewLimitReached`, PR #2247, commit `700c1d960`) first ran in v0.9.182, started
    2026-12-07 05:54:10 UTC (v0.9.181 does not contain the commit: `git merge-base --is-ancestor`);
  - limits readings (`subscription_limit_readings`, migration `00213`, merged 2026-11-30): the first row on zm is
    2026-11-30 08:18 UTC;
  - `gateway_usage.moved_on_reason` (migration `00232`, merged 2026-12-03): rows before then cannot carry it;
  - pi's tool-result pruning (`deploy/coordinator/pi-tool-pruning.mts`) was installed on zm on 2026-12-08
    (`2026-12-09-pi-history-edits-and-reasoning.md`).

## Step 1: token profile

Query P1 below. 14 days, every row:

| Provider | Requests | Prompt tokens | Of which cache reads | Cache writes (1 h) | Output | API-equivalent $ |
|---|---|---|---|---|---|---|
| claude-subscription | 105,927 | 19.90 B | 19.32 B (97.1 %) | 572.5 M (566.1 M) | 67.4 M | 9,733 |
| codex-subscription | 48,871 | 4.39 B | 4.20 B (95.7 %) | 0 | 20.7 M | 977 |
| antigravity, node-reported (`worker`) | 275 | 1.18 B | 1.12 B | 0 | 6.3 M | 420 |
| antigravity, gateway | 5,622 | 0.13 B | 0.10 B | 0 | 5.1 M | 185 |
| opencode-go | 38,219 | 2.26 B | 2.19 B | 0 | 21.1 M | 43 |
| search, speech, others | 11,099 | | | | | 6 |
| **Total** | | | | | | **11,365 (≈ 5,680 a week)** |

Claude Opus 5.5 alone is $9,188 of it. Its split, at the Pricing page's rates: cache reads 18.58 B tokens, $3,715
(40 %); **cache writes 531 M tokens, about $4,240 (46 %), from 2.8 % of its input tokens**; output 60.7 M, $1,214
(13 %); uncached input 4 M, $16. The writes are the lever: a cold write of a 300 k conversation costs $2.40, forty
times its read.

By class (query P2), the largest: implementer on Opus 5.5 $5,732 (67,083 requests); Bot Hypo on Opus $1,849
(15,892); reviewer on GPT-6.2 Sol $645; Bot VMAP on Opus $590; architect on Fable 5.2 $339; Bots MemoryOS $277 and
BeyondPilot $271; implementer on Gemini 4 Neon medium $256; reviewer on Opus $228; implementer on GPT-6.2 Sol $221.
Workers are $7,980 of the total, Bots $3,221. One chat, Hypo's main chat, is $1,412: 11,618 requests averaging
297 k prompt tokens.

Where Opus 5.5 cache writes are cold (query P3: an Opus request that writes more than half of a prompt of at least
20 k tokens), by cause, 14 days. Dollars are each row's writes at $8 a million for 1-hour writes and $5 for 5-minute
writes. The causes are tested in the order of the table's rows, so a request is counted once, under its first cause:

| Cause | Bots: requests, tokens, $ | Workers: requests, tokens, $ |
|---|---|---|
| New conversation (first request of the chat or Dispatch) | 588, 10.7 M, 85 | 839, 80.0 M, 639 |
| Idle over an hour (TTL expired) | 199, 58.2 M, 466 | 5, 1.0 M, 8 |
| Model changed from the conversation's previous request | 0 | 0 |
| Account changed within the hour, same key | 148, 60.6 M, 485 | 359, 81.4 M, 651 |
| Account changed within the hour, new key of the same chat (a new pi process) | 82, 31.6 M, 253 | – |
| Bots only: compaction summary request (the next prompt is under 40 % of it) | 23, 9.0 M, 72 | – |
| After a compaction or prune (the prompt is under 60 % of the previous) | 35, 2.1 M, 17 | 64, 1.7 M, 13 |
| Same account within the hour, prefix changed | 195, 17.3 M, 138 | 296, 8.1 M, 64 |

The rest of the Opus writes (about $1,350) are warm loops writing each turn's new part, which is how caching is meant
to work (`cost-optimization.md` § 2.1, "roughly one turn's worth").

## Ranked findings

Ranked by savings ceiling, not application order: free wins first, then trade-offs, each by API-equivalent dollars a
week; then lines already owned by other issues. A ceiling's weekly figure uses the days after the change it depends
on, where one went live inside the window.

| # | Finding | Type | Ceiling, $ a week (API-eq.) | Data source | Runtimes, models | Evidence | Reference | Fix | Issue |
|---|---|---|---|---|---|---|---|---|---|
| 1 | Warm conversations moved to another Claude account while their cache is warm, each move a cold rewrite of the whole context | free win | **≈ 643** (spent ≈ 695: Bots 369, workers 326) | measured, usage rows | Claude Code workers and pi Bots, Opus 5.5 | P3, P4 | CLIProxyAPI, omp, LiteLLM, OpenRouter | Keep a warm conversation on its account unless it fails; persist pins; key a Bot's session by its chat | New |
| 2 | Review rounds after a pull request's third round with an `incorrect` verdict and no hold, after the hold of #1891 went live | free win | ≤ 84 (upper bound) | measured, Task and verdict rows | all worker runtimes | P7 | Codex `MAX_REVIEW_ATTEMPTS = 3`, oh-my-opencode `MAX_REPAIR_ROUNDS = 3` (`docs/role-routing.md:265`); t3code and OpenClaw start no review round on their own | Check why 3 automatic rounds were not held; hold the coordinator to `review.md:166-172` | New (lead) |
| 3 | Bot chats rewrite most of their prompt within a tool loop on the same account | free win once the cause is known | 69 | measured, usage rows | pi Bots, Opus 5.5 | P3, P4b | Claude Code and OpenClaw keep history byte-stable between turns | `measure` first: log which block of a Bot request changed | New (measure) |
| 4 | Requests that spent tokens and failed (client gone, truncated, upstream error) | – | ≈ 27 | measured | Codex, Claude, OpenCode Go | P9 | CLIProxyAPI `conductor_stream.go:417-430` | None: small | None |
| 5 | Idle Bot chats over 80 k tokens rewritten cold without idle compaction, since it went live | free win | ≈ 24 | measured, usage rows and `serve.log` | pi Bots, Opus 5.5 | P3, P5 | Hermes, OpenClaw (as `idlecompact.go` cites) | Find why `maybeIdleCompact` did not run for 10 wakes in 7 chats | New (small) or a comment on #1928 |
| 6 | pi's compaction summary request is written to the 1-hour cache by the gateway and never read | free win | ≈ 23 | measured, usage rows | pi Bots, Opus 5.5 | P3, F5 | pi sends its summary uncached (`pi-compaction.mts:31-34, 179`); OpenRouter "Disabling prompt caching" | Let the summary request go without the gateway's breakpoints: $4 instead of $8 a million | New (small) |
| 7 | Implementers on Opus 5.5 at `high` cost 2.3× a `medium` Dispatch at the median | trade-off, needs an eval | ≤ 805 (confounded: `high` is chosen for harder Tasks) | measured, Dispatch rows | Claude Code implementers, Opus 5.5 | P12 | oh-my-opencode runs its `unspecified-high` category on Opus 5.5 at `medium` (`agent-model-matching.md:157`); `cost-optimization.md:220` | `measure`: the implementer eval at `medium` and `high` on the same Tasks | #2498 (effort per role) |
| 8 | Bot main chats and Claude Code workers run up to 85 %–97 % of a 1 M window; 58 % of Bot Opus dollars are in requests over 400 k tokens | trade-off, needs an eval | ≈ 450 | measured, usage rows | pi Bots, Claude Code implementers, Opus 5.5 | P6 | API default compaction trigger 150 k; Codex peaks at 284 k here | `measure`: compactions per task and cost per completed task at a lower trigger, on the Bot eval | New (measure) |
| 9 | Each new worker writes its first request cold | owned elsewhere | 320 | measured, usage rows | Claude Code workers, Opus 5.5 | P3, starting-cost note | – | Already in #2498's cuts (the memory block, the repository's `AGENTS.md`) | #2498 |
| 10 | Work thrown away: canceled implementer Tasks; rate-limited Dispatches restarted on the fallback model; Dispatches failed in the worker or lost | none proposed | 258 + 73 + 85 + 5 (not all waste) | measured, Dispatch rows | all | P8 | – | None: cancels are decisions, and a fallback to another runtime cannot continue the conversation | None |
| 11 | Bots on the chat route lose all earlier Claude thinking | quality | $0 direct | measured (#2519) | pi Bots, Opus 5.5 | `2026-12-09-pi-history-edits-and-reasoning.md` | – | PR for #2528 | #2528 |
| – | Requests refused with no free account (no tokens spent): 4,047, of them OpenCode Free 746 of 2,102 | – | $0; latency | measured | OpenCode Go and Free, Codex | P9 | – | None | None |

### 1. Warm conversations moved between Claude accounts

**What the data shows (M, P3 and P4, Opus 5.5).** 589 Opus requests moved a conversation to another account within the
hour and rewrote at least half their prompt: 173.6 M tokens, $1,389 in 14 days. Bots: 148 within one key and 82 where
a new pi process of the same chat got a new key ($738). Workers: 359, all within one key ($651). A move after a
failure of the old account is the exception: at most 19 moves had a non-ok row of the old account in the 10 minutes
before (15 `client_gone`, 2 `upstream_error`, 2 `truncated`), and in 7 the moving key's own request had failed in
between. Two views of the same moves; they overlap:

| P4 view | Moves | Tokens rewritten | $ |
|---|---|---|---|
| A control plane restart between the two requests (`platform.server.started`) | 110 | 34.2 M | 274 |
| Old account's latest limits reading in the 3 hours before: in reserve (highest window 90 %–99 % used) | 178 | 51.5 M | 411 |
| … a window used up (100 %) | 30 | 12.9 M | 103 |
| … below 90 % | 150 | 43.5 M | 348 |
| … none, because the move came before readings were recorded (2026-11-30 08:18 UTC + 3 h) | 231 | 65.8 M | 526 |
| … none, after readings were recorded | 0 | 0 | 0 |

**Why (read in code).** The account is chosen per request. A session keeps its account only through the in-memory
pin `s.pins` (`subscription/rank.go:46-51, 214-252`), lost at every restart. The pin is dropped when the account goes
into reserve and a sibling is not (`rank.go:190-204`, from omp `select.ts:910`), and a resting account is skipped
(`subscription.go:753-763`). A Bot's chat request runs under the session `"claude:" + keyID` (`claude_adapter.go:88-99`),
and each pi process gets a new key, so a resumed chat starts with no pin and is ranked afresh (`rank.go:206-209`).

**References.**
- CLIProxyAPI (`router-for-me/CLIProxyAPI` at `8aaf875`) moves a session's affinity only on an error: 401, 402,
  403, 404 or 429, an unsupported model, a challenge, a bad grant or no credit
  (`sdk/cliproxy/auth/selector.go:1568-1581`). A request with no session id is matched to its account by the
  longest common prefix of its turns (`pickLCP`, `selector.go:1883-1889, 2589-2600`).
- omp (`can1357/oh-my-pi` at `92246da`) persists its pins in its credential store: rows kept 30 days, rewritten at
  most each minute (`packages/ai/src/auth/affinity.ts:10-23`). The warm time for Claude is an hour
  (`packages/ai/src/usage/claude.ts:1081`). It also evicts a pinned account in reserve (`select.ts:910-956`), as the
  gateway does.
- LiteLLM (`BerriAI/litellm` at `8704a0d`) routes a request to the deployment that cached its prefix, by a digest of
  the marked prefix, for 5 minutes or an hour by the breakpoint's TTL (`PROMPT_CACHE_PIN_TTL_SECONDS = 300` and
  `PROMPT_CACHE_ONE_HOUR_PIN_TTL_SECONDS = 3600`, `litellm/router_utils/prompt_caching_cache.py:39-40`).
- OpenRouter's prompt-caching guide (read 2026-12-10) routes a conversation back to its provider for 60 minutes of
  inactivity. Without a session id, it keys the conversation by a hash of the first system message and the first
  other message, and it re-routes only after an error.

**Proposed fix (free win, cost-only measurement).**
- (a) Persist the pins, as omp does, so a restart does not move every live conversation.
- (b) Key a Bot chat's Claude session by its chat id, or by its opening messages as OpenRouter and CLIProxyAPI do,
  not by the key id, so a new pi process stays on its account.
- (c) Keep a warm conversation on its account while that account answers. Move it on a refusal or a used-up window,
  as CLIProxyAPI and OpenRouter do; a new conversation still goes to the ranked account. This departs from omp's
  reserve eviction. The reason: a 300 k conversation's move costs 300 k written at 2× input, more quota than the
  reserve protects (inference, from the table above).
- (d) Find the cause of the 150 moves below 90 %. Log the reason with the account choice; no reference logs this,
  so it is a measurement aid only.

Ceiling: the 589 moves, $1,389 in 14 days, less the moves (c) still makes at a used-up window ($103): $1,286, about
$643 a week.

### 2. Review rounds past the limit, after the hold went live

**Data (M, P7).** The hold of #1891 (`reviewLimitReached`, `orchestration/reviewstart.go:412`) holds an automatic
review or fix round once 3 rounds are done and the newest verdict is `incorrect`; the coordinator's rule is the same
(`internal/controlplane/clientcli/skills/hypomnema-coordinator/references/review.md:166-172`: after round 3, report to
the owner's Inbox "and add no Task"). From 2026-12-07 05:54 to the window's end (2.94 days), 140 pull requests were
reviewed; 18 reviews followed an `incorrect` verdict at round 3 or later:

| Case | Reviews | Pull requests |
|---|---|---|
| After a hold item for the pull request was closed (the owner's answer, `done` or `dropped`) | 6 | MemoryOS #1034, vmap-cdp !42, hypomnema #2280, #2290, #2327, deployment !1021 (round 8) |
| A Task the coordinator wrote itself ("Re-review …", "Final check …"), with no hold item | 9 | deployment !1018 (2), !1019, !1020 (2), !1021 (round 7), vmap-cdp !47, !51, !56 (round 5) |
| The control plane's own spec (`Review pull request: … Head: …`, `reviewstart.go:567`), with no hold item | 3 | hypomnema #2320 (round 4), infrastructure !59 (round 5), vmap-cdp !56 (round 4) |

The review and fix Tasks of 4th and later rounds of the pull requests in the second and third rows cost $35 in those
2.94 days: about $84 a week, an upper bound, since some were asked for by the owner in chat (not checked). Over the
whole window, before the hold, 44 pull requests had 4 or more review Tasks; those rounds are history and not counted.

**References.** Codex stops at `MAX_REVIEW_ATTEMPTS = 3` and oh-my-opencode at `MAX_REPAIR_ROUNDS = 3`
(`docs/role-routing.md:265`). t3code's review is a diff viewer for a person (`apps/server/src/review/ReviewService.ts`
at `e3798e7`), and OpenClaw's review of a pull request starts on a maintainer's command
(`docs/reference/pull-request-review-flow.md:149` at `9613acf`): neither starts rounds on its own.

**Fix.** An issue with these 12 reviews: why the 3 control-plane rounds found no hold (the rounds may sit in another
Run, or a verdict without `Head:`), and whether the 9 coordinator rounds had an owner's word in chat. It may be
intended; that is not known.

### 3. Bot prompts rewritten within a tool loop

**Data (M, P3, P4b).** 195 Bot Opus requests on the same key and account, within the hour, wrote more than half of a
prompt that had not shrunk: 17.3 M tokens, $138 in 14 days. The median gap from the previous request was under a
minute: they are inside a tool loop. The cache read before the rewrite had a median of 17.2 k tokens (10th percentile
0, 90th 24.2 k), about the size of a Bot's system prompt and tools (22.5 k first request, starting-cost note): the
history after them changed, and in 22 the whole prompt did. 71 are in two chats (Hypo's main, VMAP's). They are spread
over the window (28 on 11-26, 24 on 12-04, 7 on 12-10), so they predate pi's pruning, which runs only after an hour of
idle (`pi-tool-pruning.mts:1, 35`).

**What was checked (row 1 of #2539).** The gateway's `cloak` (`claude/cloak.go:151-187`) moves the client's system text
under the first user turn on every request the same way, so it does not change between two requests of one body
shape. Its billing block changes each turn (`claude/billing.go:7-10`), yet 97.1 % of Claude prompt tokens are read from
the cache, so that change does not cost a rewrite on the common path (inference). #2328's cold wakes are finding 5.
The cause is not found: the gateway keeps no request bodies.

**Fix.** `measure`: log, for Bot requests that write more than half their prompt within the hour, the index of the
first message whose hash differs from the previous request's. No reference logs this; it is a measurement aid. The
workers' 296 rows of the same cause are not a fault: 277 started before the previous request ended, with about 9.5 k
read (Claude Code's own system and tools), which is Claude Code's side requests and subagents on the Dispatch's key.

### 5. Idle Bot chats rewritten cold without idle compaction

**Data (M, P5).** Counted from 2026-12-04 08:47, when idle compaction first ran on zm (5.82 days): 80 Bot Opus requests
followed more than an hour of idle and rewrote their prompt cold, 6.8 M tokens, $54. 62 were under 80 k tokens, below
`idlecompact.go`'s floor (more than an hour idle and more than 80,000 context tokens,
`coordinator/idlecompact.go:12-18, 34-36`); pi's pruning is meant for those since 2026-12-08. 18 were over it (3.3 M,
$27). 8 of the 18 had a `coordinator.idle_compact` line for the chat in the 15 minutes before: they are the compaction's
own summary request (finding 6). 10, in 7 chats, had none: $24 a week. `serve.log` has 30 idle compaction lines,
all after 2026-12-04 08:47.

**Why (read in code, cause not yet found).** `maybeIdleCompact` runs only from the supervisor's send path, and only
when pi is not working (`coordinator.go:458-463`). It reads the size from `ChatIdleState`. Which condition skipped the
10 is not known. Candidates: a wake through another path, a stale `context_tokens`, or a pi still marked working.

**Fix.** A small issue, or a comment on #1928, to find the condition with this query and the chats' logs.

### 6. The compaction summary is written to the 1-hour cache

**Data (M, F5).** 37 Bot Opus requests wrote at least half of a prompt of 20 k or more and were followed by a prompt
under 40 % of theirs: pi's summary request (`pi-compaction.mts`). 23 are the table's "compaction summary request"
row; 14 follow an idle hour, the summaries of idle compaction. Together: 11.4 M tokens written, $91 in 14 days.
Nothing reads them: the next request starts from the summary.

**Why.** The gateway marks breakpoints on every chat request: system, last tool and last message, each kept an hour
(`claude/cache.go:22-32, 211-275`). The summary is one user message with the serialized conversation, sent "no prompt
cache, as pi" (`pi-compaction.mts:31-34`, `cacheRetention: "none"` at `:179`).

**Fix.** Let a chat request opt out of the gateway's breakpoints, and send the summary request that way. It is then
billed as uncached input, $4 a million instead of $8 (or $5 for the 5-minute part): $45.7 saved in 14 days, about $23 a
week. From pi's own uncached summary and OpenRouter's explicit no-cache mode for a one-off prompt.

### 7. Effort of Opus implementers (row 6 of #2539, trade-off)

**Data (M, P12).** Implementer Dispatches on Opus 5.5 in 14 days: at `high` 663 (532 succeeded), median $4.05 and mean
$6.09 a Dispatch, $4,038 in all; at `medium` 500 (445 succeeded), median $1.78 and mean $3.66, $1,829. Sonnet 5.5 at
`low`: 73, median $0.17. The coordinator chooses the effort by the Task, so harder Tasks run at `high`: the gap is not
the effect of effort alone. The ceiling, if `high` Dispatches cost what `medium` ones do: 663 × ($6.09 − $3.66) =
$1,611 in 14 days, about $805 a week.

**Reference.** oh-my-opencode runs its high-effort category on Opus 5.5 at `medium` and its search roles on small
models (`code-yeongyu/oh-my-opencode` at `be84607`, `docs/guide/agent-model-matching.md:157, 254`). The cost guide:
"Lower `effort` first", one notch at a time against the eval (`cost-optimization.md:220`).

**Fix.** `measure`, needs an eval: the implementer eval of PR #2493 at `medium` and `high` on the same Tasks, reading
pass rate and cost per Task. #2498 owns effort per role; add these numbers there.

### 8. Contexts run near the 1 M window (trade-off)

**Data (M, P6).** Bot Opus requests by prompt size: 0–200 k tokens, 31 % of their dollars; 200–400 k, 11 %;
400–600 k, 24 %; 600–800 k, 27 %; over 800 k, 7 %. The largest was 851 k. pi compacts a Bot's chat once fewer than
`max(15 % of the window, 16,384)` tokens are free (`deploy/coordinator/hypomnema-pi:236-239`). That is about 850 k on
Opus 5.5's 1 M window, matching the largest prompts. Implementer Opus requests: 400 k and over are 26 % of their
dollars, the largest 968 k. The median Dispatch peaks at 235 k and the 90th percentile at 519 k. The Codex reviewer
peaks at 284 k.

**Reference.** The Claude API's server-side compaction triggers at 150 k tokens by default (`SKILL.md:278` at
`c82f95b`). Harness-audit group H4 (`harness-audit.md:141`): a trigger at or above the default with no measurement on
record is a `measure` finding, with no new value given. The cost guide (§ 2.3): compaction "took roughly a third off
the bill" on a long run, and each summary can drop what the task needs.

**Fix.** `measure`, needs an eval. Run the Bot eval of PR #2493 at the current trigger and at a lower one (one change,
repeated trials), and read compactions per chat, cost per completed task and the score. On the same finding, the fixed
part sent after every compaction: the Bot prompt, about 6 k to 22 k tokens (starting-cost note). Ceiling: halving the
average size of requests over 400 k would save about $900 in 14 days, before the extra summaries (E).

**Follow-up (#2552, 2026-12-10, checked on `main` at `41a70819c`, no defaults changed).**

- **Premise correction.** On `main`, Bots do **not** compact at 850 k on a 1 M window: PR #1942 (issue #1930, commit
  `26279f9ad`, merged 2026-12-04) already capped `modelgateway.MaxContextWindow` at **400 k**
  (`internal/controlplane/modelgateway/attributes.go:27`) and capped `orchestration.CompactReserve`'s effective trigger
  at **200 k** (`internal/controlplane/orchestration/chats.go:126,132-139`: `CompactReserve(400_000) == 200_000`). Only
  the comment in `deploy/coordinator/hypomnema-pi:236-239` still said `max(15 % of its window, 16,384)` (now updated to
  match `CompactReserve`). Because the 14-day audit window (2026-11-26 to 2026-12-10) straddled 2026-12-04, P6's >400 k
  Bot Opus rows reflect pre-#1930 traffic (and any long-lived pi process not restarted after #1930). Post-#1942
  read-only telemetry on zm (Opus 5.5, `gateway_usage` joined on `gateway_keys`, read 2026-12-10):
  - Bot keys since `2026-12-04 09:00Z`: 9,562 requests, largest 551,565 tokens, only 5 over 250 k and 2 over 400 k;
    since `2026-12-07`: 6,037 requests, largest 316,809 tokens, only 2 over 250 k.
  - Dispatch keys (Claude Code) since `2026-12-04`: largest 371,096 tokens (under the 400 k cap), 4,018 requests over
    250 k.
  - Conclusion: the Bot part of finding 8 was mostly fixed by #1942 (2026-12-04); what remains is workers running
    between 250 k and the 400 k cap.
- **Eval harness and long cases.** The 8 original Bot cases (`evals/bot/cases.json`, 18 KB total, <30 k tokens each)
  are too short to reach compaction. Added an eval-only `-compact-trigger <tokens>` knob to `evals/evalkit` (using
  `deploy/coordinator/pi-compaction.mts`'s summary prompt and 20 k `keepRecentTokens`, recording compactions, cache
  writes, 1 h cache-write pricing at 2× input, and the summaries' own cost) and 2 long Bot cases built from real
  `zalo_messages`/`inbox_list`/`web_fetch` shapes (`evals/bot/long.go`): `long-chat-draft-and-exact-id` (~160 k tokens)
  and `long-chat-tool-loop-crosses-trigger` (~105 k → 154 k → 204 k across two `web_fetch` turns). Noise floor at 10
  cases × 2 samples: ≈ ±22 points.
- **Implementer eval (`evals/worker`).** Claude Code's auto-compaction window *can* be set per run via
  `CLAUDE_CODE_AUTO_COMPACT_WINDOW=<tokens>` (already wired in `internal/node/claude/runner.go:252-254`, currently
  400 k via `MaxContextWindow`) or `--autocompact <100k-1M>` (`claude --help`). However, `evals/worker` replays through
  `evalkit.Play` over `/v1/chat/completions` rather than spawning `claude` (`evals/worker/worker.go:338`), and its 9
  cases are <30 k tokens, so it cannot exercise Claude Code's internal auto-compaction.
- **Local gateway P6 replay (fake Anthropic upstream, $0 live spend, `go test ./evals/bot -run TestP6LocalGatewayReplay`).**
  Replaying the 2 long Bot cases through the real `modelgateway` `/v1/chat/completions` handler into SQLite
  `gateway_usage` and running query P6:

| Trigger | Compactions (2 chats) | P6 `0-200k` reqs / $ | P6 `200-400k` reqs / $ | Total prompt tokens | Total cache writes | Total API-eq $ | Summary $ (included) |
|---|---:|---:|---:|---:|---:|---:|---:|
| 850 k (pre-#1930 / off) | 0 | 5 / $3.9893 | 2 / $0.4777 | 1,184,354 | 540,710 | $4.4670 | $0.0000 |
| 200 k (`main` `CompactReserve`) | 1 | 8 / $5.6928 | 0 / $0.0000 | 1,041,393 | 700,908 | $5.6928 | $1.1622 |
| 150 k (API default) | 2 | 9 / $3.9748 | 0 / $0.0000 | 798,329 | 486,264 | $3.9748 | $1.5750 |

  Note: while finding 6 (uncached summary request) is still open, each compaction summary writes its input to the 1 h
  cache at $8/M ($1.16–$1.58 above), so a mid-loop compaction on a short remaining tail (200 k row) can cost more than
  not compacting, whereas compacting before a longer tail (150 k row) or with uncached summaries ($4/M) cuts total
  dollars.
- **Live Opus 5.5 Bot eval (deferred to coordinator after merge).** Estimated spend for 10 cases × 2 samples at 200 k
  and 150 k is ~$20–$25 API-equivalent. Per coordinator direction (`qst_gbrbarbobyftbdf2vt4pncy2r4`, 2026-12-10), this
  worker did not read a vault gateway key; the coordinator runs the live 200 k vs 150 k comparison after merge:
  `HYPOMNEMA_GATEWAY_URL=... HYPOMNEMA_GATEWAY_KEY=... go test ./evals/bot -run TestLive -count=1 -timeout 3h -args -live -model claude-subscription/claude-opus-5-5 -compact-trigger 200000 -label compact-200k`
  and `-compact-trigger 150000 -label compact-150k -baseline <200k-report.json>`.

### 4, 9, 10. Smaller lines

- **Thrown-away work (M, P8).** Canceled implementer Tasks: 191 Dispatches, $515. Rate-limited Dispatches: 269,
  $351. Of these, 129 were followed by a new conversation on another model ($146 spent before), and 123 resumed the
  same conversation. Dispatches that failed in the worker (`worker_error`): 124, $170. Dispatches lost with their node
  or lease (`lost`): 12, $10. Failed starts (`start_failed`): 46, $0. No fix is proposed.
- **Failed requests with tokens (M, P9).** client_gone $35.74, truncated $16.64, upstream_error $2.22 in 14 days.
- **First request of a new worker (M, P3).** 839 Opus Dispatch conversations wrote their first request cold, 80.0 M
  tokens, $639 in 14 days. Issue #2498 already ranks the cuts of its text.

## Checked and fine, or not measured (with the reason)

- **1-hour cache TTL instead of 5 minutes.** On implementer Opus, 68,609 requests followed a gap under 5 minutes, and
  965 a gap of 5 to 60 minutes; those 965 carried 246 M prompt tokens. With 5-minute writes, the 280 M tokens written
  would save $3 a million ($842). The 965 would then be rewritten cold at $5 a million instead of read at $0.20
  (+$1,180). Net, about $340 worse in 14 days, so the 1-hour TTL (`claude/cache.go:16-20`, issue #397) is right. Bots
  have 896 such gaps (286 M): the same holds.
- **Cache hit rate.** 97.1 % of Claude prompt tokens and 95.7 % of Codex prompt tokens are read from the cache.
- **Gateway retries.** 1,060 rows have `attempts > 1`; their earlier attempts were refusals before any token. A
  `moved_on_reason` appears on 7 rows; the column exists since 2026-12-03 (migration `00232`), so it covers only the
  last 7 days. A fallback chain re-sending a long prompt is not seen.
- **Batch API.** Not available on subscription plans.
- **Model changes inside a conversation (row 6).** 0 Opus cold rewrites followed a request on another model in the
  same chat or Dispatch (P3).
- **Tasks redone after a node or lease loss (row 4).** 12 `lost` Dispatches, $10 in 14 days (finding 10).
- **Duplicate Bot wakes (row 4).** Not measured: a gateway row carries no wake id, and telling two wakes for one
  event apart needs reading `chat_messages` per chat, left for its own question.
- **Tool results kept whole, tool schemas, context editing (row 5).** Not measured here: the gateway keeps no request
  bodies, so a result's or a schema's share of a prompt cannot be read from `gateway_usage`. The tool schemas are in
  the starting-cost note (Claude Code's tools 9,200 tokens, a Bot's 3,454) and are cache reads after the first
  request. Server-side clearing and pi's pruning are #2519's fixes 1–3, carried by #2528 and its follow-ups.
- **Reasoning lost on other routes (row 6).** The agy fallback is open issue #2537. The Interactions route of #2533
  merged on 2026-12-10, after the window: no traffic to measure.

## Verdicts on existing issues

- **#1753 (a client lost at the last frame resets the account back-off): close it, no change.** On
  claude-subscription in 14 days (P10): 50 `client_gone` rows. 19 had a 200 status and 299 output tokens among them,
  so the client left early, not at the last frame. 1 followed a failure of the same account within 10 minutes. The
  case the issue describes was seen at most once in two weeks, and it would only reset a back-off that the next
  failure sets again. CLIProxyAPI is stricter: after a terminal frame, a cancel records success only when the
  downstream acknowledged delivery (`coreusage.WaitStreamDelivery`, `sdk/cliproxy/auth/conductor_stream.go:417-430` at
  `8aaf875`), while the gateway's `served()` runs once the stream has finished, even on a failed write
  (`modelgateway/translated.go:188-207`). The data does not justify the change.
- **#22 (budget per Run): update with the data.** Worker cost per Run (P11), 495 Runs: median $4.9, 90th percentile
  $40.5, 99th $170.2, largest $327.8. The proposed default of $20 would have gated 118 Runs (24 %), which hold $6,077
  (76 %) of worker spend. A default near the 99th percentile would gate about 5 Runs in two weeks. LiteLLM checks a
  budget before each request (`litellm/proxy/auth/auth_checks.py:874, 935-944`).
- **#352 (limits per key): update.** Per-key RPM, TPM and token quota exist since #2050 (`key_limits.go:14-29, 262`),
  but none of the 25 live keys on zm sets one. The owner's external keys spent about $153 in 14 days with no limit
  (em-tuan $57, memoryos-staging $55, beyondpilot-production $21, dong-api $20). A budget per period in dollars is
  still missing. new-api gives a token a remaining quota (`model/token.go:23, 245` at `7572c75`).
- **#2522 (token-class edge cases): update.** Case 1 (P13): 0 of the 3,213 Dispatches with a model and gateway rows
  in the window have no row whose `upstream_model` is in the Dispatch's model, so the filter missed none. Case 2 (more
  1-hour writes than writes) has 0 rows in the window. Both fixes are still right, but neither fixes anything seen.

## Where each finding goes

| Finding | Issue |
|---|---|
| 1. Warm conversations moved between accounts | New issue (gateway, `subscription/rank.go`) |
| 2. Review rounds past the limit | New issue (orchestration and the coordinator's review rule), a lead to check first |
| 3. Bot prompts rewritten within a tool loop | New issue, `measure` (gateway log of the changed block) |
| 4. Failed requests | None |
| 5. Idle compaction not running | New issue (coordinator), small, or a comment on #1928 |
| 6. Summary written to the 1-hour cache | New issue (gateway + `pi-compaction.mts`), small |
| 7. Effort of Opus implementers | #2498 update |
| 8. Contexts near the window | New issue, `measure`, linked to #945 and #2498 |
| 9 | #2498 |
| 10 | None |
| 11 | #2528 |
| Verdicts | #1753 close; #22, #352, #2522 updates |

## Queries

Run on zm with `python3`, read-only. The code is what ran, condensed; the tallies it prints are the tables above.

```python
import sqlite3, collections, datetime, re, statistics
c = sqlite3.connect("file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro", uri=True)
ms = lambda s: int(datetime.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000)
now = ms("2026-12-10T04:32:00Z"); since = now - 14 * 86400 * 1000
IDLE_LIVE = ms("2026-12-04T08:47:56Z")  # v0.9.165 started on zm
REV_LIVE = ms("2026-12-07T05:54:10Z")   # v0.9.182 started on zm
OPUS = "claude-opus-5-5"
def usd(cw, cw1h): return (cw1h * 8 + (cw - cw1h) * 5) / 1e6

# P1: profile by provider and source.
for r in c.execute("""select provider, source, count(*), sum(prompt_tokens), sum(cached_tokens),
    sum(cache_write_tokens), sum(cache_write_1h_tokens), sum(completion_tokens), sum(coalesce(cost_micros,0))/1e6
    from gateway_usage where created_at > ? group by 1, 2 order by 9 desc""", (since,)): print(r)

# P2: by class (worker role, Bot, other key), provider and model.
CLS = """case when k.dispatch_id is not null then 'worker:'||coalesce(t.profile,'?')
              when k.bot_id is not null then 'bot:'||coalesce(b.name,k.bot_id) else 'other:'||k.name end"""
JOIN = """from gateway_usage u left join gateway_keys k on k.id = u.key_id left join dispatches d on d.id = k.dispatch_id
          left join tasks t on t.id = d.task_id left join bots b on b.id = k.bot_id"""
for r in c.execute(f"""select {CLS}, u.provider, u.upstream_model, count(*), sum(u.prompt_tokens),
    sum(u.cache_write_tokens), sum(coalesce(u.cost_micros,0))/1e6 {JOIN} where u.created_at > ?
    group by 1, 2, 3 order by 7 desc limit 40""", (since,)): print(r)

# P3: cold Opus writes by cause, per conversation (a Bot's chat across its keys, a worker's Dispatch). Every Claude
# row is read so a conversation's previous request is known; only Opus rows are classified.
def cold(cond, bots):
    rows = c.execute(f"""select coalesce(k.chat_id, k.deleted_chat_id, k.dispatch_id), u.key_id,
        u.created_at - u.duration_ms, u.created_at, u.prompt_tokens, u.cache_write_tokens,
        coalesce(u.cache_write_1h_tokens,0), u.account_id, u.upstream_model, u.cached_tokens
        from gateway_usage u join gateway_keys k on k.id = u.key_id where u.created_at > ? and u.created_at <= ? and {cond}
        and u.provider = 'claude-subscription' and u.outcome = 'ok' and u.prompt_tokens > 0 order by 1, 3""",
        (since - 2 * 86400e3, now)).fetchall()
    last, out = {}, []
    for i, (own, key, st, end, p, cw, cw1h, acc, m, cr) in enumerate(rows):
        pv = last.get(own); last[own] = (end, acc, p, key, m)
        if st < since or m != OPUS or p < 20000: continue
        nx = rows[i + 1] if i + 1 < len(rows) and rows[i + 1][0] == own else None
        summ = bots and nx is not None and nx[4] < 0.4 * p
        if cw <= 0.5 * p: continue
        if pv is None: why = "new conversation"
        elif st - pv[0] >= 3600e3: why = "idle > 1h"
        elif pv[4] != m: why = "model changed"
        elif pv[1] != acc: why = "account changed" + (" (new key)" if pv[3] != key else "")
        elif summ: why = "compaction summary request"
        elif p < 0.6 * pv[2]: why = "after compaction or prune"
        else: why = "prefix changed"
        out.append(dict(why=why, own=own, st=st, p=p, cw=cw, cw1h=cw1h, acc=acc, key=key, pv=pv, cr=cr, summ=summ))
    return out
B, W = cold("k.bot_id is not null", True), cold("k.dispatch_id is not null", False)
for out in (B, W):
    n, w, d = collections.Counter(), collections.Counter(), collections.Counter()
    for r in out: n[r["why"]] += 1; w[r["why"]] += r["cw"]; d[r["why"]] += usd(r["cw"], r["cw1h"])
    for k in n: print(k, n[k], round(w[k] / 1e6, 1), "M", round(d[k]), "$")

# F5: every cold Bot request followed by a much smaller prompt, whatever came before it; saving at $4 uncached.
sm = [r for r in B if r["summ"]]
print(len(sm), sum(r["cw"] for r in sm), sum(usd(r["cw"], r["cw1h"]) for r in sm),
      sum(r["cw1h"] * 4 + (r["cw"] - r["cw1h"]) * 1 for r in sm) / 1e6)

# P4: account moves. Restart: a server start between the two requests. Failure: a non-ok row of the old account in
# the 10 minutes before. Reading: the old account's latest limits reading in the 3 hours before, its highest window.
starts = [ms(re.search(r"time=(\S+)", l).group(1)) for l in open("/home/dat/hypomnema-cp/serve.log", errors="replace")
          if "event=platform.server.started" in l]
first_read = c.execute("select min(read_at) from subscription_limit_readings").fetchone()[0]
for r in [r for r in B + W if r["why"].startswith("account changed")]:
    old, st = r["pv"][1], r["st"]
    failed = c.execute("""select count(*) from gateway_usage where account_id = ? and created_at between ? and ?
        and outcome != 'ok'""", (old, st - 600e3, st)).fetchone()[0] > 0
    t = c.execute("""select max(read_at) from subscription_limit_readings where account_id = ? and read_at between ? and ?""",
                  (old, st - 3 * 3600e3, st)).fetchone()[0]
    used = t and c.execute("""select max(used_percent) from subscription_limit_readings where account_id = ? and read_at = ?""",
                           (old, t)).fetchone()[0]
    restart = any(r["pv"][0] < s < st for s in starts)
    no_readings_yet = used is None and st < first_read + 3 * 3600e3
    # tally (failed, restart, used bucket, no_readings_yet) with r["cw"] and usd(r["cw"], r["cw1h"])

# P4b: prefix changed. Cache read before the rewrite, and whether it started before the previous request ended.
for out in (B, W):
    pc = [r for r in out if r["why"] == "prefix changed"]
    print(len(pc), statistics.quantiles([r["cr"] for r in pc], n=10), sum(r["st"] < r["pv"][0] for r in pc))

# P5: idle Bot rewrites after idle compaction went live, covered by an idle_compact line 15 min before to 1 min after.
log = collections.defaultdict(list)
for line in open("/home/dat/hypomnema-cp/serve.log", errors="replace"):
    if "event=coordinator.idle_compact" in line:
        log[re.search(r"chat_id=(\S+)", line).group(1)].append(ms(re.search(r"time=(\S+)", line).group(1)))
idle = [r for r in B if r["why"] == "idle > 1h" and r["st"] >= IDLE_LIVE]
big = [r for r in idle if r["p"] > 80000]
uncovered = [r for r in big if not any(r["st"] - 900e3 <= t <= r["st"] + 60e3 for t in log.get(r["own"], []))]

# P7: reviews that follow an incorrect verdict at round 3 or later, after the hold went live; hold items before them.
pr_v = collections.defaultdict(list)
for t, pr, v, at in c.execute("""select task_id, pull_request, verdict, created_at from review_verdicts
        where verdict != 'blocked' order by created_at"""): pr_v[pr].append((at, t, v))
for pr, vs in pr_v.items():
    for i, (at, t, v) in enumerate(vs):
        if i >= 3 and REV_LIVE <= at <= now and vs[i - 1][2] == "incorrect":
            holds = c.execute("""select t.state, t.closed_how, t.closed_at from review_stall_todos s join todos t
                on t.id = s.todo_id where s.pull_request = ? and t.created_at < ?""", (pr, at)).fetchall()
            spec = c.execute("select substr(spec, 1, 90) from tasks where id = ?", (t,)).fetchone()[0]
            print(pr, i + 1, "".join(x[2][0] for x in vs[:i + 1]), holds, spec)

# P12: implementer cost per Dispatch by model and effort.
dcost = dict(c.execute("""select k.dispatch_id, sum(coalesce(u.cost_micros,0))/1e6 from gateway_usage u join gateway_keys k
    on k.id = u.key_id where k.dispatch_id is not null and u.created_at > ? and u.created_at <= ? group by 1""", (since, now)))
for m, e, n, ok, ds in c.execute("""select d.model, coalesce(d.effort, '-'), count(*), sum(d.status = 'succeeded'),
    group_concat(d.id) from dispatches d join tasks t on t.id = d.task_id where t.profile = 'implementer'
    and d.created_at > ? and d.created_at <= ? group by 1, 2 having count(*) >= 30""", (since, now)):
    cs = [dcost.get(d, 0) for d in ds.split(",")]
    print(m, e, n, ok, statistics.median(cs), statistics.mean(cs), sum(cs))

# P13 (#2522 case 1): Dispatches whose gateway rows never match the Dispatch's model by upstream_model.
print(c.execute("""select count(*) from dispatches d where d.created_at > ? and d.created_at <= ? and coalesce(d.model,'') != ''
    and exists (select 1 from gateway_keys k join gateway_usage u on u.key_id = k.id where k.dispatch_id = d.id)
    and not exists (select 1 from gateway_keys k join gateway_usage u on u.key_id = k.id where k.dispatch_id = d.id
        and u.upstream_model != '' and instr(d.model, u.upstream_model) > 0)""", (since, now)).fetchone())
```

- **P6 (size).** Opus `ok` rows of implementer and Bot keys, bucketed by `prompt_tokens`, summing `cost_micros`.
  Per-Dispatch peak: `max(prompt_tokens)` by `dispatch_id`.
- **P8 (thrown away).** `dispatches.status`, `failure_class`, then the next Dispatch of the Task (`conversation_id`,
  `model`, `fallback_for`), with each Dispatch's `cost_micros` summed through `gateway_keys.dispatch_id`.
- **P9 (failures).** `outcome != 'ok'` grouped by provider and outcome, with tokens and `cost_micros`.
- **P10 (#1753).** `client_gone` rows by provider, stream and status. For each, a non-ok, non-`client_gone` row of the
  same `account_id` in the 10 minutes before.
- **P11 (#22).** `cost_micros` summed by `tasks.run_id` through the Dispatch's keys.

`cooling_code` is set on almost every Claude row, `ok` ones included (105,687 of them in the window), so it is not a
failure signal; P4 counts only non-ok rows.
