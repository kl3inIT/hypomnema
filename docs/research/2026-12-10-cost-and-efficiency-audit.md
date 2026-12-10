# Cost and efficiency audit of model use on real traffic (2026-12-10)

Issue #2539, part of #945. Method: the `claude-api` skill's `cost-optimize` workflow
(anthropics/skills `skills/claude-api/shared/cost-optimization.md` at `c82f95b`) and, where a finding is a harness
setting, `harness-audit.md` groups H1-H4 at the same commit. Every figure is from zm's control plane database, read
only (`file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro`, SELECT only), and `serve.log`, read with grep, at
control plane v0.9.191. The window is the 14 days from 2026-11-26 04:32 to 2026-12-10 04:32 UTC. Weekly figures are
the 14-day figure halved. Nothing in the product was changed, and no issue was filed or edited.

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

Where Opus cache writes are cold (query P3: a request that writes more than half of a prompt of at least 20 k
tokens), by cause, 14 days, at $8 a million:

| Cause | Bots: requests, tokens, $ | Workers: requests, tokens, $ |
|---|---|---|
| Account changed within the hour, same key | 149, 60.7 M, 485 | 414, 88.2 M, 699 |
| Account changed within the hour, new key of the same chat (a new pi process) | 82, 31.6 M, 252 | – |
| Idle over an hour (TTL expired) | 186, 55.8 M, 446 | 5, 1.0 M, 7 |
| New conversation (first request) | 589, 10.7 M, 85 | 1,033, 86.0 M, 673 |
| Compaction summary request (the next prompt is under 40 % of it) | 37, 11.4 M, 91 | 5, 0.6 M, 5 |
| Same account within the hour, prefix changed | 194, 17.2 M, 137 | 307, 8.5 M, 71 |
| After a compaction or prune | 35, 2.1 M, 17 | 81, 2.2 M, 21 |

The rest of the writes (about $1,400) are warm loops writing each turn's new part, which is how caching is meant to
work (`cost-optimization.md` § 2.1, "roughly one turn's worth").

## Ranked findings

Ranked by API-equivalent dollars a week, free wins before trade-offs at equal size.

| # | Finding | $ a week (API-eq.) | Runtimes, models | Evidence | Reference | Fix | Issue |
|---|---|---|---|---|---|---|---|
| 1 | Conversations moved to another Claude account while their cache is warm, each move a cold rewrite of the whole context | **≈ 718** (Bots 369, workers 350) | Claude Code workers and pi Bots, Opus 5.5 (also Sonnet 5.5, Fable 5.2) | P3, P4 | CLIProxyAPI, omp, LiteLLM, OpenRouter | Keep a warm conversation on its account unless it fails; persist pins; key a Bot's session by its chat | New |
| 2 | Bot chats idle over an hour are rewritten cold although idle compaction exists: it ran 30 times, while 123 such rewrites over 80 k tokens had none | ≈ 223 (ceiling; less the summary's own cost) | pi Bots, Opus 5.5 | P3, P5 | Hermes, OpenClaw (as `idlecompact.go` cites) | Find why `maybeIdleCompact` did not run, then fix | New |
| 3 | Bot main chats and Claude Code workers run up to 85 %–97 % of a 1 M window; 58 % of Bot Opus dollars are in requests over 400 k tokens | ceiling ≈ 450 (trade-off) | pi Bots, Claude Code implementers, Opus 5.5 | P6 | API default compaction trigger 150 k; Codex peaks at 284 k here | `measure`: compactions per task and cost per completed task at a lower trigger, on the Bot eval | New (measure) |
| 4 | The review round limit lets more rounds through: 15 pull requests got 4 or 5 incorrect verdicts against a limit of 3 | ≤ 300 (fix rounds 4 and later, upper bound) | all worker runtimes | P7 | Codex `MAX_REVIEW_ATTEMPTS = 3`, oh-my-opencode `MAX_REPAIR_ROUNDS = 3` (`docs/role-routing.md:265`) | Check why `reviewLimitReached` did not hold, then fix | New (lead) |
| 5 | pi's compaction summary request is written to the 1-hour cache by the gateway and never read | ≈ 48 | pi Bots, Opus 5.5 | P3 | pi sends its summary uncached (`pi-compaction.mts:31-33`); OpenRouter "Disabling prompt caching" for one-off prompts | Let the summary request go without the gateway's breakpoints: $4 instead of $8 a million | New (small) |
| 6 | Work thrown away: canceled implementer Tasks; rate-limited Dispatches restarted as a new conversation on the fallback model | 258 + 73 (not all waste) | all | P8 | – | None proposed: cancels are decisions, and a fallback to another runtime cannot continue the conversation | None |
| 7 | Requests that spent tokens and failed (client gone, truncated, upstream error) | ≈ 27 | Codex, Claude, OpenCode Go | P9 | CLIProxyAPI `conductor_stream.go:403-429` | None: small | None |
| 8 | Each new worker writes its first request cold (median ≈ 19.4 k tokens written) | 336 | Claude Code workers | P3, starting-cost note | – | Already in #2498's cuts (the memory block, the repository's `AGENTS.md`) | #2498 |
| 9 | Bots on the chat route lose all earlier Claude thinking | $0 direct; quality | pi Bots, Opus 5.5 | `2026-12-09-pi-history-edits-and-reasoning.md` | – | PR for #2528 | #2528 |
| – | Requests refused with no free account (no tokens spent): 4,047, of them OpenCode Free 746 of 2,102 | $0; latency | OpenCode Go and Free, Codex | P9 | – | None | None |

### 1. Warm conversations moved between Claude accounts

**What the data shows (M).** Within one key, 563 Opus requests on a new account rewrote at least half their prompt
within the hour, 148.9 M tokens, $1,184 in 14 days; 82 more were a Bot's new pi key moving its chat to another account
within the hour, 31.6 M tokens, $252. Single moves wrote up to 305 k tokens ($2.44). Counting every key class
within one key (P4), only 38 of 610 cold moves followed any failure of the old account (a non-ok row or a cooling
code) in the 10 minutes before. 141 worker moves went back to an account the same key had used before. Two views of
the same moves; they overlap:

| P4 view | Moves | Tokens rewritten |
|---|---|---|
| A control plane restart between the two requests (59 restarts in the window, `platform.server.started`) | 85 | 16.7 M |
| Old account's latest limits reading: in reserve (highest window 90 %–99 % used) | 216 | 52.0 M |
| … a window used up (100 %) | 32 | 12.8 M |
| … below 90 % | 129 | 32.7 M |
| … no reading in the 3 hours before | 237 | 53.2 M |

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
  the marked prefix, for 5 minutes or an hour by the breakpoint's TTL (`litellm/router_utils/prompt_caching_cache.py:23-24, 140-141`).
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
- (d) Find the cause of the moves below 90 % or with no reading (366). Log the reason with the account choice; no reference logs this,
  so it is a measurement aid only.

Ceiling: the 645 cold moves, $1,436 in 14 days, less the share (c) still makes at a used-up window ($102).

### 2. Idle Bot chats rewritten cold without idle compaction

**Data (M).** 186 Bot requests followed more than an hour of idle and rewrote their prompt cold: 55.8 M tokens,
$446. In 123 of them the prompt was over 80 k tokens (53.7 M), the case `idlecompact.go` exists for (more than an hour
idle and more than 80,000 context tokens, `coordinator/idlecompact.go:12-18, 34-36`), and no
`coordinator.idle_compact` line was logged for the chat in the 15 minutes before. Idle compaction was logged 30 times
in the window (P5). Where it ran, the next requests wrote little (8 rewrites, 0.8 M).

**Why (read in code, cause not yet found).** `maybeIdleCompact` runs only from the supervisor's send path, and only
when pi is not working (`coordinator.go:458-463`). It reads the size from `ChatIdleState`. Which condition skipped the
123 is not known. Candidates: a wake through another path, a stale `context_tokens`, or a pi still marked working.

**Fix.** An issue to find the condition with this query and the chat's log, then fix it. The ceiling is $223 a week,
less the summary request each compaction makes (finding 5).

### 3. Contexts run near the 1 M window (trade-off)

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

### 4. Review rounds past the limit

**Data (M, P7).** 486 pull requests were reviewed in the window. Rounds per pull request: 252 had 1, 114 had 2, 75 had
3, 27 had 4, 10 had 5, 7 had 6 and 1 had 7. Of the 44 with 4 or more review Tasks, 15 had 4 or 5 `incorrect`
verdicts. The limit is 3 rounds (`review.md:168`; `reviewLimitReached`, `orchestration/reviewstart.go:412`). Costs:
reviewer Tasks in round 4 and later, $53; implementer follow-ups 4th and later, $539. A follow-up's ordinal is not its
review round, so this is an upper bound.

**Fix.** An issue to check why `reviewLimitReached` let those rounds through: an owner's answer, a new review after a
push, or a bug. It may be intended; that is not known.

### 5. The compaction summary is written to the 1-hour cache

**Data (M, P3).** 37 Bot requests whose next prompt was under 40 % of theirs: pi's summary request
(`pi-compaction.mts`). They wrote 11.4 M tokens cold to the 1-hour cache, $91, averaging about 390 k tokens each.
Nothing reads them: the next request starts from the summary.

**Why.** The gateway marks breakpoints on every chat request: system, last tool and last message, each kept an hour
(`claude/cache.go:22-32, 211-275`). The summary is one user message with the serialized conversation, sent "no prompt
cache, as pi" (`pi-compaction.mts` header).

**Fix.** Let a chat request opt out of the gateway's breakpoints, and send the summary request that way. It is then
billed at $4 a million instead of $8. From pi's own uncached summary and OpenRouter's explicit no-cache mode for a
one-off prompt.

### 6–8. Smaller lines

- **Thrown-away work (M, P8).** Canceled implementer Tasks: 191 Dispatches, $515. Rate-limited Dispatches: 269,
  $351. Of these, 129 were followed by a new conversation on another model ($146 spent before), and 123 resumed the
  same conversation. No fix is proposed.
- **Failed requests with tokens (M, P9).** client_gone $35.74, truncated $16.64, upstream_error $2.22 in 14 days.
- **First request of a new worker (M).** $673 in 14 days in cold writes. Issue #2498 already ranks the cuts of its
  text.

## Checked and fine (levers skipped, with numbers)

- **1-hour cache TTL instead of 5 minutes.** On implementer Opus, 68,609 requests followed a gap under 5 minutes, and
  965 a gap of 5 to 60 minutes; those 965 carried 246 M prompt tokens. With 5-minute writes, the 280 M tokens written
  would save $3 a million ($842). The 965 would then be rewritten cold at $5 a million instead of read at $0.20
  (+$1,180). Net, about $340 worse in 14 days, so the 1-hour TTL (`claude/cache.go:16-20`, issue #397) is right. Bots
  have 896 such gaps (286 M): the same holds.
- **Cache hit rate.** 97.1 % of Claude prompt tokens and 95.7 % of Codex prompt tokens are read from the cache.
- **Gateway retries.** 1,060 rows have `attempts > 1`; their earlier attempts were refusals before any token. A
  `moved_on_reason` appears on 7 rows. A fallback chain re-sending a long prompt is not seen.
- **Batch API.** Not available on subscription plans.

## Verdicts on existing issues

- **#1753 (a client lost at the last frame resets the account back-off): close it, no change.** On
  claude-subscription in 14 days (P10): 50 `client_gone` rows. 19 had a 200 status and 299 output tokens among them,
  so the client left early, not at the last frame. 1 followed a failure of the same account within 10 minutes. The
  case the issue describes was seen at most once in two weeks, and it would only reset a back-off that the next
  failure sets again. CLIProxyAPI records success the same way, after the completed chunks while the context is alive
  (`sdk/cliproxy/auth/conductor_stream.go:403-429` at `8aaf875`).
- **#22 (budget per Run): update with the data.** Worker cost per Run (P11), 495 Runs: median $4.9, 90th percentile
  $40.5, 99th $170.2, largest $327.8. The proposed default of $20 would have gated 118 Runs (24 %), which hold $6,077
  (76 %) of worker spend. A default near the 99th percentile would gate about 5 Runs in two weeks. LiteLLM checks a
  budget before each request (`litellm/proxy/auth/auth_checks.py:874, 935-944`).
- **#352 (limits per key): update.** Per-key RPM, TPM and token quota exist since #2050 (`key_limits.go:14-29, 262`),
  but none of the 25 live keys on zm sets one. The owner's external keys spent about $153 in 14 days with no limit
  (em-tuan $57, memoryos-staging $55, beyondpilot-production $21, dong-api $20). A budget per period in dollars is
  still missing. new-api gives a token a remaining quota (`model/token.go:23, 245` at `7572c75`).
- **#2522 (token-class edge cases): update.** Case 2 (more 1-hour writes than writes) has 0 rows in the window; the
  clamp is still right, but it fixes nothing seen. Case 1 was not measured here.

## Where each finding goes

| Finding | Issue |
|---|---|
| 1. Warm conversations moved between accounts | New issue (gateway, `subscription/rank.go`) |
| 2. Idle compaction not running | New issue (coordinator) |
| 3. Contexts near the window | New issue, `measure`, linked to #945 and #2498 |
| 4. Review rounds past the limit | New issue (orchestration), a lead to check first |
| 5. Summary written to the 1-hour cache | New issue (gateway + `pi-compaction.mts`), small |
| 6, 7 | None |
| 8 | #2498 |
| 9 | #2528 |
| Verdicts | #1753 close; #22, #352, #2522 updates |

## Queries

Run on zm with `python3 - <<'EOF' … EOF`. Read-only. Each opens the database as below.

```python
import sqlite3, collections, bisect, datetime, re
c = sqlite3.connect("file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro", uri=True)
now = c.execute("select max(created_at) from gateway_usage").fetchone()[0]
since = now - 14 * 86400 * 1000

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

# P3: cold Claude writes by cause, per conversation (a Bot's chat across its keys, a worker's Dispatch).
def cold_causes(cond):
    rows = c.execute(f"""select coalesce(k.chat_id, k.deleted_chat_id, k.dispatch_id), u.key_id,
        u.created_at - u.duration_ms, u.created_at, u.prompt_tokens, u.cache_write_tokens, u.account_id, u.upstream_model
        from gateway_usage u join gateway_keys k on k.id = u.key_id where u.created_at > ? and {cond}
        and u.provider = 'claude-subscription' and u.outcome = 'ok' and u.prompt_tokens > 0 order by 1, 3""",
        (since - 2 * 86400e3,)).fetchall()
    last, n, w = {}, collections.Counter(), collections.Counter()
    for i, (own, key, st, end, p, cw, acc, m) in enumerate(rows):
        pv = last.get(own); last[own] = (end, acc, p, key, m)
        if st < since or cw <= 0.5 * p or p < 20000: continue
        nx = rows[i + 1] if i + 1 < len(rows) and rows[i + 1][0] == own else None
        if nx and nx[4] < 0.4 * p: why = "compaction summary request"
        elif pv is None: why = "new conversation"
        elif st - pv[0] >= 3600e3: why = "idle > 1h"
        elif pv[1] != acc: why = "account changed" + (" (new key)" if pv[3] != key else "")
        elif pv[4] != m: why = "model changed"
        elif p < 0.6 * pv[2]: why = "after compaction or prune"
        else: why = "prefix changed"
        n[why] += 1; w[why] += cw
    for k in n: print(k, n[k], round(w[k] / 1e6, 1), "M")
cold_causes("k.bot_id is not null"); cold_causes("k.dispatch_id is not null")
```

- **P4 (account moves).** For each key's Claude rows in order, a move is a request whose `account_id` differs from
  the one before.
  - Restart: a `platform.server.started` line of `serve.log` between the two requests.
  - Failure: a non-ok row or a `cooling_code` of the old account in the 10 minutes before.
  - Reserve: the old account's latest `subscription_limit_readings` row in the 3 hours before the move, its highest
    window used, at 90 % or more.
- **P5 (idle compaction).** `coordinator.idle_compact` lines of `serve.log` per `chat_id`. A request counts as
  covered when such a line falls within 15 minutes before it and 1 minute after; the requests checked are those after
  more than an hour of idle with a cold write.
- **P6 (size).** Opus `ok` rows of implementer and Bot keys, bucketed by `prompt_tokens`, summing `cost_micros`.
  Per-Dispatch peak: `max(prompt_tokens)` by `dispatch_id`.
- **P7 (rounds).** Reviewer Tasks in the window, grouped by the pull request URL in `tasks.spec`. Verdicts come from
  `review_verdicts.verdict` by `task_id`. Follow-ups are `dispatches.follow_up_id` rows by Task, in order.
- **P8 (thrown away).** `dispatches.status`, `failure_class`, then the next Dispatch of the Task (`conversation_id`,
  `model`, `fallback_for`), with each Dispatch's `cost_micros` summed through `gateway_keys.dispatch_id`.
- **P9 (failures).** `outcome != 'ok'` grouped by provider and outcome, with tokens and `cost_micros`.
- **P10 (#1753).** `client_gone` rows by provider, stream and status. For each, a non-ok, non-`client_gone` row of the
  same `account_id` in the 10 minutes before.
- **P11 (#22).** `cost_micros` summed by `tasks.run_id` through the Dispatch's keys.
