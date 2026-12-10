# Runtime speed, efficiency and quality audit on real traffic (2026-12-10)

Issue #2553, part 2 of #2539 (part 1: [2026-12-10-cost-and-efficiency-audit.md](2026-12-10-cost-and-efficiency-audit.md)).
The method and window match part 1. Every figure comes from zm's control plane database, read only
(`file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro`, SELECT only), and from greps of `serve.log`. The window is the
14 days from 2026-11-26 04:32 to 2026-12-10 04:32 UTC. Dollars are API-equivalent (`gateway_usage.cost_micros`, or the
price book `prices/prices.json` where a query prices tokens itself): they rank the findings, they are not a bill. A
weekly figure is the 14-day figure halved. Where a fix went live inside the window, the figure counts only the days after
it started on zm (`platform.server.started` in `serve.log`, and `git merge-base --is-ancestor` against the release
tags). Nothing was changed on zm, and no issue was filed or edited.

**Replays: none.** No request that spends money or quota was sent. Replay spend: **$0, 0 tokens, 0 quota**.

Lessons carried over from part 1's reviews:
- `cooling_code` is set on successful Claude rows, so it is not a failure signal. Failures here are `outcome != 'ok'`.
- A native agy row (`source = 'worker'`) covers one Dispatch turn, not one request. It is never compared per request
  with the other runtimes (see question 2 for how it is split).

Changes inside the window that the findings depend on:
- **#1972**: the agy bridge stopped replaying tool results by name. It is in v0.9.169, which started on 2026-12-04 at
  17:13 UTC (merge `3c84d7308`).
- **#1947**: a chain entry is left after a streak of rate limits (`entryRateLimitExhausted`). It is in v0.9.165, which
  started on 2026-12-04 at 08:47 UTC (commit `ab7d283ea`).
- **#2118**: native agy turns are recorded as `source = 'worker'` rows from 2026-12-05. Native Dispatches before that
  carry no tokens.
- **#2317**: one agy session per conversation, sending only the new messages. It is in v0.9.183, which started on
  2026-12-08 at 01:59 UTC (commit `b3f4abe45`).
- **#2285**: agy refuses a prompt it would cut. It was merged on 2026-12-07.

## Ranked findings

Free wins come first, then trade-offs, each ranked by its saving a week, then by harm. Time is Task or request time
saved a week.

| # | Finding | Kind | Saving a week | Runtimes, models | Evidence | Reference | Fix | Issue |
|---|---|---|---|---|---|---|---|---|
| 1 | Codex conversations move to another account with no failure behind the move. The cache read is lost on 39 % of these moves | free win | ≈ $12; no time | codex, GPT-6.2 Sol (workers) | Q3, Q3b | CLIProxyAPI moves a session's account only on an error (`sdk/cliproxy/auth/selector.go:1568-1581` at `8aaf875`) | The same pin fix as Claude's, applied to the `codex` runtime too | #2547 (widen it to Codex) |
| 2 | Workers poll CI or a status with more than two calls, although the worker rules say "one command that blocks" | free win (prompt) | ≤ $22 (upper bound); no time, the wait is CI's | all worker runtimes | Q2c | Worker rule `internal/node/runner/prompt.go:68-71` (t3code, pstack, as cited there) | None in code; data for the prompt audit | #2498 (data) |
| 3 | On PRs by the same authors, reviewers disagree 3×: the Codex reviewer says `incorrect` on 64 %, DeepSeek on 18 %, agy Neon High on 27 % and Opus on 19 % | trade-off, needs an eval | **≤ $254** if a $0.08 reviewer were as good. The other way: DeepSeek reviews take 21 min against Codex's 9 (≈ +78 h of Task time a week) | codex GPT-6.2 Sol, omp DeepSeek v4.1 Flash, agy Gemini 4 Neon High, claude Opus 5.5 (reviewers) | Q6b, Q6d, Q6g, Q2d | No reference measures reviewer agreement; the eval method is Anthropic's eval audit, as `evals/README.md` cites | `measure`: run `evals/reviewer` on each reviewer model, with more correct controls, so that false `incorrect` verdicts count | #945 (with #2516) |
| 4 | A narrow implementer Task on native agy Gemini 4 Neon Medium has the same verdict rates as one on Opus under the same reviewer. It is cheaper and faster | trade-off, needs an eval | ≤ $230 (mean-based, confounded: the coordinator chooses which Tasks go where) | agy Neon Medium vs claude Opus 5.5 (implementers, `narrow`) | Q6d, Q2d | oh-my-opencode sends its cheaper categories to cheaper models (`docs/guide/agent-model-matching.md`, as part 1 cites) | `measure`: run `evals/worker` on agy Neon Medium and Opus on the same cases | #2498 (route and effort per role) |
| 5 | omp reviewers wait for a free OpenCode Go account: 708 waits, p50 33 s | none proposed (capacity) | ≈ 3.6 h of request time | omp, OpenCode Go DeepSeek v4.1 Flash | Q4b | CLIProxyAPI waits for a cooldown inside the request, up to `maxRetryInterval` (`conductor_execution.go:725`) | None: the wait is the accounts' capacity | None |
| 6 | The first rate limit of a chain entry is waited out whatever its reset. Since #1947 this happened only on OpenCode Free reviewers, on 12-05 | lead | ≈ 0 now (16.6 h a week while the route ran) | omp, OpenCode Free | Q5, Q5b, Q5c | CLIProxyAPI does not wait when `Retry-After` exceeds `maxWait` (`conductor_selection.go:2082`, `conductor_home.go:370`) | None now: the route has had no Dispatch since 12-06. A new issue if it comes back on a paid route | None |
| 7 | omp on Antigravity: 51 Dispatches, none succeeded, all on 12-04 | history | 0 since the fix | omp, Gemini 4 Neon High | Q1-route | – | Fixed by #1972 | None (#1954 closed) |
| – | agy through the gateway reads 77 % of its prompt from cache | checked: traffic mix, not a fault | ≈ $43 at most (all uncached Antigravity tokens, $86 in 14 days) | agy gateway | Q1a, Q1b | Google's caching page; omp `antigravity-acp` | None | None (#2537 owns the Bot route) |
| – | Gateway timeouts (H3) | checked, `measure` | – | all | Q4d | harness-audit H3 | None: the cuts are rare | None |

### 1. Codex conversations moved between accounts

**Data (Q3, Q3b).** Codex keeps 95.9 % of its prompt in cache. In worker conversations, 378 requests within an hour of
the previous one ran on another account than that one, 15 of them across a restart. 148 of the 378 went cold: under
half of a prompt that had not shrunk was read from cache. They left 12.6 M tokens uncached, $24 at GPT-6.2 Sol's $2
input less its $0.10 cache read, in 14 days. Among Bots, 35 moves cost $11, 8 of them across a restart. Q3b looked for a failure behind each worker
move. For 344 of 378 moves, there was no failure of the old account in the 10 minutes before, and no failure of the
conversation's own previous request. 30 followed a failure of the old account (18 `truncated`, 10 `upstream_error`,
2 `client_gone`), and 4 followed a failure of the conversation's own request.

**Why (read in code).** Codex uses the same in-memory pins as Claude (`subscription/rank.go:190-204`). `warmFor` gives a
non-Claude runtime no warm window (`rank.go:38-44`), so a Codex pin never expires by time. It is still lost at a
restart, and dropped when the account goes into reserve while a sibling does not.

**Fix.** Widen #2547 (persist the pins; keep a warm conversation on its account unless that account fails) to the
`codex` runtime. Codex reports no cache writes, so a move costs the uncached read, not a rewrite: a small saving,
$12 a week.

### 2. Polling inside workers

**Data (Q2c).** A "poll" is a tool call that matches `gh pr checks`, `gh run view|list`, `glab ci`, a bare
`sleep N`, a task status call or `wait`. Counting the polls beyond a Dispatch's second, priced as one request that reads
the Dispatch's mean prompt from cache: Opus implementers 542 ($28), Codex reviewers 974 ($10), Opus reviewers 173 ($2),
Codex implementers 174 ($2). Together that is ≤ $44 in 14 days. It is an upper bound: the pattern also matches a few
`finish` calls whose evidence quotes a `gh` command. The time spent between polls is CI time, so ending the polls
would save no wall time. 44 Dispatches polled more than 10 times.

Real loops are rare. The share of calls repeating an identical non-poll call (same tool, same input) beyond its second
is at most 0.5 % on any route (Q2b, full inputs), under the node's loop guard (`runner/loop_guard.go`, #1989).

**Fix.** No code change. Hand the count to #2498 as data on how well workers follow the "one blocking command" rule.

### 3. Reviewers disagree on the same authors

**Data.** Verdicts by reviewer route, 14 days (Q6b): Codex GPT-6.2 Sol 660 (62 % `incorrect`), Opus 5.5 131 (16 %),
omp DeepSeek v4.1 Flash 124 (16 %), agy Neon High 104 (33 %), omp hy4-flash-free 33 (15 %).

The coordinator sends a PR to a reviewer of another vendor, so the totals are confounded by who wrote the PR. Holding
the author fixed (Q6d; author = the route of the implementer Task whose result first names the PR, followed back
through `continues`):

| Author → reviewer | Verdicts | `incorrect` |
|---|---|---|
| Opus 5.5 → Codex GPT-6.2 Sol | 296 | 64 % |
| Opus 5.5 → omp DeepSeek v4.1 Flash | 61 | 18 % |
| Opus 5.5 → agy Neon High | 48 | 27 % |
| Opus 5.5 → Opus 5.5 | 16 | 19 % |
| Opus 5.5 → omp hy4-flash-free | 21 | 14 % |
| Sonnet 5.5 → Codex | 40 | 62 % |
| Sonnet 5.5 → omp DeepSeek | 18 | 28 % |
| agy Neon Medium → Codex | 66 | 61 % |
| agy Neon Medium → Opus 5.5 | 30 | 17 % |
| agy Neon High → Codex | 28 | 54 % |
| Codex GPT-6.2 Sol → Opus 5.5 | 60 | 13 % |

Which reviewer is right is not in the rows. One signal (Q6g): after a Codex `incorrect`, the PR's next verdict came at a
new head in 349 of 354 cases, so the author changed something each time. Only 5 were re-reviewed at the same head. 178
of the new heads were found `incorrect` again. Findings with priorities (`review_findings`) exist only since
2026-12-09: 15 from Codex (8 P2, 7 P1), too few to grade.

Cost and time per reviewer Task (Q2d, `broad` / `narrow`): Codex $0.76 / $0.72 at a 9-minute p50; omp DeepSeek
$0.08 / $0.10 at 21-22 minutes; agy Neon High $1.53 / $1.62 at 8-11 minutes; Opus $1.28 / $1.44 at 9-13 minutes.
Native agy is the dearest reviewer per Task. It also reads more context per step: 117 k prompt tokens per step,
against Codex's 80 k and Opus's 59 k (Q2a).

**Ceiling.** If DeepSeek reviewed as well as Codex: (0.76 − 0.08) × 747 Codex reviewer Tasks / 2 ≈ $254 a week, plus the
fix rounds a stricter reviewer causes. If Codex is right and the others miss defects, the saving runs the other way.
Fewer fix rounds would be bought with bugs merged.

**Fix (`measure`).** `evals/reviewer` already reads each of the `reviewer` role's models at run time. It has 6 planted
defects and 2 correct controls, a noise floor of about ±25 points (`evals/reviewer/README.md`). Add correct controls
taken from PRs that the Codex reviewer failed and that merged unchanged later, so that a false `incorrect` scores. Run it
on Codex, DeepSeek, agy Neon High and Opus. This goes to #945, with #2516's rule that a failure becomes an eval case.

### 4. Narrow implementers on native agy Neon Medium

**Data.** Under the same reviewer, PRs by agy Neon Medium and by Opus get `incorrect` at the same rate: 61 % vs 64 %
from Codex, 17 % vs 19 % from Opus (Q6d). Per succeeded `narrow` implementer Task (Q2d):

| Route | Tasks | $ p50 / p90 / mean | Task minutes p50 / p90 |
|---|---|---|---|
| agy Neon Medium | 104 | 1.88 / 4.26 / 2.13 | 23 / 112 |
| claude Opus 5.5 | 100 | 3.08 / 22.04 / 6.72 | 37 / 406 |
| codex GPT-6.2 Sol | 90 | 1.91 / 4.98 / 2.65 | 31 / 156 |
| claude Sonnet 5.5 | 35 | 0.46 / 1.86 / 0.77 | 17 / 63 |

Excluding cancels, Task success is 99-100 % on every route (Q6a), so it does not tell routes apart. 23 % of agy Neon
Medium's Tasks were canceled (32 of 137). Q6f read them: they are coordinator decisions, not failures. 14 were canceled
within a minute of being created, several after the work was done, and 13 sit in runs with five or more cancels.
agy-authored PRs had 0.69 "Fix the findings" Tasks per PR against Opus's 0.24 (Q6c). Opus authors more often fix in a
Task that is not written that way, so this count is not comparable (inference).

**Ceiling.** ≤ (6.72 − 2.13) × 50 Opus narrow Tasks a week ≈ $230. The figure is confounded, because the coordinator
sends harder Tasks to Opus.

**Fix (`measure`).** Run `evals/worker` on agy Neon Medium and on Opus over the same cases, reading pass rate and cost per
case. The routing decision goes to #2498.

### 5-7. Speed and lost work

**Waits for a free account (Q4b).** The gateway does not queue a request: with no free account it answers 429 at once
(`relayCooling`, `modelgateway/chat.go:631-633`), and the client retries. A wait is therefore measured per key, from
its first `no_account` row to its next `ok` row on the same provider (capped at 30 minutes):

| Provider, client | Waits | p50 / p90 / p99 s | Total h | Gave up (no ok within 30 min) |
|---|---|---|---|---|
| OpenCode Go, omp workers | 708 | 33 / 76 / 114 | 7.1 | 14 |
| Claude, claude workers | 28 | 37 / 169 / 1,763 | 0.9 | 102 |
| Codex, codex workers | 9 | 30 / 376 / 376 | 0.2 | 122 |
| Antigravity, omp workers | 3 | 273 / 303 / 303 | 0.2 | 0 |

Claude and Codex workers rarely wait inside a Dispatch: they end it as `rate_limited` and the control plane starts
another.

**Rate-limited Dispatches (Q5, Q5b).** Over the whole window, 138 Codex and 91 Opus Dispatches were rate-limited. The
Codex ones used 10.3 h of their own run time, the Opus ones 17.6 h. After them, Tasks waited for their next Dispatch:
Codex reviewers 25.7 h when they resumed the same conversation (41 times, p50 15 min, p90 110 min), and 16.8 h when
they moved to another model (72 times, p50 0.1 min). Opus implementers waited 19.7 h, 65 times, all resuming the same
conversation (p50 22 min). Against all Dispatch time (Q4e: claude 544 h, codex 220 h, agy 96 h, omp 86 h), rate limits
cost Codex about a quarter of its time.

**Count only after the change (Q5c).** After #1947 went live, a Task waited longer than 10 minutes on the same
conversation 7 times, all on OpenCode Free reviewers on 12-05 (13.8 h). That route has had no Dispatch since 12-06. The
code still waits out a first rate limit of any length (`orchestration/rate_limit_chain.go:30-38`). The 10-minute cap
(`RateLimitEntryMaxWait`, `limits.go:79-86`) applies only to a streak of two or more. CLIProxyAPI, which that constant
cites, does not wait at all when `Retry-After` exceeds `maxWait` (`sdk/cliproxy/auth/conductor_selection.go:2082`,
`conductor_home.go:370`). Since nothing was seen on a paid route after #1947, this is a lead, not a finding.

**omp on Antigravity, 12-04 (finding 7).** 51 Dispatches (29 implementer, 22 reviewer), none succeeded. They used 5.2 h
of their own time and 3.6 h waiting before the next Dispatch. Most reported the bridge replaying earlier tool results.
Issue #1969 and PR #1972 fixed that, in v0.9.169. Six explorers that started at 17:13-17:37, right after v0.9.169,
reported that no tools were offered. Since then, omp on Antigravity has run one Dispatch, on 12-05, and it succeeded.
Under the count-after-the-change rule this costs nothing now.

**Lost Dispatches.** Three Dispatches (11-27 to 12-03) stayed open 12 to 27 h after their last model request, until their
node reconnected without them (`local_process_missing_after_node_reconnect`): 41 h in all. None has happened since
12-03.

### Question 1: why agy through the gateway reads 77 % from cache

**Data (Q1a, Q1b).** By class, 14 days:

| Class | Requests | Prompt M | Read from cache | Uncached $ (at $2.85 a million) |
|---|---|---|---|---|
| Bots (Neon High and Medium, streamed), 12-04 to 12-08 | 1,066 | 65.8 | 84 % | ≈ 29 before #2317; ≈ 0 after |
| Eval runs on worker keys (Opus implementers running `evals/` for #945 and #2515), 12-09 | 3,627 | 58.0 | 61-76 % | ≈ 43 |
| External keys (dong-api, memoryos-staging, checks) | 483 | 11.1 | 3-78 % | ≈ 14 |
| omp workers, 12-04 and 12-05 | 359 | 0 | – | 0 (the bridge bug: no prompt counted) |

The 77 % is a traffic mix, not one fault.
- **Bots** read 84-85 %, although 690 of their 1,025 requests before #2317 changed account from the previous request. Google says the
  implicit cache is isolated per project and kept for up to 24 hours. Gemini 4 also keeps evicted prefixes on SSD for
  up to 12 hours (ai.google.dev "Context caching", read 2026-12-10). The rows do not say whether these accounts share a
  project (not measured).
- **The eval runs** are many independent one-shot cases. 660 of their requests switched between Neon Medium and Neon
  High on one key. Google's page says a change of `thinking_level` invalidates 100 % of the prefix, and the two models
  differ by thinking level, so these misses are expected.
- **The adapter's fold** of the conversation into one prompt (`agy_adapter.go:22-32`) cannot be measured apart from
  the rest. Since #2317, one agy session per conversation carries only new messages, kept 5 minutes on its node
  (`agySessionFor`, `agy_adapter.go:44-47`). omp's `antigravity-acp` goes further: when the transcript diverges, it
  rewinds agy's conversation to the newest matching checkpoint instead of replaying text
  (`packages/ai/src/types.ts:1394-1405` at `5808337`).
- **Explicit cache.** Gemini 4 supports implicit caching only (Google's page). opencode and omp pass `cachedContent`
  through and leave its lifecycle to the caller (opencode `packages/ai/src/protocols/gemini.ts:130-138` at
  `a5b7eb4a`; omp `packages/ai/src/providers/google-shared.ts:101-111`). So an explicit cache is not an option on
  this model.

**Verdict.** No fix. All the uncached Antigravity tokens through the gateway are worth about $85 in 14 days, and Bot
traffic on agy has nearly stopped since 12-08 (16 requests). The reasoning loss on that route is #2537's.

### Question 2: native agy per request, per Dispatch and per Task

**How it was split.** agy reports usage once per ACP turn, read from the `session/prompt` answer across agy's own model
calls (`internal/node/agy/translate.go:612-631`, `turn.go:429`). The tokens cannot be split per model request. The
Dispatch's transcript (`dispatch_items`) gives its steps instead: a step starts at the first item that is not a tool
result after a tool result. On routes that go through the gateway, steps match gateway requests at 1.0 a step for
Claude, 0.87 for Codex reviewers and 1.1-1.4 for omp (Q2a). For agy, prompt tokens per step is therefore an estimate of
tokens per request, good to about ±30 %.

| Route | Dispatches | Steps p50 / p90 | Prompt M per Dispatch p50 / p90 | k tokens per step p50 | $ per Dispatch p50 |
|---|---|---|---|---|---|
| agy Neon Medium, implementer | 173 | 22 / 56 | 2.37 / 10.48 | 136 | 0.96 |
| agy Neon High, reviewer | 104 | 31 / 55 | 3.77 / 9.37 | 117 | 1.61 |
| claude Opus 5.5, implementer | 977 | 32 / 137 | 6.61 / 31.03 | 192 | 3.06 |
| claude Opus 5.5, reviewer | 131 | 33 / 58 | 2.14 / 4.93 | 59 | 1.40 |
| codex GPT-6.2 Sol, reviewer | 684 | 39 / 65 | 3.14 / 7.30 | 80 | 0.73 |
| codex GPT-6.2 Sol, implementer | 130 | 36 / 83 | 6.85 / 15.37 | 163 | 1.04 |
| claude Sonnet 5.5, implementer | 124 | 13 / 36 | 0.62 / 2.74 | 45 | 0.26 |
| omp DeepSeek v4.1 Flash, reviewer | 142 | 62 / 105 | 5.44 / 11.53 | 86 | 0.08 |

Results per Task are in findings 3 and 4.
- **Loops.** The repeated-call share is 0.1 % on both agy routes (Q2b), and polls 7.7-12.7 % of calls (Q2c), like the
  other runtimes.
- **Prompt cuts (#2277).** Since #2285, a prompt agy would cut is refused. One was refused in the window (a 315 kB
  folded prompt, Q4f).
- **Missing tokens.** agy Neon High implementers show $0 for their 34 Dispatches: most ran before #2118 recorded
  native turns.

### Speed (question 4)

Time to first token (`ttft_ms`) runs from the gateway receiving the request to the first chunk it sends the client
(`modelgateway/usage.go:115-121`). It therefore includes gateway retries and account selection. Total time is
`duration_ms` (`chat.go:406, 488`). Answered streamed requests, classes with at least 150 requests (Q4a):

| Provider, model, class | Requests | TTFT s p50 / p90 / p99 | Total s p50 / p90 / p99 |
|---|---|---|---|
| Claude Opus 5.5, implementers | 60,829 | 1.9 / 3.9 / 9.8 | 4.9 / 15.1 / 47.6 |
| Claude Opus 5.5, Bots | 22,655 | 3.0 / 8.9 / 22.2 | 5.0 / 12.0 / 34.1 |
| Claude Opus 5.5, reviewers | 4,712 | 1.4 / 3.0 / 9.1 | 4.2 / 11.5 / 27.8 |
| Claude Fable 5.2, architects | 1,906 | 1.1 / 2.0 / 9.2 | 5.4 / 32.0 / 185.0 |
| Claude Sonnet 5.5, implementers | 2,653 | 1.5 / 2.7 / 5.9 | 3.2 / 7.0 / 17.6 |
| Codex GPT-6.2 Sol, reviewers | 27,266 | 3.6 / 11.0 / 18.7 | 9.2 / 21.1 / 44.2 |
| Codex GPT-6.2 Sol, implementers | 9,681 | 3.4 / 8.8 / 15.2 | 6.2 / 14.7 / 40.3 |
| Codex GPT-6.2 Sol, Bots | 865 | 2.5 / 6.7 / 14.0 | 6.0 / 11.8 / 24.7 |
| OpenCode Go DeepSeek v4.1 Flash, omp reviewers | 13,458 | 2.5 / 4.5 / 24.2 | 5.9 / 24.5 / 65.3 |
| OpenCode Go hy4-flash-free, omp reviewers | 4,456 | 3.9 / 5.6 / 7.8 | 5.5 / 7.8 / 16.8 |
| Antigravity Neon High, Bots | 1,036 | 7.9 / 11.9 / 25.1 | 18.7 / 26.7 / 54.8 |
| Antigravity Neon High, omp implementers (12-04) | 184 | 6.2 / 10.4 / 22.9 | 29.8 / 84.1 / 591.1 |

Dispatch wall time, `started_at` to `settled_at`, succeeded Dispatches, in minutes (Q4e-detail; the wait between
creation and start is under 15 s at p90 on every route):

| Runtime, model, role | Dispatches (succeeded) | Minutes p50 / p90 / p99 |
|---|---|---|
| claude Opus 5.5, implementer | 977 | 14.1 / 49.6 / 140.5 |
| codex GPT-6.2 Sol, reviewer | 684 | 8.0 / 14.2 / 28.5 |
| agy Neon Medium, implementer | 173 | 9.4 / 34.5 / 93.8 |
| omp DeepSeek v4.1 Flash, reviewer | 142 | 19.0 / 35.7 / 59.2 |
| codex GPT-6.2 Sol, implementer | 130 | 13.0 / 24.7 / 55.7 |
| claude Opus 5.5, reviewer | 131 | 8.5 / 19.4 / 65.9 |
| claude Sonnet 5.5, implementer | 124 | 8.0 / 26.2 / 51.9 |
| agy Neon High, reviewer | 104 | 10.7 / 16.9 / 29.7 |
| agy Neon High, implementer | 34 | 27.5 / 44.6 / 53.6 |
| claude Fable 5.2, architect | 10 | 35.7 / 55.6 / 55.6 |

Share of time in retries, 429 waits and cooldowns:
- **Gateway retries.** Requests answered on a later attempt (`attempts > 1`): Codex 797, OpenCode Go 214, Antigravity
  12, Claude 2. Their time to first token adds up to under 1.2 h in 14 days.
- **Client 429 waits.** 8.6 h in all (Q4b).
- **Rate-limited Dispatches** (Q5): the large one, above.
- **Cooldowns** (account rests) have no duration on any row, so they show only as the refusals above.

**Timeouts (harness-audit H3, `skills/claude-api/shared/harness-audit.md:116` at `c82f95b`).** H3 treats a per-request
timeout as a value to measure, not to change. The gateway has four: `firstEventTimeout` 60 s (`first_event.go:28`,
never on the last attempt), `responseHeaderTimeout` 2 min, `DefaultStreamIdleTimeout` 5 min and
`wholeChatHeaderTimeout` 5 min (`chat.go:49-56`). Q4d:
- 60 Claude, 11 Codex and 10 OpenCode Go streamed answers had a first token after more than 60 s. They were last
  attempts, which are not cut.
- `serve.log` has 2 `no first event` cuts in 14 days.
- 12 OpenCode Go whole (non-streamed) answers failed at 300 s; 4 Codex and 9 OpenCode Go failures sit at 120 s.

The limits fire rarely, so no value is proposed. LiteLLM exports the same two latencies per deployment
(`litellm_llm_api_latency_metric` and `litellm_llm_api_time_to_first_token_metric`,
`litellm/integrations/prometheus.py:849-867` at `2eb1421`), plus its own overhead (`litellm_overhead_latency_metric`,
`:1129`). Hypomnema records the first two per row. It has no overhead or queue figure, because it does not queue.

### Question 5: failures that cost time

- **Refused with no free account.** 4,047 rows: OpenCode Go 2,242, Codex 1,126, OpenCode Free 483, Claude 141,
  Antigravity 55. Their cost in time is the waits and the rate-limited Dispatches above.
- **Dispatches that failed in the worker** (`worker_error`) and their next start (Q5): omp on Antigravity 51
  (finding 7), Codex 28 (2.3 h), Opus 26 (7.3 h of their own time), agy Neon Medium 6 (6.8 h).
- **Fallbacks to another runtime.** Counted as "next on another model" in Q5: Codex reviewers 96, Opus 20, Sonnet 7,
  OpenCode Go DeepSeek 7.

## Not measured, with the reason

- **agy tokens per model request.** agy reports a turn's total only (`translate.go:612-631`). The split per step above is
  an estimate.
- **Native agy Neon High implementer cost before 2026-12-05.** No `worker` rows existed before #2118.
- **Queue wait inside the gateway for a free account.** There is none: the gateway refuses at once. Client-side waits
  are measured instead (Q4b).
- **Retries inside the Claude Code and Codex CLIs** that never reach the gateway. They are not visible.
- **Cooldown durations.** No row or log line records how long an account rested.
- **Which reviewer is right (finding 3).** The rows hold verdicts, not truth. That needs the eval.
- **Whether the Antigravity accounts share a Google project** (the implicit cache is per project). It is not in the
  database.
- **Time to first token for whole (non-streamed) answers.** None by definition: 7,488 Codex rows and most of the eval
  rows.
- **#2537's lost reasoning on the agy Bot route.** It is a quality loss with no row to count.

## Where each finding goes

| Finding | Issue |
|---|---|
| 1. Codex moves between accounts | #2547: widen to the `codex` runtime |
| 2. Polling in workers | #2498: data, no new issue |
| 3. Reviewers disagree | #945, with #2516: reviewer eval across reviewer models, more correct controls |
| 4. Narrow implementers on agy Neon Medium | #2498: route and effort per role, after `evals/worker` on both |
| 5. Waits for OpenCode Go accounts | None (capacity) |
| 6. First rate limit waited out | None now; a new issue if it is seen on a paid route |
| 7. omp on Antigravity, 12-04 | None (fixed by #1972) |
| Question 1, the 77 % | None; #2537 owns the Bot route |
| H3 timeouts | None |

## Queries

All were run on zm with `python3`, read-only. Each block ran after this header; the tables above are their output.

```python
import sqlite3, collections, datetime, re, statistics, json, hashlib
c = sqlite3.connect("file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro", uri=True)
ms = lambda s: int(datetime.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000)
now = ms("2026-12-10T04:32:00Z"); since = now - 14 * 86400 * 1000
def q(xs, p): xs = sorted(xs); return xs[min(len(xs) - 1, int(p * len(xs)))] if xs else 0
def pct(xs, f=lambda v: round(v / 1000, 1)): return tuple(f(q(xs, p)) for p in (0.5, 0.9, 0.99)) if xs else None
CLS = """case when k.dispatch_id is not null then 'w:'||coalesce(t.profile,'?')
              when k.bot_id is not null then 'bot' when k.chat_id is not null or k.deleted_chat_id is not null then 'chat' else 'other' end"""
JOIN = """from gateway_usage u left join gateway_keys k on k.id = u.key_id left join dispatches d on d.id = k.dispatch_id
          left join tasks t on t.id = d.task_id left join conversations cv on cv.id = d.conversation_id"""
# Route of a Task: the runtime and model of its first succeeded Dispatch (Q6b-Q6g) or of its first Dispatch (Q6a, Q2d).
route = {}
for tid, rt, m in c.execute("""select d.task_id, coalesce(cv.runtime,'?'), coalesce(d.model,'?') from dispatches d
        left join conversations cv on cv.id = d.conversation_id where d.status = 'succeeded' order by d.created_at"""):
    route.setdefault(tid, (rt, m.split('/')[-1]))
cont = dict(c.execute("select id, continues from tasks where continues is not null"))
def root(t):
    seen = set()
    while t in cont and t not in seen: seen.add(t); t = cont[t]
    return t
url = re.compile(r"https://(?:github\.com|[\w.-]+)/[\w.-]+/[\w.-]+/(?:pull|-/merge_requests)/\d+", re.I)
starts = [ms(re.search(r"time=(\S+)", l).group(1)) for l in open("/home/dat/hypomnema-cp/serve.log", errors="replace")
          if "event=platform.server.started" in l]

# Q4a: TTFT and total time of answered streamed requests by provider, model, class and runtime.
g = collections.defaultdict(lambda: ([], []))
for p, m, cl, rt, tt, du in c.execute(f"""select u.provider, u.upstream_model, {CLS}, coalesce(cv.runtime,''), u.ttft_ms, u.duration_ms {JOIN}
        where u.created_at > ? and u.created_at <= ? and u.source = 'gateway' and u.outcome = 'ok' and u.stream = 1""", (since, now)):
    if tt is not None: g[(p, m, cl, rt)][0].append(tt)
    g[(p, m, cl, rt)][1].append(du)
for k, (tt, du) in sorted(g.items(), key=lambda x: -len(x[1][1])):
    if len(du) >= 150: print(k, len(du), "ttft", pct(tt), "total", pct(du))

# Q4e-detail: Dispatch wall time (started -> settled, minutes) and created -> started (s), succeeded Dispatches.
g = collections.defaultdict(lambda: ([], [], [0, 0]))
for rt, m, pr, st, cr, sa, se in c.execute("""select coalesce(cv.runtime,'?'), d.model, t.profile, d.status, d.created_at, d.started_at, d.settled_at
    from dispatches d join tasks t on t.id = d.task_id left join conversations cv on cv.id = d.conversation_id
    where d.created_at > ? and d.created_at <= ?""", (since, now)):
    k = (rt, m, pr); g[k][2][0] += 1
    if st != 'succeeded' or not sa or not se: continue
    g[k][2][1] += 1; g[k][0].append(se - sa); g[k][1].append(sa - cr)
for k, (w, s, n) in sorted(g.items(), key=lambda x: -x[1][2][0]):
    if n[0] >= 10: print(k, n, "wall", pct(w, lambda v: round(v / 60000, 1)), "to start", pct(s, lambda v: round(v / 1000)))

# Q4e: Dispatch wall hours by runtime, every status.
print(c.execute("""select coalesce(cv.runtime,'?'), count(*), round(sum(d.settled_at-d.started_at)/3.6e6,1), round(sum(d.started_at-d.created_at)/3.6e6,1)
   from dispatches d left join conversations cv on cv.id=d.conversation_id where d.created_at>? and d.created_at<=?
   and d.started_at is not null and d.settled_at is not null group by 1""", (since, now)).fetchall())

# Q1-route: every Dispatch on omp + Antigravity or OpenCode Free: status, failure class, times, result.
for r in c.execute("""select d.model, t.profile, d.status, d.failure_class, d.created_at, d.settled_at, substr(d.result,1,160)
    from dispatches d join tasks t on t.id=d.task_id where d.created_at > ? and d.created_at <= ?
    and (d.model like 'antigravity-subscription/%' or d.model like 'opencode-free/%') order by d.created_at""", (since, now)): print(r)

# Q6a: Task outcome by profile, kind and first route; 'fellback' when a later Dispatch ran another route.
first, last = {}, {}
for tid, rt, m in c.execute("""select d.task_id, coalesce(cv.runtime,'?'), d.model from dispatches d
        left join conversations cv on cv.id = d.conversation_id order by d.created_at"""):
    first.setdefault(tid, (rt, m)); last[tid] = (rt, m)
g = collections.defaultdict(collections.Counter)
for tid, pr, kind, st in c.execute("""select id, profile, kind, status from tasks where created_at > ? and created_at <= ?
        and status in ('succeeded','failed','canceled')""", (since, now)):
    if tid in first:
        g[(pr, kind) + first[tid]][st] += 1
        if last[tid] != first[tid]: g[(pr, kind) + first[tid]]['fellback'] += 1

# Q6b: verdicts in the window by reviewer route.
g = collections.defaultdict(collections.Counter)
for tid, v in c.execute("select task_id, verdict from review_verdicts where created_at > ? and created_at <= ?", (since, now)):
    g[route.get(tid, ('?', '?'))][v] += 1

# Q6c: per PR whose first verdict is in the window: its author's route, rounds, "Fix the findings" Tasks, first and last verdict.
author = {}
for tid, res in c.execute("select id, result from tasks where profile = 'implementer' and created_at > ? order by created_at", (since - 7 * 86400e3,)):
    for u in set(x.lower() for x in url.findall(res or '')): author.setdefault(u, root(tid))
fixes = collections.Counter()
for spec, in c.execute("select spec from tasks where profile='implementer' and spec like 'Fix the findings%' and created_at > ?", (since,)):
    m = url.search(spec or '')
    if m: fixes[m.group(0).lower()] += 1
prs = collections.defaultdict(list)
for pr, v, at in c.execute("select pull_request, verdict, created_at from review_verdicts where verdict != 'blocked' order by created_at"):
    prs[pr.lower()].append((at, v))
agg = collections.defaultdict(lambda: [0, [], [], 0, 0])
for pr, vs in prs.items():
    if not (since < vs[0][0] <= now): continue
    a = author.get(pr); r = route.get(a, ('?', '?')) if a else ('unknown author', '')
    x = agg[r]; x[0] += 1; x[1].append(len(vs)); x[2].append(fixes[pr]); x[3] += vs[0][1] == 'incorrect'; x[4] += vs[-1][1] == 'correct'

# Q6d: verdicts in the window by (author route, reviewer route).
x = collections.defaultdict(collections.Counter)
for tid, pr, v in c.execute("""select task_id, pull_request, verdict from review_verdicts where verdict != 'blocked'
        and created_at > ? and created_at <= ?""", (since, now)):
    a = author.get(pr.lower()); x[(route.get(a, ('?', '?')) if a else ('unknown', ''), route.get(tid, ('?', '?')))][v] += 1

# Q6g: after an `incorrect`, the PR's next verdict: at a new head or the same head, and what it said.
pr_v = collections.defaultdict(list)
for t, pr, h, v, at in c.execute("select task_id, lower(pull_request), head_sha, verdict, created_at from review_verdicts where verdict!='blocked' order by created_at"):
    pr_v[pr].append((t, h, v, at))
agg = collections.defaultdict(collections.Counter)
for pr, vs in pr_v.items():
    for i, (t, h, v, at) in enumerate(vs):
        if v != 'incorrect' or not (since < at <= now): continue
        nx = vs[i + 1] if i + 1 < len(vs) else None
        agg[route.get(t, ('?', '?'))]['no later verdict' if nx is None else ('new head' if nx[1] != h else 'same head') + ' -> ' + nx[2]] += 1

# Q6f: canceled Tasks whose first Dispatch ran on native agy Neon Medium: minutes from creation to cancel, last activity, run's cancels.
for tid, ca, cr, fa, rid in c.execute("""select t.id, t.created_at, t.cancel_requested_at, t.finished_at, t.run_id from tasks t
     where t.status='canceled' and t.created_at>? and t.created_at<=?
     and (select d.model from dispatches d where d.task_id=t.id order by d.created_at limit 1) = 'gemini-4-neon-medium'""", (since, now)):
    d = c.execute("select status, stop_reason, substr(activity,1,80) from dispatches where task_id=? order by created_at desc limit 1", (tid,)).fetchone()
    same = c.execute("select count(*) from tasks where run_id=? and status='canceled'", (rid,)).fetchone()[0]
    print(round(((cr or fa) - ca) / 6e4), d, same)

# Q2d: per succeeded Task by role, kind and first route: $ and prompt tokens of all its Dispatches, Task minutes.
cost = {r[0]: r[1:] for r in c.execute("""select d.task_id, sum(coalesce(u.cost_micros,0))/1e6, sum(u.prompt_tokens) from gateway_usage u
   join gateway_keys k on k.id=u.key_id join dispatches d on d.id=k.dispatch_id where u.created_at>? group by 1""", (since - 86400e3,))}
g = collections.defaultdict(lambda: ([], [], []))
for tid, pr, kind, ca, fa in c.execute("select id, profile, kind, created_at, finished_at from tasks where status='succeeded' and created_at>? and created_at<=?", (since, now)):
    if tid in first:
        k = (pr, kind, first[tid][0], first[tid][1].split('/')[-1]); d, p = cost.get(tid, (0, 0))
        g[k][0].append(d); g[k][1].append(p or 0); g[k][2].append((fa - ca) if fa else 0)

# Q2a: steps per succeeded Dispatch from its transcript, against its gateway requests, prompt tokens and $.
ds = c.execute("""select d.id, coalesce(cv.runtime,'?'), coalesce(d.model,'?'), t.profile from dispatches d join tasks t on t.id=d.task_id
   left join conversations cv on cv.id=d.conversation_id where d.status='succeeded' and d.created_at>? and d.created_at<=?""", (since, now)).fetchall()
gw = {r[0]: r[1:] for r in c.execute("""select k.dispatch_id, count(*), sum(u.prompt_tokens), sum(coalesce(u.cost_micros,0))/1e6 from gateway_usage u
   join gateway_keys k on k.id=u.key_id where k.dispatch_id is not null and u.outcome='ok' and u.created_at>? group by 1""", (since,))}
for did, rt, m, pr in ds:
    steps, prev = 0, 'tool_result'
    for kd, in c.execute("select kind from dispatch_items where dispatch_id=? order by seq", (did,)):
        if kd != 'tool_result' and prev == 'tool_result': steps += 1
        prev = kd if kd in ('tool_result', 'tool_call') else 'x'
    # tallied by (runtime, model, profile): steps, requests / steps, prompt tokens, tokens / step, $ (gw[did])

# Q2b: identical non-poll calls (tool and full input, hashed) beyond their second, as a share of the Dispatch's calls.
POLL = re.compile(r"gh (pr checks|run (view|list))|glab ci (status|view|list)|^\S+ \{\"command\": \"sleep \d+\"|manage_task.*status|command_status|^wait ", re.I)
for did, rt, m, pr in ds:
    sig, calls = collections.Counter(), 0
    for data, in c.execute("select data from dispatch_items where dispatch_id=? and kind='tool_call' order by seq", (did,)):
        calls += 1; j = json.loads(data); txt = j.get('tool', '') + ' ' + json.dumps(j.get('input'), sort_keys=True)
        if not POLL.search(txt): sig[hashlib.md5(txt.encode()).hexdigest()] += 1
    excess = sum(max(0, n - 2) for n in sig.values())

# Q2c: poll calls beyond a Dispatch's second, each priced as one request reading the Dispatch's mean prompt from cache
# (Opus 5.5 $0.20, GPT-6.2 Sol $0.10, Sonnet 5.5 $0.12 a million; native agy rows are one per Dispatch and are not priced).
READ = {'claude-opus-5-5': .20, 'gpt-6.2-sol': .10, 'claude-sonnet-5-5': .12}
for did, rt, m, pr in ds:
    polls = [1 for data, in c.execute("select data from dispatch_items where dispatch_id=? and kind='tool_call'", (did,))
             if POLL.search((lambda j: j.get('tool', '') + ' ' + json.dumps(j.get('input'), sort_keys=True))(json.loads(data)))]
    extra = max(0, len(polls) - 2); n, p = gw.get(did, (0, 0, 0))[:2]
    usd = 0 if rt == 'agy' or not n else extra * p / n * READ.get(m.split('/')[-1], 0) / 1e6

# Q3: Codex conversations request by request: account moved from the previous request, gap, restart between; a request is
# cold when its prompt is >= 20 k, not under 90 % of the previous, and over half uncached. $ at $1.90 a million.
rows = c.execute("""select coalesce(k.dispatch_id, k.chat_id, k.deleted_chat_id, u.key_id), u.created_at - u.duration_ms, u.created_at, u.account_id,
     u.prompt_tokens, u.cached_tokens, case when k.dispatch_id is not null then 'w' when k.bot_id is not null then 'bot' else 'o' end
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'codex-subscription' and u.outcome = 'ok' and u.prompt_tokens > 0
     and u.created_at > ? and u.created_at <= ? order by 1, 2""", (since, now)).fetchall()
last, out = {}, collections.defaultdict(lambda: [0, 0, 0])
for own, st, end, acc, p, cr, cls in rows:
    pv = last.get(own); last[own] = (end, acc, p)
    if pv is None: continue
    moved = pv[1] != acc
    key = (cls, 'moved' if moved else 'same', 'gap>1h' if st - pv[0] > 3600e3 else 'gap<=1h',
           'restart' if moved and any(pv[0] < s < st for s in starts) else '')
    out[key][0] += 1
    if p >= 20000 and p >= 0.9 * pv[2] and (p - cr) > 0.5 * p: out[key][1] += 1; out[key][2] += p - cr

# Q3b: Codex worker moves within the hour: the conversation's own previous request failed, or the old account failed in 10 min.
rows = c.execute("""select k.dispatch_id, u.created_at - u.duration_ms, u.created_at, u.account_id, u.outcome, u.prompt_tokens, u.cached_tokens
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'codex-subscription' and k.dispatch_id is not null
     and u.created_at > ? and u.created_at <= ? order by 1, 2""", (since, now)).fetchall()
last_ok, last_any, why = {}, {}, collections.Counter()
for own, st, end, acc, oc, p, cr in rows:
    if oc != 'ok' or not acc: last_any[own] = (end, acc, oc); continue
    pv, la = last_ok.get(own), last_any.get(own); last_ok[own] = (end, acc); last_any[own] = (end, acc, 'ok')
    if pv is None or pv[1] == acc or st - pv[0] > 3600e3: continue
    old = c.execute("""select outcome from gateway_usage where account_id=? and created_at between ? and ? and outcome!='ok' limit 1""",
                    (pv[1], st - 600e3, st)).fetchone()
    why['own previous failed: ' + la[2] if la and la[2] != 'ok' else ('old account failed: ' + old[0] if old else 'no failure seen')] += 1

# Q1a: Antigravity rows through the gateway by class, model and stream.
print(c.execute(f"""select {CLS}, u.upstream_model, u.stream, count(*), sum(u.prompt_tokens)/1e6,
     round(sum(u.cached_tokens)*1.0/max(1,sum(u.prompt_tokens)),3), sum(coalesce(u.cost_micros,0))/1e6 {JOIN}
     where u.provider='antigravity-subscription' and u.source='gateway' and u.outcome='ok' and u.created_at>? and u.created_at<=?
     group by 1,2,3 order by 5 desc""", (since, now)).fetchall())

# Q1b: Antigravity gateway requests by conversation (a Bot's chat, else the key), each one's uncached part by cause,
# before and after #2317 (v0.9.183). $ at Gemini 4 Neon's $3 input less $0.15 read.
SESS = ms("2026-12-08T01:59:11Z")
rows = c.execute("""select case when k.bot_id is not null then 'bot' when k.dispatch_id is not null then 'eval(worker key)' else 'other key' end,
     coalesce(k.chat_id, k.deleted_chat_id, u.key_id), u.created_at - u.duration_ms, u.created_at, u.account_id, u.prompt_tokens, u.cached_tokens, u.upstream_model
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'antigravity-subscription' and u.source = 'gateway' and u.outcome = 'ok'
     and u.prompt_tokens > 0 and u.created_at > ? and u.created_at <= ? order by 2, 3""", (since, now)).fetchall()
last, agg = {}, collections.defaultdict(lambda: [0, 0, 0, 0])
for cls, own, st, end, acc, p, cr, m in rows:
    pv = last.get(own); last[own] = (end, acc, p, m)
    why = ("first request" if pv is None else "model changed" if pv[3] != m else "gap > 5 min" if st - pv[0] > 300e3
           else "account changed" if pv[1] != acc else "prompt shrank" if p < 0.6 * pv[2] else "same account, gap <= 5 min")
    a = agg[(cls, 'after #2317' if st >= SESS else 'before', why)]; a[0] += 1; a[1] += p; a[2] += p - cr; a[3] += (p - cr) > 0.5 * p

# Q4b: waits for a free account: a key's first no_account row after an ok, to its next ok row on the same provider (<= 30 min).
rows = c.execute(f"""select u.key_id, u.provider, case when k.dispatch_id is not null then 'w:'||coalesce(cv.runtime,'?') when k.bot_id is not null
   then 'bot' when k.chat_id is not null or k.deleted_chat_id is not null then 'chat' else 'other' end, u.created_at - u.duration_ms, u.outcome
   from gateway_usage u join gateway_keys k on k.id=u.key_id left join dispatches d on d.id=k.dispatch_id left join conversations cv on cv.id=d.conversation_id
   where u.created_at>? and u.created_at<=? and u.provider != '' order by 1, 2, 4""", (since, now)).fetchall()
open_, waits, gave = {}, collections.defaultdict(list), collections.Counter()
for key, p, cls, st, oc in rows:
    k = (key, p)
    if oc == 'no_account':
        if k not in open_: open_[k] = (st, cls)
        elif st - open_[k][0] > 1800e3: gave[(p, cls)] += 1; open_[k] = (st, cls)
    elif oc == 'ok' and k in open_:
        s0, cl = open_.pop(k)
        if st - s0 <= 1800e3: waits[(p, cl)].append(st - s0)
        else: gave[(p, cl)] += 1
for k in open_: gave[(k[1], open_[k][1])] += 1
# gateway retries
print(c.execute("""select provider, count(*), sum(attempts>1), round(sum(case when attempts>1 then ttft_ms end)/3.6e6,2) from gateway_usage
   where created_at>? and created_at<=? and outcome='ok' and stream=1 group by 1 having sum(attempts>1)>0""", (since, now)).fetchall())

# Q4d (H3): requests near the gateway's limits.
print(c.execute("""select provider, stream, count(*), sum(ttft_ms>30000), sum(ttft_ms>60000), max(ttft_ms)/1000, sum(duration_ms>120000),
   sum(duration_ms>300000), max(duration_ms)/1000, sum(outcome!='ok' and duration_ms between 59000 and 61500),
   sum(outcome!='ok' and duration_ms between 119000 and 121500), sum(outcome!='ok' and duration_ms between 299000 and 301500)
   from gateway_usage where created_at>? and created_at<=? and source='gateway' and provider in
   ('claude-subscription','codex-subscription','opencode-go','antigravity-subscription','opencode-free') group by 1,2""", (since, now)).fetchall())
# and, in the shell: grep -a 'event=modelgateway.target_failed' serve.log | awk '$1 >= "time=2026-11-26T04:32"' | grep -c 'error="no first event'

# Q4f: Antigravity failures since 2026-12-07 (a prompt agy would cut is refused with "the prompt is too long").
print(c.execute("""select outcome, status, substr(error,1,80), count(*) from gateway_usage where provider='antigravity-subscription'
   and outcome!='ok' and created_at > 1795672320000 group by 1,2,3 order by 4 desc""").fetchall())

# Q5 / Q5b: rate-limited, lost and worker_error Dispatches: own time, the gap to the Task's next start, what came next.
ds = c.execute("""select d.task_id, coalesce(cv.runtime,'?'), coalesce(d.model,'?'), d.failure_class, d.created_at, d.started_at, d.settled_at,
   d.conversation_id, d.resets_at, t.profile, d.role_chain from dispatches d join tasks t on t.id=d.task_id
   left join conversations cv on cv.id=d.conversation_id order by d.created_at""").fetchall()
bt = collections.defaultdict(list)
for r in ds: bt[r[0]].append(r)
for t, rs in bt.items():
    for i, r in enumerate(rs):
        if r[3] not in ('rate_limited', 'lost', 'worker_error') or not (since < r[4] <= now) or i + 1 >= len(rs): continue
        nx = rs[i + 1]
        if nx[5] and r[6]:
            nxt = 'same conversation' if nx[7] == r[7] else ('another model' if nx[2] != r[2] else 'same model, new conversation')
            # tallied by (failure class, runtime, model, profile, nxt): own time r[6]-r[5], gap nx[5]-r[6], reset r[8]-r[6]

# Q5c: after #1947 went live, rate-limited Dispatches resumed on the same conversation with a reset over 10 min after settling.
LIVE = ms("2026-12-04T08:47:56Z")
for t, rs in bt.items():
    for i, r in enumerate(rs):
        if r[3] != 'rate_limited' or not (LIVE <= r[4] <= now) or i + 1 >= len(rs): continue
        nx = rs[i + 1]
        if nx[5] and r[6] and r[8] and nx[7] == r[7] and r[8] - r[6] > 600e3:
            print(r[1], r[2], r[9], round((nx[5] - r[6]) / 3.6e6, 2), r[10] and r[10].count('"runtime"') > 1)

# Lost Dispatches: last gateway request against settled_at.
for r in c.execute("""select d.id, d.model, d.started_at, d.progress_at, d.settled_at, (select max(u.created_at) from gateway_usage u
   join gateway_keys k on k.id=u.key_id where k.dispatch_id=d.id) from dispatches d where d.failure_class='lost'
   and d.created_at>? and d.created_at<=?""", (since, now)): print(r)
```

## References read

- CLIProxyAPI (`router-for-me/CLIProxyAPI` at `8aaf875`): session affinity moves only on an error
  (`sdk/cliproxy/auth/selector.go:1568-1581`). The retry wait is taken only within `maxWait`
  (`conductor_selection.go:2082`, `conductor_home.go:360-373`, `conductor_execution.go:725`).
- LiteLLM (`BerriAI/litellm` at `2eb1421`): latency, time-to-first-token and overhead histograms per deployment
  (`litellm/integrations/prometheus.py:849-867, 1129`).
- omp (`can1357/oh-my-pi` at `5808337`): the `antigravity-acp` transport rewinds agy's conversation to the last matching
  checkpoint (`packages/ai/src/types.ts:1387-1405`). `cachedContent` is passed through, its lifecycle left to the
  caller (`packages/ai/src/providers/google-shared.ts:101-111`).
- opencode (`sst/opencode` at `a5b7eb4a`): Gemini's `cachedContent` and `cachedContentTokenCount`
  (`packages/ai/src/protocols/gemini.ts:130-138, 176`).
- Google, "Context caching" (ai.google.dev, read 2026-12-10): Gemini 4 supports implicit caching only, isolated per
  project, prefix-matched, with a minimum of 4,096 tokens. Changing `thinking_level` invalidates the whole prefix.
- Anthropic skills (`anthropics/skills` at `c82f95b`), `skills/claude-api/shared/harness-audit.md` group H3 (line 116):
  a per-request timeout is a value to measure.
