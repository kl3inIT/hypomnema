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
- **#1972**: the agy bridge stopped replaying tool results by name. It is first in v0.9.169, which started on
  2026-12-04 at 17:13 UTC (merge `3c84d7308`).
- **#1947**: a chain entry is left after a streak of rate limits (`entryRateLimitExhausted`). It is first in v0.9.164
  (commit `ab7d283ea`). zm skipped v0.9.164: it went from v0.9.163 to v0.9.165, which started on 2026-12-04 at 08:47 UTC.
- **#2118**: native agy turns are recorded as `source = 'worker'` rows. It is first in v0.9.177, which started on
  2026-12-05 at 16:17 UTC. Native Dispatches before that carry no tokens.
- **#2317**: one agy session per conversation, sending only the new messages. **#2285**: agy refuses a prompt it would
  cut. Both are first in v0.9.183 (commits `b3f4abe45`, `431fe42f1`), which started on 2026-12-08 at 01:59 UTC.

## Ranked findings

Free wins come first, then trade-offs, each ranked by its saving a week, then by harm. Time is Task or request time
saved a week.

| # | Finding | Kind | Saving a week | Runtimes, models | Evidence | Reference | Fix | Issue |
|---|---|---|---|---|---|---|---|---|
| 1 | Workers poll CI or a status with more than two calls, although the worker rules say "one command that blocks" | free win (prompt) | ≤ $22 (upper bound); no time, the wait is CI's | all worker runtimes | Q2c | Worker rule `internal/node/runner/prompt.go:68-71` (t3code, pstack, as cited there) | None in code; data for the prompt audit | #2498 (data) |
| 2 | Codex conversations move to another account with no failure behind the move. The cache read is lost on 39 % of these moves | free win | ≈ $12 (workers $10.9, Bots $1.2), net of the moves a failure caused; no time | codex, GPT-6.2 Sol (workers and Bots) | Q3, Q3b | CLIProxyAPI moves a session's account only on an error (`sdk/cliproxy/auth/selector.go:1568-1581` at `8aaf875`) | The same pin fix as Claude's, applied to the `codex` runtime too | #2547 (widen it to Codex) |
| 3 | A narrow implementer Task on native agy Gemini 4 Neon Medium has about the same verdict rates as one on Opus under the same reviewer, and scores within noise of Opus on `evals/worker`. It is cheaper and faster | trade-off | ≤ $230 (mean-based, confounded: the coordinator chooses which Tasks go where) | agy Neon Medium vs claude Opus 5.5 (implementers, `narrow`) | Q6c, Q6d, Q2d; `evals/worker/README.md:46-54` | oh-my-opencode sends its cheaper categories to cheaper models (`docs/guide/agent-model-matching.md`, as part 1 cites) | Route decision with the eval's baselines; more cases first if the floor must shrink | #2498 (route and effort per role) |
| 4 | On PRs by the same authors, reviewers disagree 3×: the Codex reviewer says `incorrect` on 64 %, DeepSeek on 18 %, agy Neon High on 27 % and Opus on 19 % | trade-off, needs an eval | No money: the one cheaper reviewer, DeepSeek Flash, scores 0/8 twice on `evals/reviewer`, and Opus and Neon High cost more per review than Codex. Time: the fix rounds behind any false Codex `incorrect`, not measured | codex GPT-6.2 Sol, omp DeepSeek v4.1 Flash, agy Gemini 4 Neon High, claude Opus 5.5 (reviewers) | Q6b, Q6c, Q6d, Q6g, Q2d; `evals/reviewer/README.md:45-51` | No reference measures reviewer agreement; the eval method is Anthropic's eval audit, as `evals/README.md` cites | `measure`: add correct controls to `evals/reviewer` so that a false `incorrect` scores, then rerun Codex | #945 (with #2516) |
| 5 | omp reviewers wait for a free OpenCode Go account: 708 waits, p50 33 s | none proposed (capacity) | ≈ 3.6 h of request time | omp, OpenCode Go DeepSeek v4.1 Flash | Q4b | CLIProxyAPI waits for a cooldown inside the request, up to `maxRetryInterval` (`conductor_execution.go:725`) | None: the wait is the accounts' capacity | None |
| 6 | The first rate limit of a chain entry is waited out whatever its reset. Since #1947 this happened only on OpenCode Free reviewers, on 12-05 | lead | ≈ 0 now (13.8 h of Task time on 12-05, the one day it happened) | omp, OpenCode Free | Q5, Q5c | CLIProxyAPI does not wait when `Retry-After` exceeds `maxWait` (`conductor_selection.go:2082`, `conductor_home.go:370`) | None now: the route has had no Dispatch since 12-06. A new issue if it comes back on a paid route | None |
| 7 | omp on Antigravity: 51 implementer and reviewer Dispatches, none succeeded, all on 12-04 | history | 0 since the fix | omp, Gemini 4 Neon High | Q1-route, Q5 | – | Fixed by #1972 | None (#1954 closed) |
| – | agy through the gateway reads 77 % of its prompt from cache | checked: traffic mix, not a fault | ≈ $44 at most (all uncached Antigravity tokens, $88 in 14 days) | agy gateway | Q1a, Q1b | Google's caching page; omp `antigravity-acp` | None | None (#2537 owns the Bot route) |
| – | Gateway timeouts (H3) | checked, `measure` | – | all | Q4d | harness-audit H3 | None: the cuts are rare | None |

### 1. Polling inside workers

**Data (Q2c).** A "poll" is a tool call that matches `gh pr checks`, `gh run view|list`, `glab ci`, a bare
`sleep N`, a task status call or `wait`. Counting the polls beyond a Dispatch's second, priced as one request that reads
the Dispatch's mean prompt from cache at the price book's cache-read price: Opus implementers 542 ($28.1), Codex
reviewers 974 ($10.3), Opus reviewers 173 ($2.4), Codex implementers 174 ($2.3), Sonnet implementers 49 ($0.5). Together
that is ≤ $44 in 14 days. It is an upper bound: the pattern also matches a few `finish` calls whose evidence quotes a
`gh` command. omp and native agy calls are not priced (omp's OpenCode Go rows cost about nothing; an agy row is a whole
Dispatch). The time spent between polls is CI time, so ending the polls would save no wall time. 63 Dispatches polled
more than 10 times, 15 of them agy Neon High reviewers.

Real loops are rare. The share of calls repeating an identical non-poll call (same tool, same input) beyond its second
is 1.0 % on Sonnet implementers and at most 0.5 % on every other route (Q2b, full inputs), under the node's loop guard
(`runner/loop_guard.go`, #1989).

**Fix.** No code change. Hand the count to #2498 as data on how well workers follow the "one blocking command" rule.

### 2. Codex conversations moved between accounts

**Data (Q3, Q3b, Q3c).** Codex reads 95.9 % of its prompt tokens from cache (Q3c: answered gateway rows; part 1's
95.7 % also counts rows that failed). In worker conversations, 378 requests within an hour of the previous one ran on
another account than that one, 15 of them across a restart. 148 of the 378 went cold: over half of a prompt that had
not shrunk was not read from cache. Q3b looked for a failure behind each move:

| Cause of the move (most specific first) | Moves | Cold | Uncached $ in 14 days |
|---|---|---|---|
| No failure seen | 344 | 135 | 21.8 |
| The old account failed in the 10 minutes before (`truncated` 18, `upstream_error` 10, `client_gone` 2) | 30 | 11 | 1.8 |
| The conversation's own previous request failed (`no_account` 2, `upstream_error` 2) | 4 | 2 | 0.3 |

Only the first row is a saving: a move after a failure is what CLIProxyAPI does too. That is $21.8 in 14 days, $10.9 a
week. Among Bots, 20 moves within the hour cost $2.4 (Q3), $1.2 a week. Bot moves after a gap of over an hour (15,
$8.1) are left out: a pin would not keep a cache over that gap (inference).

**Why (read in code).** Codex uses the same in-memory pins as Claude (`subscription/rank.go:190-204`). `warmFor` gives a
non-Claude runtime no warm window (`rank.go:38-44`), so a Codex pin never expires by time. It is still lost at a
restart, and dropped when the account goes into reserve while a sibling does not.

**Fix.** Widen #2547 (persist the pins; keep a warm conversation on its account unless that account fails) to the
`codex` runtime. Codex reports no cache writes, so a move costs the uncached read, not a rewrite: a small saving,
≈ $12 a week.

### 3. Narrow implementers on native agy Neon Medium

**Data.** Under the same reviewer, PRs by agy Neon Medium and by Opus get `incorrect` at about the same rate: 61 % vs
64 % from Codex, 17 % vs 19 % from Opus (Q6d). Per PR (Q6c, the table under "Quality per runtime and model" below),
agy Neon Medium's PRs took 1.94 review rounds against Opus's 2.36; their first verdict was `incorrect` on 47 % against
59 %, and their last verdict `correct` on 84 % against 90 %. Per succeeded `narrow` implementer Task (Q2d):

| Route | Tasks | $ p50 / p90 / mean | Task minutes p50 / p90 |
|---|---|---|---|
| agy Neon Medium | 104 | 1.88 / 4.26 / 2.13 | 23 / 112 |
| claude Opus 5.5 | 100 | 3.08 / 22.04 / 6.72 | 37 / 406 |
| codex GPT-6.2 Sol | 90 | 1.91 / 4.98 / 2.64 | 31 / 156 |
| claude Sonnet 5.5 | 35 | 0.46 / 1.86 / 0.78 | 17 / 63 |

agy-authored PRs had 0.69 "Fix the findings" Tasks per PR against Opus's 0.24 (Q6c). Opus authors more often fix in a
Task that is not written that way, so this count is not comparable (inference). 23 % of agy Neon Medium's Tasks were
canceled (32 of 137, Q6a). Q6f read them: they are coordinator decisions, not failures. 14 were canceled within a
minute of being created, several after the work was done, and 13 sit in runs with five or more cancels.

**The eval already ran (`evals/worker/README.md:46-54`).** On 2026-12-09, through the gateway rather than native agy:
Opus 9/9 and 9/9, Neon Medium 8/9 and 8/9, a difference inside the eval's ±24-point noise floor. A full run costs about
$1.1-$1.4 on Opus and $1.4-$1.7 on Neon Medium (`:65`), so the eval does not show the cost gap seen on real Tasks.

**Ceiling.** ≤ (6.72 − 2.13) × 50 Opus narrow Tasks a week ≈ $230. The figure is confounded, because the coordinator
sends harder Tasks to Opus.

**Fix.** Take the routing decision in #2498 with these baselines. If the owner wants the eval to tell the two apart,
it needs more cases first (25 cases × 2 samples gives about ±14, as the README says), run on native agy.

### 4. Reviewers disagree on the same authors

**Data.** Verdicts by reviewer route, 14 days (Q6b): Codex GPT-6.2 Sol 660 (62 % `incorrect`), Opus 5.5 131 (16 %),
omp DeepSeek v4.1 Flash 124 (16 %), agy Neon High 104 (33 %), omp hy4-flash-free 33 (15 %).

The coordinator sends a PR to a reviewer of another vendor, so the totals are confounded by who wrote the PR. Holding
the author fixed (Q6d; author = the route of the implementer Task whose result first names the PR, followed back
through `continues`; pairs with at least 15 verdicts and a known author):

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
of the new heads were found `incorrect` again. Findings with priorities (`review_findings`, Qfind) exist only since
2026-12-10 03:40 UTC: 15 from Codex (7 P1, 8 P2) and 8 from agy Neon High (2 P1, 6 P3), too few to grade.

**The reviewer eval already ran (`evals/reviewer/README.md:45-51`).** Baselines: Codex 7/8 and 7/8, Neon High 7/8 and
7/8, Opus 7/8 and 6/8, DeepSeek Flash 0/8 and 0/8. Its 8 cases are 6 planted defects and 2 correct controls, so a false
`incorrect` hardly scores.

Cost and time per reviewer Task (Q2d, `broad` / `narrow`): Codex $0.76 / $0.72 at a 9-minute p50; omp DeepSeek
$0.08 / $0.10 at 21-22 minutes; agy Neon High $1.53 / $1.62 at 11 / 8 minutes; Opus $1.28 / $1.44 at 13 / 9 minutes.
Native agy is the dearest reviewer per Task. It also reads more context per step: 117 k prompt tokens per step,
against Codex's 80 k and Opus's 59 k (Q2a).

**No money to save.** The one reviewer cheaper than Codex, DeepSeek Flash, fails the reviewer eval 0/8 twice, so moving
reviews to it would buy fewer fix rounds with bugs merged. The reviewers that score like Codex, Opus and Neon High,
cost about twice as much per review. What is left is time: if part of Codex's `incorrect` verdicts are false, each one
costs a fix round. PRs by Opus, mostly reviewed by Codex, took 2.36 rounds; PRs by Codex, reviewed by Opus, took 1.14
(Q6c). That gap is confounded by the reviewer and the author together, so it is not a saving.

**Fix (`measure`).** Add correct controls to `evals/reviewer` taken from PRs that the Codex reviewer failed and that
merged unchanged later, so that a false `incorrect` scores, and rerun it on Codex. This goes to #945, with #2516's rule
that a failure becomes an eval case.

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

**Rate-limited Dispatches (Q5, Q5b).** Over the whole window, 138 Codex (114 reviewer, 24 implementer) and 91 Opus
(75 implementer, 16 reviewer) Dispatches were rate-limited, counting those after which the Task ended. The Codex ones
used 10.4 h of their own run time, the Opus ones 17.6 h. After them, Tasks waited for their next Dispatch: Codex
reviewers 25.7 h when they resumed the same conversation (41 times, p50 15 min, p90 110 min), and 16.8 h when they
moved to another model (72 times, p50 0.1 min). Opus implementers waited 19.7 h, 65 times resuming the same
conversation (p50 22 min). Against all Dispatch time (Q4e: claude 544 h, codex 220 h, agy 96 h, omp 86 h), rate limits
cost Codex about a quarter of its time.

**Count only after the change (Q5c).** After #1947 went live, a Task waited longer than 10 minutes on the same
conversation 7 times, all on OpenCode Free reviewers on 12-05 (13.8 h). That route has had no Dispatch since 12-06. The
code still waits out a first rate limit of any length (`orchestration/rate_limit_chain.go:30-38`). The 10-minute cap
(`RateLimitEntryMaxWait`, `limits.go:79-86`) applies only to a streak of two or more. CLIProxyAPI, which that constant
cites, does not wait at all when `Retry-After` exceeds `maxWait` (`sdk/cliproxy/auth/conductor_selection.go:2082`,
`conductor_home.go:370`). Since nothing was seen on a paid route after #1947, this is a lead, not a finding.

**omp on Antigravity, 12-04 (finding 7, Q1-route).** 51 implementer and reviewer Dispatches (29 implementer, 22
reviewer), none succeeded: 45 `worker_error`, 3 rate-limited, 3 canceled. Their `worker_error`s used 5.1 h of their own
time and 3.3 h waiting before the next Dispatch (Q5). Most reported the bridge replaying earlier tool results. Issue
#1969 and PR #1972 fixed that, in v0.9.169. Six explorers that started at 17:13-17:37, right after v0.9.169, reported
that no tools were offered. Since then, one Dispatch has run with an `antigravity-subscription/` model, on 12-05, and
it succeeded. Under the count-after-the-change rule this costs nothing now.

**Lost Dispatches (Qlost).** Four Dispatches (11-27 to 12-03) were settled as `lost` 8.8 to 27 h after their last model
request: 61 h in all. The other lost Dispatches in the window settled within 25 minutes of their last activity, or
never started.

### Question 1: why agy through the gateway reads 77 % from cache

**Data (Q1a, Q1b).** By class, 14 days:

| Class | Requests | Prompt M | Read from cache | Uncached $ (at $2.85 a million) |
|---|---|---|---|---|
| Bots (Neon High and Medium, streamed), 12-04 to 12-08 | 1,066 | 65.8 | 84 % | ≈ 29 before #2317; ≈ 0.7 after |
| Eval runs on worker keys (Opus implementers running `evals/` for #945 and #2515), 12-09 | 3,627 | 58.0 | 61-76 % | ≈ 43 |
| External keys (dong-api, memoryos-staging, checks) | 483 | 11.1 | 3-78 % | ≈ 15 |
| omp workers, 12-04 and 12-05 | 359 | 0 | – | 0 (the bridge bug: no prompt counted) |

The 77 % is a traffic mix, not one fault.
- **Bots** read 84-85 %, although 690 of their 1,025 requests before #2317 changed account from the previous request.
  Google says the implicit cache is isolated per project and kept for up to 24 hours. Gemini 4 also keeps evicted
  prefixes on SSD for up to 12 hours (ai.google.dev "Context caching", read 2026-12-10). The rows do not say whether
  these accounts share a project (not measured).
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

**Verdict.** No fix. All the uncached Antigravity tokens through the gateway are worth about $88 in 14 days (Q1b), and
Bot traffic on agy has nearly stopped since 12-08 (16 requests). The reasoning loss on that route is #2537's.

### Question 2: native agy per request, per Dispatch and per Task

**How it was split.** agy reports usage once per ACP turn, read from the `session/prompt` answer across agy's own model
calls (`internal/node/agy/translate.go:612-631`, `turn.go:429`). The tokens cannot be split per model request. The
Dispatch's transcript (`dispatch_items`) gives its steps instead: a step starts at the first item that is not a tool
result after a tool result. On routes that go through the gateway, gateway requests per step are 0.96-1.63 for Claude,
0.95-1.54 for Codex and 1.34-1.53 for omp (Q2a). For agy, prompt tokens per step is therefore an estimate of tokens per
request, good to within about a factor of 1.6.

| Route | Dispatches | Steps p50 / p90 | Prompt M per Dispatch p50 / p90 | k tokens per step p50 | $ per Dispatch p50 |
|---|---|---|---|---|---|
| agy Neon Medium, implementer | 173 | 22 / 56 | 2.37 / 10.48 | 136 | 0.96 |
| agy Neon High, reviewer | 104 | 31 / 55 | 3.77 / 9.37 | 117 | 1.61 |
| claude Opus 5.5, implementer | 977 | 32 / 137 | 6.61 / 31.03 | 192 | 3.06 |
| claude Opus 5.5, reviewer | 131 | 33 / 58 | 2.14 / 4.93 | 59 | 1.40 |
| codex GPT-6.2 Sol, reviewer | 684 | 39 / 65 | 3.14 / 7.30 | 80 | 0.72 |
| codex GPT-6.2 Sol, implementer | 130 | 36 / 83 | 6.85 / 15.37 | 163 | 1.04 |
| claude Sonnet 5.5, implementer | 124 | 13 / 36 | 0.62 / 2.74 | 45 | 0.26 |
| omp DeepSeek v4.1 Flash, reviewer | 142 | 62 / 105 | 5.44 / 11.53 | 86 | 0.08 |

Results per Task are in findings 3 and 4, and in the quality tables below.
- **Loops.** The repeated-call share is 0.1 % on every agy route (Q2b). Polls are 3.3-3.6 % of agy implementers'
  calls and 10.0 % of agy Neon High reviewers' (Q2c), against 0-9.0 % on the other runtimes.
- **Prompt cuts (#2277).** Since #2285 went live, a prompt agy would cut is refused. One was refused after that, a
  363 kB folded prompt (Q4f).
- **Missing tokens.** agy Neon High implementers show $0 for their 34 Dispatches: most ran before #2118 recorded
  native turns.

### Quality per runtime and model (question 6)

**Task outcome by role, kind and first route (Q6a),** Tasks created in the window that ended, routes with at least 10.
Success is succeeded over succeeded plus failed; "fell back" is a Task whose later Dispatch ran another route.

| Role, kind | First route | Tasks | Succeeded | Failed | Canceled | Fell back | Success | Canceled |
|---|---|---|---|---|---|---|---|---|
| reviewer, broad | codex GPT-6.2 Sol | 461 | 439 | 3 | 19 | 48 | 99.3 % | 4.1 % |
| reviewer, narrow | codex GPT-6.2 Sol | 332 | 308 | 2 | 22 | 40 | 99.4 % | 6.6 % |
| reviewer, narrow | claude Opus 5.5 | 116 | 113 | 0 | 3 | 1 | 100 % | 2.6 % |
| reviewer, broad | claude Opus 5.5 | 18 | 14 | 0 | 4 | 7 | 100 % | 22.2 % |
| reviewer, broad | omp DeepSeek v4.1 Flash | 72 | 66 | 0 | 6 | 1 | 100 % | 8.3 % |
| reviewer, narrow | omp DeepSeek v4.1 Flash | 47 | 44 | 0 | 3 | 0 | 100 % | 6.4 % |
| reviewer, narrow | omp hy4-flash-free | 24 | 21 | 0 | 3 | 0 | 100 % | 12.5 % |
| reviewer, broad | agy Neon High | 67 | 65 | 0 | 2 | 2 | 100 % | 3.0 % |
| reviewer, narrow | agy Neon High | 14 | 13 | 0 | 1 | 0 | 100 % | 7.1 % |
| implementer, broad | claude Opus 5.5 | 360 | 309 | 3 | 48 | 13 | 99.0 % | 13.3 % |
| implementer, narrow | claude Opus 5.5 | 108 | 100 | 1 | 7 | 0 | 99.0 % | 6.5 % |
| implementer, narrow | agy Neon Medium | 137 | 104 | 1 | 32 | 7 | 99.0 % | 23.4 % |
| implementer, narrow | agy Neon High | 22 | 18 | 0 | 4 | 3 | 100 % | 18.2 % |
| implementer, narrow | codex GPT-6.2 Sol | 95 | 90 | 0 | 5 | 25 | 100 % | 5.3 % |
| implementer, narrow | claude Sonnet 5.5 | 39 | 35 | 0 | 4 | 4 | 100 % | 10.3 % |
| implementer, quick | claude Sonnet 5.5 | 58 | 52 | 0 | 6 | 1 | 100 % | 10.3 % |
| explorer, broad | claude Sonnet 5.5 | 39 | 36 | 0 | 3 | 3 | 100 % | 7.7 % |
| explorer, narrow | claude Sonnet 5.5 | 29 | 27 | 0 | 2 | 0 | 100 % | 6.9 % |

Success does not tell routes apart: a Task that fails on one route is retried on another. What does is the fallback
share: 26 % of Codex narrow implementer Tasks and 11 % of Codex reviewer Tasks ended on another route, mostly after a
rate limit (Q5).

**Review rounds per PR, fix rounds and `incorrect` verdicts by author route (Q6c),** PRs whose first verdict is in the
window. A round is a verdict that is not `blocked`; fix Tasks are implementer Tasks whose spec starts "Fix the
findings" and names the PR.

| Author route | PRs | Review rounds per PR, mean / p50 / p90 | Fix Tasks per PR | First verdict `incorrect` | Last verdict `correct` |
|---|---|---|---|---|---|
| claude Opus 5.5 | 188 | 2.36 / 2 / 4 | 0.24 | 59 % | 90 % |
| codex GPT-6.2 Sol | 57 | 1.14 / 1 / 2 | 0 | 16 % | 96 % |
| agy Neon Medium | 51 | 1.94 / 2 / 4 | 0.69 | 47 % | 84 % |
| claude Sonnet 5.5 | 37 | 1.68 / 2 / 3 | 0.14 | 62 % | 81 % |
| agy Neon High | 15 | 1.87 / 1 / 3 | 0 | 47 % | 80 % |
| author not found | 182 | 1.87 / 1 / 3 | 0.09 | 49 % | 82 % |

The author route decides the reviewer (another vendor), so these rows mix the author's quality with the reviewer's
strictness: Codex-authored PRs go to Opus, which says `incorrect` less often (finding 4). Within one reviewer, Q6d
above is the fairer comparison. omp DeepSeek authored 2 PRs, too few to show. "Author not found" PRs are those whose
implementer Task result names no PR URL (for example PRs opened by Bots).

### Speed (question 4)

Time to first token (`ttft_ms`) runs from the gateway receiving the request to the first chunk it sends the client
(`modelgateway/usage.go:115-121`). It therefore includes gateway retries and account selection. Total time is
`duration_ms` (`chat.go:406, 488`). Answered streamed requests, worker and Bot classes with at least 150 requests (Q4a):

| Provider, model, class | Requests | TTFT s p50 / p90 / p99 | Total s p50 / p90 / p99 |
|---|---|---|---|
| Claude Opus 5.5, implementers | 60,829 | 1.9 / 3.9 / 9.8 | 4.9 / 15.1 / 47.6 |
| Claude Opus 5.5, Bots | 22,655 | 3.0 / 8.9 / 22.2 | 5.0 / 12.0 / 34.1 |
| Claude Opus 5.5, reviewers | 4,712 | 1.4 / 3.0 / 9.1 | 4.2 / 11.5 / 27.8 |
| Claude Opus 5.5, architects | 1,192 | 2.0 / 3.4 / 9.3 | 4.2 / 15.9 / 65.0 |
| Claude Fable 5.2, architects | 1,906 | 1.1 / 2.0 / 9.2 | 5.4 / 32.0 / 185.0 |
| Claude Sonnet 5.5, explorers | 3,034 | 1.4 / 2.8 / 6.6 | 4.2 / 11.2 / 38.4 |
| Claude Sonnet 5.5, implementers | 2,653 | 1.5 / 2.7 / 5.9 | 3.2 / 7.0 / 17.6 |
| Codex GPT-6.2 Sol, reviewers | 27,266 | 3.6 / 11.0 / 18.7 | 9.2 / 21.1 / 44.2 |
| Codex GPT-6.2 Sol, implementers | 9,681 | 3.4 / 8.8 / 15.2 | 6.2 / 14.7 / 40.3 |
| Codex GPT-6.2 Sol, Bots | 865 | 2.5 / 6.7 / 14.0 | 6.0 / 11.8 / 24.7 |
| OpenCode Go DeepSeek v4.1 Flash, omp reviewers | 13,458 | 2.5 / 4.5 / 24.2 | 5.9 / 24.5 / 65.3 |
| OpenCode Go DeepSeek v4.1 Flash, omp implementers | 2,887 | 2.4 / 3.4 / 4.8 | 4.4 / 11.9 / 39.2 |
| OpenCode Go DeepSeek v4.1 Flash, Bots | 800 | 2.1 / 3.2 / 13.1 | 4.0 / 9.4 / 34.8 |
| OpenCode Go hy4-flash-free, omp reviewers | 4,456 | 3.9 / 5.6 / 7.8 | 5.5 / 7.8 / 16.8 |
| Antigravity Neon High, Bots | 1,036 | 7.9 / 11.9 / 25.1 | 18.7 / 26.7 / 54.8 |
| Antigravity Neon High, omp implementers (12-04) | 184 | 6.2 / 10.4 / 22.9 | 29.8 / 84.1 / 591.1 |
| Antigravity Neon High, omp reviewers (12-04) | 151 | 5.7 / 7.8 / 11.2 | 33.7 / 84.7 / 550.0 |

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
| claude Sonnet 5.5, explorer | 70 | 5.7 / 40.7 / 229.3 |
| omp hy4-flash-free, reviewer | 36 | 14.3 / 24.2 / 31.1 |
| agy Neon High, implementer | 34 | 27.5 / 44.6 / 53.6 |
| omp DeepSeek v4.1 Flash, implementer | 27 | 23.5 / 54.1 / 78.8 |
| claude Opus 5.5, architect | 17 | 8.7 / 23.9 / 26.3 |
| claude Fable 5.2, architect | 10 | 35.7 / 55.6 / 55.6 |

Share of time in retries, 429 waits and cooldowns:
- **Gateway retries (Q4g).** Streamed requests answered on a later attempt (`attempts > 1`): Codex 797, OpenCode Go 214,
  Antigravity 12, Claude 2. Their time to first token adds up to 1.1 h in 14 days.
- **Client 429 waits.** 8.6 h in all (Q4b).
- **Rate-limited Dispatches** (Q5): the large one, above.
- **Cooldowns** (account rests) have no duration on any row, so they show only as the refusals below.

**Timeouts (harness-audit H3, `skills/claude-api/shared/harness-audit.md:116` at `c82f95b`).** H3 treats a per-request
timeout as a value to measure, not to change. The gateway has four: `firstEventTimeout` 60 s (`first_event.go:28`,
never on the last attempt), `responseHeaderTimeout` 2 min, `DefaultStreamIdleTimeout` 5 min and
`wholeChatHeaderTimeout` 5 min (`chat.go:49-56`). Q4d:
- 60 Claude, 11 Codex and 10 OpenCode Go streamed answers had a first token after more than 60 s. They were last
  attempts, which are not cut.
- `serve.log` has 1 `no first event` cut in the window.
- 12 OpenCode Go whole (non-streamed) answers failed at 300 s; 4 Codex and 9 OpenCode Go failures sit at 120 s.

The limits fire rarely, so no value is proposed. LiteLLM exports the same two latencies per deployment
(`litellm_llm_api_latency_metric` and `litellm_llm_api_time_to_first_token_metric`,
`litellm/integrations/prometheus.py:849-867` at `2eb1421`), plus its own overhead (`litellm_overhead_latency_metric`,
`:1129`). Hypomnema records the first two per row. It has no overhead or queue figure, because it does not queue.

### Question 5: failures that cost time

- **Refused with no free account (Q4c).** 4,047 rows: OpenCode Go 2,242, Codex 1,126, OpenCode Free 483, Claude 141,
  Antigravity 55. Their cost in time is the waits and the rate-limited Dispatches above.
- **Dispatches that failed in the worker** (`worker_error`, Q5), with their own run time: omp on Antigravity 51
  (finding 7: 45 implementer and reviewer, 6 explorer; 5.2 h), Codex reviewers 28 (2.3 h), Opus 26 (7.3 h), agy Neon
  Medium 6 (6.8 h).
- **Fallbacks to another runtime.** The "fell back" column of Q6a: Codex reviewers 88, Codex implementers 25, Opus
  implementers 13, Opus reviewers 8, agy Neon Medium 7, Sonnet 8.

## Not measured, with the reason

- **agy tokens per model request.** agy reports a turn's total only (`translate.go:612-631`). The split per step above is
  an estimate.
- **Native agy Neon High implementer cost before #2118 went live.** No `worker` rows existed before it.
- **Queue wait inside the gateway for a free account.** There is none: the gateway refuses at once. Client-side waits
  are measured instead (Q4b).
- **Retries inside the Claude Code and Codex CLIs** that never reach the gateway. They are not visible.
- **Cooldown durations.** No row or log line records how long an account rested.
- **Which reviewer is right (finding 4).** The rows hold verdicts, not truth, and the reviewer eval has too few
  correct controls to score a false `incorrect`.
- **Review rounds and fix rounds normalised by the reviewer.** Each PR's reviewer depends on its author's vendor, so
  Q6c cannot hold the reviewer fixed. Q6d holds it fixed per verdict instead.
- **Whether the Antigravity accounts share a Google project** (the implicit cache is per project). It is not in the
  database.
- **Time to first token for whole (non-streamed) answers.** None by definition: 8,433 Codex rows and most of the eval
  rows.
- **#2537's lost reasoning on the agy Bot route.** It is a quality loss with no row to count.

## Where each finding goes

| Finding | Issue |
|---|---|
| 1. Polling in workers | #2498: data, no new issue |
| 2. Codex moves between accounts | #2547: widen to the `codex` runtime |
| 3. Narrow implementers on agy Neon Medium | #2498: route and effort per role, with `evals/worker`'s baselines |
| 4. Reviewers disagree | #945, with #2516: correct controls in the reviewer eval, rerun on Codex |
| 5. Waits for OpenCode Go accounts | None (capacity) |
| 6. First rate limit waited out | None now; a new issue if it is seen on a paid route |
| 7. omp on Antigravity, 12-04 | None (fixed by #1972) |
| Question 1, the 77 % | None; #2537 owns the Bot route |
| H3 timeouts | None |

## Queries

All ran on zm as this one script, with `python3`, read only, on 2026-12-10 at about 06:30 UTC (SHA-256 of the script
`88f7fb379d1f24933b0631774c031babe55c5cc134af78aa3d7a28ea6b5e1d6f`). Each block prints its header and then the rows
the tables above are taken from. The window's end is fixed, so later rows do not change the figures.

```python
import sqlite3, collections, datetime, re, statistics, json, hashlib
c = sqlite3.connect("file:/home/dat/hypomnema-cp/data/hypomnema.db?mode=ro", uri=True)
ms = lambda s: int(datetime.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000)
now = ms("2026-12-10T04:32:00Z"); since = now - 14 * 86400 * 1000
def q(xs, p): xs = sorted(xs); return xs[min(len(xs) - 1, int(p * len(xs)))] if xs else 0
def pct(xs, f=lambda v: round(v / 1000, 1)): return tuple(f(q(xs, p)) for p in (0.5, 0.9, 0.99)) if xs else None
def short(m): return (m or '?').split('/')[-1]
CLS = """case when k.dispatch_id is not null then 'w:'||coalesce(t.profile,'?')
              when k.bot_id is not null then 'bot' when k.chat_id is not null or k.deleted_chat_id is not null then 'chat' else 'other' end"""
JOIN = """from gateway_usage u left join gateway_keys k on k.id = u.key_id left join dispatches d on d.id = k.dispatch_id
          left join tasks t on t.id = d.task_id left join conversations cv on cv.id = d.conversation_id"""
# Route of a Task: the runtime and model of its first succeeded Dispatch (Q6b-Q6g, Qfind) or of its first Dispatch (Q6a, Q2d).
route = {}
for tid, rt, m in c.execute("""select d.task_id, coalesce(cv.runtime,'?'), coalesce(d.model,'?') from dispatches d
        left join conversations cv on cv.id = d.conversation_id where d.status = 'succeeded' order by d.created_at"""):
    route.setdefault(tid, (rt, short(m)))
first, last = {}, {}
for tid, rt, m in c.execute("""select d.task_id, coalesce(cv.runtime,'?'), d.model from dispatches d
        left join conversations cv on cv.id = d.conversation_id order by d.created_at"""):
    first.setdefault(tid, (rt, short(m))); last[tid] = (rt, short(m))
cont = dict(c.execute("select id, continues from tasks where continues is not null"))
def root(t):
    seen = set()
    while t in cont and t not in seen: seen.add(t); t = cont[t]
    return t
url = re.compile(r"https://(?:github\.com|[\w.-]+)/[\w.-]+/[\w.-]+/(?:pull|-/merge_requests)/\d+", re.I)
starts = [ms(re.search(r"time=(\S+)", l).group(1)) for l in open("/home/dat/hypomnema-cp/serve.log", errors="replace")
          if "event=platform.server.started" in l]

print("# Q4a: TTFT and total time (s) of answered streamed requests by provider, model, class and runtime (>= 150 requests).")
g = collections.defaultdict(lambda: ([], []))
for p, m, cl, rt, tt, du in c.execute(f"""select u.provider, u.upstream_model, {CLS}, coalesce(cv.runtime,''), u.ttft_ms, u.duration_ms {JOIN}
        where u.created_at > ? and u.created_at <= ? and u.source = 'gateway' and u.outcome = 'ok' and u.stream = 1""", (since, now)):
    if tt is not None: g[(p, m, cl, rt)][0].append(tt)
    g[(p, m, cl, rt)][1].append(du)
for k, (tt, du) in sorted(g.items(), key=lambda x: -len(x[1][1])):
    if len(du) >= 150: print(k, len(du), "ttft", pct(tt), "total", pct(du))

print("# Q4e-detail: Dispatch wall time (started -> settled, minutes) and created -> started (s), succeeded Dispatches.")
g = collections.defaultdict(lambda: ([], [], [0, 0]))
for rt, m, pr, st, cr, sa, se in c.execute("""select coalesce(cv.runtime,'?'), d.model, t.profile, d.status, d.created_at, d.started_at, d.settled_at
    from dispatches d join tasks t on t.id = d.task_id left join conversations cv on cv.id = d.conversation_id
    where d.created_at > ? and d.created_at <= ?""", (since, now)):
    k = (rt, short(m), pr); g[k][2][0] += 1
    if st != 'succeeded' or not sa or not se: continue
    g[k][2][1] += 1; g[k][0].append(se - sa); g[k][1].append(sa - cr)
for k, (w, s, n) in sorted(g.items(), key=lambda x: -x[1][2][0]):
    if n[0] >= 10: print(k, "all/succeeded", n, "wall", pct(w, lambda v: round(v / 60000, 1)), "to start", pct(s, lambda v: round(v / 1000)))

print("# Q4e: Dispatch wall hours and created -> started hours by runtime, every status.")
print(c.execute("""select coalesce(cv.runtime,'?'), count(*), round(sum(d.settled_at-d.started_at)/3.6e6,1), round(sum(d.started_at-d.created_at)/3.6e6,1)
   from dispatches d left join conversations cv on cv.id=d.conversation_id where d.created_at>? and d.created_at<=?
   and d.started_at is not null and d.settled_at is not null group by 1""", (since, now)).fetchall())

print("# Q1-route: every Dispatch on omp + Antigravity or OpenCode Free, by day, model, profile, status and failure class.")
g = collections.Counter()
for m, pr, st, fc, ca in c.execute("""select d.model, t.profile, d.status, coalesce(d.failure_class,''), d.created_at
    from dispatches d join tasks t on t.id=d.task_id where d.created_at > ? and d.created_at <= ?
    and (d.model like 'antigravity-subscription/%' or d.model like 'opencode-free/%')""", (since, now)):
    g[(datetime.datetime.utcfromtimestamp(ca / 1000).date().isoformat(), m, pr, st, fc)] += 1
for k, n in sorted(g.items()): print(k, n)

print("# Q6a: Tasks in the window by profile, kind and first route; success = succeeded / (succeeded + failed);")
print("#      fellback = a later Dispatch ran another route. Routes with >= 10 Tasks.")
g = collections.defaultdict(collections.Counter)
for tid, pr, kind, st in c.execute("""select id, profile, kind, status from tasks where created_at > ? and created_at <= ?
        and status in ('succeeded','failed','canceled')""", (since, now)):
    if tid in first:
        g[(pr, kind) + first[tid]][st] += 1
        if last[tid] != first[tid]: g[(pr, kind) + first[tid]]['fellback'] += 1
for k, n in sorted(g.items(), key=lambda x: -sum(x[1][s] for s in ('succeeded', 'failed', 'canceled'))):
    tot = n['succeeded'] + n['failed'] + n['canceled']
    if tot >= 10: print(k, tot, "succeeded", n['succeeded'], "failed", n['failed'], "canceled", n['canceled'], "fellback", n['fellback'],
                        "success %", round(100 * n['succeeded'] / max(1, n['succeeded'] + n['failed']), 1), "cancel %", round(100 * n['canceled'] / tot, 1))

print("# Q6b: verdicts in the window by reviewer route.")
g = collections.defaultdict(collections.Counter)
for tid, v in c.execute("select task_id, verdict from review_verdicts where created_at > ? and created_at <= ?", (since, now)):
    g[route.get(tid, ('?', '?'))][v] += 1
for k, n in sorted(g.items(), key=lambda x: -sum(x[1].values())):
    tot = sum(n[v] for v in n if v != 'blocked'); print(k, dict(n), "incorrect %", round(100 * n['incorrect'] / max(1, tot)))

print("# Q6c: per PR whose first verdict is in the window, by author route: PRs, review rounds (verdicts) per PR mean / p50 / p90,")
print("#      'Fix the findings' Tasks per PR mean, first verdict incorrect %, last verdict correct %.")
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
for k, (n, rounds, fx, fi, lc) in sorted(agg.items(), key=lambda x: -x[1][0]):
    print(k, n, "rounds", round(statistics.mean(rounds), 2), q(rounds, .5), q(rounds, .9), "fix Tasks", round(statistics.mean(fx), 2),
          "first incorrect %", round(100 * fi / n), "last correct %", round(100 * lc / n))

print("# Q6d: verdicts in the window by (author route, reviewer route).")
x = collections.defaultdict(collections.Counter)
for tid, pr, v in c.execute("""select task_id, pull_request, verdict from review_verdicts where verdict != 'blocked'
        and created_at > ? and created_at <= ?""", (since, now)):
    a = author.get(pr.lower()); x[(route.get(a, ('?', '?')) if a else ('unknown', ''), route.get(tid, ('?', '?')))][v] += 1
for k, n in sorted(x.items(), key=lambda y: -sum(y[1].values())):
    tot = sum(n.values())
    if tot >= 15: print(k, tot, "incorrect %", round(100 * n['incorrect'] / tot))

print("# Q6g: after an `incorrect` in the window, the PR's next verdict: at a new head or the same head, and what it said.")
pr_v = collections.defaultdict(list)
for t, pr, h, v, at in c.execute("select task_id, lower(pull_request), head_sha, verdict, created_at from review_verdicts where verdict!='blocked' order by created_at"):
    pr_v[pr].append((t, h, v, at))
agg = collections.defaultdict(collections.Counter)
for pr, vs in pr_v.items():
    for i, (t, h, v, at) in enumerate(vs):
        if v != 'incorrect' or not (since < at <= now): continue
        nx = vs[i + 1] if i + 1 < len(vs) else None
        agg[route.get(t, ('?', '?'))]['no later verdict' if nx is None else ('new head' if nx[1] != h else 'same head') + ' -> ' + nx[2]] += 1
for k, n in sorted(agg.items(), key=lambda y: -sum(y[1].values())): print(k, dict(n))

print("# Qfind: review_findings in the window by reviewer route and priority, with the first one's time.")
g = collections.defaultdict(collections.Counter)
for tid, p, at in c.execute("select task_id, priority, created_at from review_findings where created_at > ? and created_at <= ?", (since, now)):
    g[route.get(tid, ('?', '?'))][p or '(none)'] += 1
print(dict((k, dict(v)) for k, v in g.items()), c.execute("select min(created_at) from review_findings").fetchone())

print("# Q6f: canceled Tasks whose first Dispatch ran on native agy Neon Medium: minutes from creation to cancel, last Dispatch, run's cancels.")
for tid, ca, cr, fa, rid in c.execute("""select t.id, t.created_at, t.cancel_requested_at, t.finished_at, t.run_id from tasks t
     where t.status='canceled' and t.created_at>? and t.created_at<=?
     and (select d.model from dispatches d where d.task_id=t.id order by d.created_at limit 1) = 'gemini-4-neon-medium'""", (since, now)):
    d = c.execute("select status, stop_reason, substr(activity,1,80) from dispatches where task_id=? order by created_at desc limit 1", (tid,)).fetchone()
    same = c.execute("select count(*) from tasks where run_id=? and status='canceled'", (rid,)).fetchone()[0]
    print(round(((cr or fa) - ca) / 6e4), d, same)

print("# Q2d: per succeeded Task by role, kind and first route: $ p50 / p90 / mean of all its Dispatches, Task minutes p50 / p90 (>= 10 Tasks).")
cost = {r[0]: r[1:] for r in c.execute("""select d.task_id, sum(coalesce(u.cost_micros,0))/1e6, sum(u.prompt_tokens) from gateway_usage u
   join gateway_keys k on k.id=u.key_id join dispatches d on d.id=k.dispatch_id where u.created_at>? group by 1""", (since - 86400e3,))}
g = collections.defaultdict(lambda: ([], [], []))
for tid, pr, kind, ca, fa in c.execute("select id, profile, kind, created_at, finished_at from tasks where status='succeeded' and created_at>? and created_at<=?", (since, now)):
    if tid in first:
        k = (pr, kind) + first[tid]; d, p = cost.get(tid, (0, 0))
        g[k][0].append(d); g[k][1].append(p or 0); g[k][2].append((fa - ca) if fa else 0)
for k, (d, p, t) in sorted(g.items(), key=lambda x: -len(x[1][0])):
    if len(d) >= 10: print(k, len(d), "$", round(q(d, .5), 2), round(q(d, .9), 2), round(statistics.mean(d), 2), "min", round(q(t, .5) / 6e4), round(q(t, .9) / 6e4))

print("# Q2a: per succeeded Dispatch by route: steps p50 / p90, gateway requests per step, prompt M per Dispatch p50 / p90,")
print("#      k prompt tokens per step p50, $ per Dispatch p50 (>= 30 Dispatches).")
ds = c.execute("""select d.id, coalesce(cv.runtime,'?'), coalesce(d.model,'?'), t.profile from dispatches d join tasks t on t.id=d.task_id
   left join conversations cv on cv.id=d.conversation_id where d.status='succeeded' and d.created_at>? and d.created_at<=?""", (since, now)).fetchall()
gw = {r[0]: r[1:] for r in c.execute("""select k.dispatch_id, count(*), sum(u.prompt_tokens), sum(coalesce(u.cost_micros,0))/1e6 from gateway_usage u
   join gateway_keys k on k.id=u.key_id where k.dispatch_id is not null and u.outcome='ok' and u.created_at>? group by 1""", (since,))}
g = collections.defaultdict(lambda: ([], [], [], [], []))
for did, rt, m, pr in ds:
    steps, prev = 0, 'tool_result'
    for kd, in c.execute("select kind from dispatch_items where dispatch_id=? order by seq", (did,)):
        if kd != 'tool_result' and prev == 'tool_result': steps += 1
        prev = kd if kd in ('tool_result', 'tool_call') else 'x'
    n, p, usd = gw.get(did, (0, 0, 0)); x = g[(rt, short(m), pr)]
    x[0].append(steps); x[2].append(p or 0); x[4].append(usd or 0)
    if steps: x[1].append(n / steps); x[3].append((p or 0) / steps)
for k, (st, rps, p, tps, usd) in sorted(g.items(), key=lambda y: -len(y[1][0])):
    if len(st) >= 30: print(k, len(st), "steps", q(st, .5), q(st, .9), "req/step", round(statistics.mean(rps), 2) if rps else None,
                            "prompt M", round(q(p, .5) / 1e6, 2), round(q(p, .9) / 1e6, 2), "k/step", round(q(tps, .5) / 1e3), "$", round(q(usd, .5), 2))

print("# Q2b: identical non-poll calls (tool and full input, hashed) beyond their second, as a share of all calls, by route.")
POLL = re.compile(r"gh (pr checks|run (view|list))|glab ci (status|view|list)|^\S+ \{\"command\": \"sleep \d+\"|manage_task.*status|command_status|^wait ", re.I)
g = collections.defaultdict(lambda: [0, 0])
for did, rt, m, pr in ds:
    sig, calls = collections.Counter(), 0
    for data, in c.execute("select data from dispatch_items where dispatch_id=? and kind='tool_call' order by seq", (did,)):
        calls += 1; j = json.loads(data); txt = j.get('tool', '') + ' ' + json.dumps(j.get('input'), sort_keys=True)
        if not POLL.search(txt): sig[hashlib.md5(txt.encode()).hexdigest()] += 1
    x = g[(rt, short(m), pr)]; x[0] += calls; x[1] += sum(max(0, n - 2) for n in sig.values())
for k, (calls, ex) in sorted(g.items(), key=lambda y: -y[1][0]):
    if calls >= 1000: print(k, calls, "repeated %", round(100 * ex / calls, 1))

print("# Q2c: poll calls by route: share of calls, polls beyond a Dispatch's second, each priced as one request reading the")
print("#      Dispatch's mean prompt from cache, and Dispatches with more than 10 polls. Native agy rows are one per Dispatch: not priced.")
READ = {'claude-opus-5-5': .20, 'gpt-6.2-sol': .10, 'claude-sonnet-5-5': .10}  # cache_read in prices/prices.json, $ a million
g = collections.defaultdict(lambda: [0, 0, 0, 0.0, 0])
for did, rt, m, pr in ds:
    calls = [json.loads(data) for data, in c.execute("select data from dispatch_items where dispatch_id=? and kind='tool_call'", (did,))]
    polls = sum(1 for j in calls if POLL.search(j.get('tool', '') + ' ' + json.dumps(j.get('input'), sort_keys=True)))
    extra = max(0, polls - 2); n, p = gw.get(did, (0, 0, 0))[:2]
    usd = 0 if rt == 'agy' or not n else extra * (p or 0) / n * READ.get(short(m), 0) / 1e6
    x = g[(rt, short(m), pr)]; x[0] += len(calls); x[1] += polls; x[2] += extra; x[3] += usd; x[4] += polls > 10
for k, (calls, polls, extra, usd, many) in sorted(g.items(), key=lambda y: -y[1][3]):
    if calls >= 1000: print(k, "poll %", round(100 * polls / calls, 1), "beyond second", extra, "$", round(usd, 1), ">10 polls", many)

print("# Q3c: Codex cache read share, gateway rows answered ok, by class.")
print(c.execute(f"""select {CLS}, count(*), round(sum(u.cached_tokens)*100.0/sum(u.prompt_tokens),1) {JOIN} where u.provider='codex-subscription'
   and u.source='gateway' and u.outcome='ok' and u.created_at>? and u.created_at<=? group by 1""", (since, now)).fetchall(),
   c.execute("""select round(sum(cached_tokens)*100.0/sum(prompt_tokens),1) from gateway_usage where provider='codex-subscription'
   and source='gateway' and outcome='ok' and created_at>? and created_at<=?""", (since, now)).fetchone())

print("# Q3: Codex conversations request by request: account moved from the previous request, gap, restart between; a request is")
print("#     cold when its prompt is >= 20 k, not under 90 % of the previous, and over half uncached. $ at $1.90 a million.")
rows = c.execute("""select coalesce(k.dispatch_id, k.chat_id, k.deleted_chat_id, u.key_id), u.created_at - u.duration_ms, u.created_at, u.account_id,
     u.prompt_tokens, u.cached_tokens, case when k.dispatch_id is not null then 'w' when k.bot_id is not null then 'bot' else 'o' end
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'codex-subscription' and u.outcome = 'ok' and u.prompt_tokens > 0
     and u.created_at > ? and u.created_at <= ? order by 1, 2""", (since, now)).fetchall()
last_r, out = {}, collections.defaultdict(lambda: [0, 0, 0])
for own, st, end, acc, p, cr, cls in rows:
    pv = last_r.get(own); last_r[own] = (end, acc, p)
    if pv is None: continue
    moved = pv[1] != acc
    key = (cls, 'moved' if moved else 'same', 'gap>1h' if st - pv[0] > 3600e3 else 'gap<=1h',
           'restart' if moved and any(pv[0] < s < st for s in starts) else '')
    out[key][0] += 1
    if p >= 20000 and p >= 0.9 * pv[2] and (p - cr) > 0.5 * p: out[key][1] += 1; out[key][2] += p - cr
for k, (n, cold, unc) in sorted(out.items()): print(k, n, "cold", cold, "uncached M", round(unc / 1e6, 1), "$", round(unc * 1.9 / 1e6, 1))

print("# Q3b: Codex worker moves within the hour, by cause: the conversation's own previous request failed, or the old account")
print("#      failed in the 10 min before, else none seen; with the cold ones (as in Q3) and their uncached $ at $1.90 a million.")
rows = c.execute("""select k.dispatch_id, u.created_at - u.duration_ms, u.created_at, u.account_id, u.outcome, u.prompt_tokens, u.cached_tokens
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'codex-subscription' and k.dispatch_id is not null
     and u.created_at > ? and u.created_at <= ? order by 1, 2""", (since, now)).fetchall()
last_ok, last_any, why = {}, {}, collections.defaultdict(lambda: [0, 0, 0])
for own, st, end, acc, oc, p, cr in rows:
    if oc != 'ok' or not acc: last_any[own] = (end, acc, oc); continue
    pv, la = last_ok.get(own), last_any.get(own); last_ok[own] = (end, acc, p); last_any[own] = (end, acc, 'ok')
    if pv is None or pv[1] == acc or st - pv[0] > 3600e3 or not p: continue
    old = c.execute("""select outcome from gateway_usage where account_id=? and created_at between ? and ? and outcome!='ok' limit 1""",
                    (pv[1], st - 600e3, st)).fetchone()
    w = why['own previous failed: ' + la[2] if la and la[2] != 'ok' else ('old account failed: ' + old[0] if old else 'no failure seen')]
    w[0] += 1
    if p >= 20000 and p >= 0.9 * pv[2] and (p - cr) > 0.5 * p: w[1] += 1; w[2] += p - cr
for k, (n, cold, unc) in sorted(why.items(), key=lambda y: -y[1][0]): print(k, n, "cold", cold, "$", round(unc * 1.9 / 1e6, 1))

print("# Q1a: Antigravity rows through the gateway by class, model and stream: requests, prompt M, cache read share, $.")
print(c.execute(f"""select {CLS}, u.upstream_model, u.stream, count(*), sum(u.prompt_tokens)/1e6,
     round(sum(u.cached_tokens)*1.0/max(1,sum(u.prompt_tokens)),3), sum(coalesce(u.cost_micros,0))/1e6 {JOIN}
     where u.provider='antigravity-subscription' and u.source='gateway' and u.outcome='ok' and u.created_at>? and u.created_at<=?
     group by 1,2,3 order by 5 desc""", (since, now)).fetchall())

print("# Q1b: Antigravity gateway requests by conversation (a Bot's chat, else the key), each one's uncached part by cause,")
print("#      before and after #2317 (v0.9.183): requests, prompt M, uncached M, over half uncached, $ at Gemini 4 Neon's $3 input less $0.15 read.")
SESS = ms("2026-12-08T01:59:11Z")
rows = c.execute("""select case when k.bot_id is not null then 'bot' when k.dispatch_id is not null then 'eval(worker key)' else 'other key' end,
     coalesce(k.chat_id, k.deleted_chat_id, u.key_id), u.created_at - u.duration_ms, u.created_at, u.account_id, u.prompt_tokens, u.cached_tokens, u.upstream_model
     from gateway_usage u join gateway_keys k on k.id = u.key_id where u.provider = 'antigravity-subscription' and u.source = 'gateway' and u.outcome = 'ok'
     and u.prompt_tokens > 0 and u.created_at > ? and u.created_at <= ? order by 2, 3""", (since, now)).fetchall()
last_r, agg = {}, collections.defaultdict(lambda: [0, 0, 0, 0])
for cls, own, st, end, acc, p, cr, m in rows:
    pv = last_r.get(own); last_r[own] = (end, acc, p, m)
    why_ = ("first request" if pv is None else "model changed" if pv[3] != m else "gap > 5 min" if st - pv[0] > 300e3
           else "account changed" if pv[1] != acc else "prompt shrank" if p < 0.6 * pv[2] else "same account, gap <= 5 min")
    a = agg[(cls, 'after #2317' if st >= SESS else 'before', why_)]; a[0] += 1; a[1] += p; a[2] += p - cr; a[3] += (p - cr) > 0.5 * p
for k, (n, p, unc, cold) in sorted(agg.items()): print(k, n, round(p / 1e6, 1), round(unc / 1e6, 1), cold, "$", round(unc * 2.85 / 1e6, 1))

print("# Q4b: waits for a free account: a key's first no_account row after an ok, to its next ok row on the same provider (<= 30 min):")
print("#      waits, p50 / p90 / p99 s, total h, gave up.")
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
for k in sorted(set(waits) | set(gave), key=lambda y: -len(waits.get(y, []))):
    w = waits.get(k, []); print(k, len(w), pct(w, lambda v: round(v / 1000)), round(sum(w) / 3.6e6, 1), gave[k])

print("# Q4c: gateway rows refused with no free account, by provider.")
print(c.execute("""select provider, count(*) from gateway_usage where outcome='no_account' and created_at>? and created_at<=?
   group by 1 order by 2 desc""", (since, now)).fetchall())

print("# Q4g: gateway retries: streamed answers on a later attempt, and their TTFT hours.")
print(c.execute("""select provider, count(*), sum(attempts>1), round(sum(case when attempts>1 then ttft_ms end)/3.6e6,2) from gateway_usage
   where created_at>? and created_at<=? and outcome='ok' and stream=1 group by 1 having sum(attempts>1)>0""", (since, now)).fetchall())

print("# Q4d (H3): requests near the gateway's limits.")
print(c.execute("""select provider, stream, count(*), sum(ttft_ms>30000), sum(ttft_ms>60000), max(ttft_ms)/1000, sum(duration_ms>120000),
   sum(duration_ms>300000), max(duration_ms)/1000, sum(outcome!='ok' and duration_ms between 59000 and 61500),
   sum(outcome!='ok' and duration_ms between 119000 and 121500), sum(outcome!='ok' and duration_ms between 299000 and 301500)
   from gateway_usage where created_at>? and created_at<=? and source='gateway' and provider in
   ('claude-subscription','codex-subscription','opencode-go','antigravity-subscription','opencode-free') group by 1,2""", (since, now)).fetchall())
# and, in the shell: grep -a 'event=modelgateway.target_failed' serve.log | awk '$1 >= "time=2026-11-26T04:32" && $1 <= "time=2026-12-10T04:32"' | grep -c 'error="no first event'

print("# Q4f: Antigravity failures after #2285 started on zm (v0.9.183, 2026-12-08 01:59 UTC); agy refuses a prompt it would cut.")
print(c.execute("""select outcome, status, substr(error,1,80), count(*) from gateway_usage where provider='antigravity-subscription'
   and outcome!='ok' and created_at >= ? and created_at <= ? group by 1,2,3 order by 4 desc""", (ms("2026-12-08T01:59:11Z"), now)).fetchall())

print("# Q5 / Q5b: rate-limited, lost and worker_error Dispatches by failure class, runtime, model and profile: count and own hours;")
print("#           then what came next on the Task (gap h, p50 / p90 min), 'Task ended' when no Dispatch followed.")
ds = c.execute("""select d.task_id, coalesce(cv.runtime,'?'), coalesce(d.model,'?'), d.failure_class, d.created_at, d.started_at, d.settled_at,
   d.conversation_id, d.resets_at, t.profile, d.role_chain from dispatches d join tasks t on t.id=d.task_id
   left join conversations cv on cv.id=d.conversation_id order by d.created_at""").fetchall()
bt = collections.defaultdict(list)
for r in ds: bt[r[0]].append(r)
own, nxt = collections.defaultdict(lambda: [0, 0]), collections.defaultdict(list)
for t, rs in bt.items():
    for i, r in enumerate(rs):
        if r[3] not in ('rate_limited', 'lost', 'worker_error') or not (since < r[4] <= now): continue
        k = (r[3], r[1], short(r[2]), r[9]); own[k][0] += 1
        if r[5] and r[6]: own[k][1] += r[6] - r[5]
        nx = rs[i + 1] if i + 1 < len(rs) else None
        if nx is None: nxt[k + ('Task ended',)].append(0); continue
        if nx[5] and r[6]:
            n_ = 'same conversation' if nx[7] == r[7] else ('another model' if nx[2] != r[2] else 'same model, new conversation')
            nxt[k + (n_,)].append(nx[5] - r[6])
for k, (n, h) in sorted(own.items(), key=lambda y: -y[1][0]): print(k, n, "own h", round(h / 3.6e6, 1))
for k, g_ in sorted(nxt.items(), key=lambda y: -len(y[1])):
    print(k, len(g_), "gap h", round(sum(g_) / 3.6e6, 1), "p50 / p90 min", round(q(g_, .5) / 6e4, 1), round(q(g_, .9) / 6e4, 1))

print("# Q5c: after #1947 started on zm (v0.9.165), rate-limited Dispatches resumed on the same conversation with a reset over 10 min after settling.")
LIVE = ms("2026-12-04T08:47:56Z")
for t, rs in bt.items():
    for i, r in enumerate(rs):
        if r[3] != 'rate_limited' or not (LIVE <= r[4] <= now) or i + 1 >= len(rs): continue
        nx = rs[i + 1]
        if nx[5] and r[6] and r[8] and nx[7] == r[7] and r[8] - r[6] > 600e3:
            print(datetime.datetime.utcfromtimestamp(r[4] / 1000).date(), r[1], r[2], r[9], round((nx[5] - r[6]) / 3.6e6, 2), r[10] and r[10].count('"runtime"') > 1)

print("# Qlost: lost Dispatches: last gateway request against settled_at.")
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
