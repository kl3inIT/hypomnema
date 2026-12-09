# Starting cost of a worker's and a Bot's first request (2026-12-09)

Issue #2497, part 2 of #945. This note measures how many tokens each agent sends before it starts its work. It also
measures how much of that is Hypomnema's text, how much is the repository's, and how much is the runtime's own. The
same is done for the references' first requests. The note records facts only; #2498 proposes the cuts.

## How it was measured

- **Real totals** come from zm's gateway usage. They were read read-only on 2026-12-09, at control plane v0.9.190,
  over the 14 days that ended at 15:21 UTC. The query is in [the starting-cost query](#the-starting-cost-query) below;
  run it again to compare. A worker's first request is the first `gateway_usage` row of a new Dispatch's key. A Bot's
  first request is the first row of a chat created in the window. `prompt_tokens` already includes `cached_tokens` and
  `cache_write_tokens` (`internal/controlplane/modelgateway/usage.go:43-46`). The total is `prompt_tokens`, not the
  sum of the three columns. A Claude capture below confirms this: 34,303 tokens counted for a request the gateway
  recorded as 34,275.
- **Captured requests.** The first request was captured by running each runtime's real binary against a local
  capture server, with the argv and config the node builds. These runtimes were captured:
  - Claude Code 2.1.340, with `internal/node/claude/runner.go:126-150`;
  - Codex 0.175.0, with `internal/node/codex/runner.go:101-175` and skills placed as at `:210`;
  - omp 19.4.9 over ACP, with `internal/node/acp/agents.go:96-130` and `runner.go:190-195,294-297`;
  - opencode 2.5.0 over ACP, with `agents.go:145-191`;
  - pi 1.5.0, with `deploy/coordinator/hypomnema-pi`'s flags and extensions;
  - gemini-cli 0.73.0.

  The first message of every worker is this Task's real offer, read from the node's state database. Its keys were
  removed. The message is rebuilt for each role with `runner.Prompt` (`internal/node/runner/prompt.go:205`) and the
  role profiles in `deploy/profiles/`. The Bot's prompt and tools were built in-process with the production code
  (`clientcli.FormatBotPrompt`, `internal/controlplane/clientcli/bots.go:952`; agentapi's tool list), as
  `evals/internal/texts/bot.go` does on PR #2493's branch. That build uses PR #2493's stand-in persona, not the
  owner's.
- **Counting.** Claude-family text was counted with the gateway's `/v1/messages/count_tokens` on
  `claude-opus-5-5`. Sonnet 5.5 and Fable 5.2 gave identical counts. Codex and omp/opencode text was counted with
  `o200k_base` (tiktoken-go). That is OpenAI's public encoding, not GPT-6.2-sol's or DeepSeek's own, so those
  splits are **o200k counts** and differ from the gateway's real totals for the same text. Their gateway totals are
  real. The whole count cost no gateway quota: count_tokens is free, and the captures answered locally.
- **Not measured:**
  - agy's first request. A native agy worker's usage reaches the gateway as one ACP row per Dispatch. Its median is
    3.6M prompt tokens for one row, so it is the sum of the whole turn, not a first request. agy's own system prompt
    is in its closed binary.
  - The private persona of each Bot. The text of `hypomnema bots prompt <bot>` stayed on zm. Only its character
    counts left zm, so its tokens below are **estimates**: characters × 0.330 tokens per character. That ratio was
    measured with count_tokens on the stand-in prompt built by `FormatBotPrompt`.
  - Hermes, which needs Python 3.14 and its dependencies, which this node lacks.

## The table

Tokens of the first request. "Ours" is what Hypomnema writes; "repo" is the repository's `AGENTS.md`/`CLAUDE.md` and
`.agents/skills` list, which any runtime would load in this checkout; the rest of system prompt and tools is the
runtime's own.

| Agent | System prompt (runtime + repo + ours) | Tools | First message (ours) | Total | Cached (gateway median) |
|---|---|---|---|---|---|
| Worker, implementer, claude (Opus 5.5) | 13,907 (Claude Code system 1,295; environment, deferred tool names and skills list 6,618 of which ours 2,525 and repo 1,030; repo `AGENTS.md` 5,994) | 9,200 (11 Claude Code tools) | 11,183 | 34,303 captured; **29,506** gateway median (n=406) | 10,399 read + 19,420 written |
| Worker, implementer, claude (Sonnet 5.5) | same as above | 9,200 | 11,183 | **29,393** gateway (n=71) | 10,323 + 19,500 |
| Worker, reviewer, claude (Opus 5.5) | 13,907 | 9,200 | 10,590 | 33,710 captured; **26,718** gateway (n=123) | 10,130 + 17,089 |
| Worker, architect, claude (Fable 5.2 / Opus 5.5) | 15,828 (system 2,653 with the Agent tool's text) | 10,974 (12 tools, Agent allowed) | 9,281 | 36,096 captured; **29,945** / **27,393** gateway (n=9 / 12) | 0 + 27,388 / 0 + 26,259 |
| Worker, explorer, claude (Sonnet 5.5) | 13,835 | 9,200 | 9,116 | 32,164 captured; **25,230** gateway (n=67) | 9,175 + 16,271 |
| Worker, implementer, codex (GPT-6.2-sol) | 14,284 o200k (Codex base 5,059; skills 4,954 of which ours 846; sandbox and tool notes 86; repo `AGENTS.md` 4,003; environment 182) | 7,618 o200k (code-mode `exec` 6,250 and 5 more) | 8,013 o200k | 29,915 o200k captured; **21,573** gateway (n=89) | 0 reported |
| Worker, reviewer, codex | as implementer | 7,618 o200k | 7,526 o200k | 29,428 o200k captured; **22,551** gateway (n=771) | 0 reported |
| Worker, implementer, omp (DeepSeek V4.1 Flash) | 15,632 o200k (omp system 7,560 incl. skills 3,910 of which ours 732; 3 small blocks 640; project context with repo `AGENTS.md` 7,432) | 5,925 o200k (10 omp tools) | 8,095 o200k | 29,652 o200k captured; **23,896** gateway (n=4) | 128 |
| Worker, reviewer, omp (DeepSeek V4.1 Flash) | as implementer | 5,925 o200k | the role's message, not captured | **17,466** gateway (n=126) | 5,760 |
| Worker, explorer, omp (free models) | as implementer | 5,925 o200k | the role's message, not captured | **15,291–16,003** gateway (n=6–7) | 0–192 |
| Worker, any role, agy (Gemini 4 Neon) | agy's own (closed) | agy's own | 9,116–11,183 (Claude count) | not seen per request; one gateway row of 34,151 (n=1) | not reported |
| Bot Hypo (main), pi, claude | pi 1,028 + rules `deploy/coordinator/AGENTS.md` 2,129 + bots prompt ≈6,140 **est.** (18,616 chars) + skills 396 + working directory and MCP note 140 | 3,454 (pi's 7 + background_stop + codemode; the control plane's tools are behind codemode) | the chat's first message (varies) | **22,508** gateway (n=701) | 7,901 + 13,940 |
| Bot Hypo, pi, codex / opencode-go | same text | same | varies | **15,077** (n=37) / **14,939** (n=7) | 0 reported |
| Project Bots, pi, claude (BeyondPilot, VMAP, SecondBite, MemoryOS, Đóng góp VMAP ×2) | as Hypo, bots prompt ≈2,920–5,780 **est.** (8,843–17,523 chars) | 3,454 | varies | **14,814–16,380** gateway (n=2–6) | 2,262–4,508 + 10,302–13,390 |
| BeyondPilot Support, SecondBite báo cáo (pi, claude) | bots prompt ≈4,110 / 3,350 **est.** (12,460 / 10,163 chars) | 3,454 | varies | **12,013** / **12,820** gateway (n=5) | 0 + 10,322 / 4,525 + 8,666 |
| Claude Code (reference) | published, not measured: Anthropic removed "over 80% of its system prompt" for Claude Opus 5 and Fable 5 ([Unhobbling agent harnesses](https://claude.dev/blog/unhobbling-agent-harnesses), 2026-12-08) | | | | |
| Codex 0.175.0 (reference) | 5,059 + 86 o200k, plus `AGENTS.md` and skills found | 7,618 o200k | the user's | ≈13k o200k before project files | |
| opencode 2.5.0 (reference) | 1,607 o200k | 2,879 o200k (10 tools) | the user's | 4,486 o200k | |
| omp 19.4.9 (reference) | 7,560 − 3,910 skills + 640 ≈ 4,290 o200k, plus skills and project context | 5,925 o200k | the user's | ≈10.2k o200k before skills and project files | |
| gemini-cli 0.73.0 (reference) | 7,884 (core 7,307 + sub-agents 577), plus the skills catalogue (8,676 here, from `.agents/skills`) | 8,591 (16 tools) | session context 2,659 + the user's | ≈19.1k before skills | |
| pi 1.5.0 (reference, the Bots' runtime) | 1,028 | 2,624 (7 tools) | the user's | ≈3.7k | |
| Orca 1.4.301 (reference) | the wrapped CLI's own | the wrapped CLI's own | dispatch preamble 1,024 + the task | CLI + 1,024 | |
| OpenClaw 2026.12.6 (reference) | published sample, not measured: system prompt 38,412 chars (~9,603 tok, chars/4), of which project files 5,976 | 31,988 chars (~7,997 tok, chars/4) | the user's | ~17.6k published | |
| Hermes 1.0.0 (reference) | not measured; static guidance constants alone are 1,008 | not measured | the user's | `hermes prompt-size` reports it | |

A single tool's figure is its marginal cost: the tools' total minus the total without it. "est." is an estimate; "o200k" is a count with OpenAI's `o200k_base`; every other figure is counted by the gateway's
count_tokens or recorded by the gateway.

## Hypomnema's pieces, largest first

### A worker's first message (`runner.Prompt`, `internal/node/runner/prompt.go:205-284`)

Implementer, this Task's offer, 11,183 tokens:

| Piece | Tokens | Built at |
|---|---|---|
| Memory block | 4,395 | `memoryBrief`, `prompt.go:521`; recounted on a later Task's offer: the notes list alone is 2,366 (72 note names), the agent's memory 1,170, the owner's 562, the keep-in-memory rule 220, the dates line 77 |
| Rules and header (writable worker) | 2,455 | `writeRules`, `prompt.go:22`, and `rules`, `prompt.go:124` |
| "Tools" block | 1,714 | `agenttool.ToolGuide`, `internal/shared/agenttool/guide.go:39` |
| The Task's spec | 1,661 | the offer's spec (`prompt.go:269`); varies per Task |
| Repository and pull-request steps | 1,059 | `repoBrief`, `prompt.go:568`; 212 for a read-only role |
| Profile instruction | 128 | `deploy/profiles/implementer.yaml` |
| Accounts line | 28 | `agenttool.Brief`, `internal/shared/agenttool/setup.go:115` |

By role, the same offer: reviewer 10,590 (its profile `deploy/profiles/reviewer.yaml` is 1,583 tokens; read-only
rules 1,254), architect 9,281 (profile 233), explorer 9,116 (profile 110).

### Around the first message, Claude Code runtime

- Skills from the node's plugin (`internal/node/claude/runner.go:141-150`, `--plugin-dir`): 9 skills, 1,168 tokens
  (swiftui-specialist 316, pages 165, flow-audit 139, ui-audit 117, slides 109, social-listening 99, android-device 92,
  test-audit 86, pdf 45).
- The tools server's tools are deferred by Claude Code: 78 `mcp__hypomnema__*` names in the 1,522-token deferred list,
  with no schema until loaded (`--mcp-config`, `runner.go:127`).
- The tools server's 78 deferred names cost 1,357 of that list; Claude Code's own 12 names, 79.
- Claude Code's own parts of the same request: system 1,295; tools 9,200 (Workflow 2,064, ScheduleWakeup 1,695,
  Bash 1,081, ReportFindings 907, Read 712, ListAgents 646, Skill 621, ToolSearch 526, Edit 348, Write 236,
  DeferredToolPlaceholder 78); environment 627; its 13 built-in skills about 2,270.
- On Codex the same 9 skills cost 846 o200k (`skills.Place`, `internal/node/codex/runner.go:210`); on omp 732 o200k
  (`agents.go:67-69`).

### A Bot's text

| Piece | Tokens | Built at |
|---|---|---|
| The control plane's tools for the main Bot (if declared) | 15,938 (26 tools; inbox_update 2,880, inbox_add 2,679, routines 1,269, inbox_done 1,067, memory 878) | agentapi's tool list; not sent as schemas by pi 1.5.0, which reaches them through `codemode` (`internal/controlplane/clientcli/mcp.go:114-118`) |
| `hypomnema bots prompt` for Hypo | ≈6,140 est. (18,616 chars; its "## Tools" section is 12,071 chars) | `FormatBotPrompt`, `clientcli/bots.go:952`; given by `deploy/coordinator/hypomnema-pi:153-157` |
| Rules every Bot reads | 2,129 as pi wraps it (2,020 bare) | `deploy/coordinator/AGENTS.md` |
| pi's `codemode` and `background_stop` tools | 635 + 195 | pi's codemode extension; `deploy/coordinator/pi-background.mts` |
| Skills list (coordinator skill) | 396 | `hypomnema skills sync`, `hypomnema-pi` (`--skill`) |

The stand-in capture (PR #2493's Hypo persona) totals 9,744 tokens: system 6,261, tools 3,454, and a short message. The
real Hypo's first request is 22,508. The gap is its larger bots prompt (≈+3.6k) and the chat's first message (an
Inbox wake or a channel message), which this note does not split.

## The runtimes' own prompts and tools, by source

| Runtime | System prompt | Tools | Context loaded before work |
|---|---|---|---|
| Codex rust-v0.175.0 (`e238de1`) | `codex-rs/models-manager/models.json:78` (`instructions_template` of `gpt-6.2-sol`), 5,059 o200k | code-mode `exec`, `codex-rs/code-mode-protocol/src/description.rs:29`, 6,250 o200k; wait, request_user_input(+async), send_message_to_user_async, sleep | `<skills_instructions>` (`codex-rs/ext/skills/src/world_state.rs:85`), `AGENTS.md`, `<environment_context>` |
| omp v19.4.9 (`67e3ac1`) | `packages/coding-agent/src/prompts/system/system-prompt.md:1-258`, 7,560 o200k with skills | read 494, bash 997, edit 401, eval 1,861, glob 235, grep 225, task 677, wait 313, todo 610, write 111 (o200k; text in `packages/coding-agent/src/prompts/tools/*.md`) | `<project-context>` with `AGENTS.md`; also four ~44-token probes ("What is 17 times 23?") before the first real request, which are the 44-token rows at the gateway |
| opencode v2.5.0 (`e6b216f`) | `packages/core/src/session/runner/prompt/system.txt` (and per-model `packages/core/src/plugin/system-prompt/*.txt`), 1,607 o200k | 10 tools, 2,879 o200k (subagent 593, question 370, edit 359, shell 338) | none under Hypomnema's flags (`OPENCODE_DISABLE_PROJECT_CONFIG=1`); a separate title request of 8,438 o200k |
| gemini-cli v0.73.0 (`749d4f2`) | `packages/core/src/prompts/snippets.ts:214` ("Core Mandates"), 7,307 + 577 | 16 tools, 8,591 | `<session_context>` 2,659; skills catalogue from `.agents/skills` |
| pi 1.5.0 (`earendil-works/pi`, `f9a2636`) | `packages/coding-agent/src/core/system-prompt.ts:150-170`, 1,028 | 2,624: bash 583, edit 419, grep 414, read 292, find 259, ls 200, write 171 | context files (`AGENTS.md`), skills, `--append-system-prompt` |
| agy | closed binary | closed | the worker's first message only (`internal/node/acp/agents.go:193`) |
| Orca v1.4.301 (`0d58262`) | none of its own: it types into a CLI | the CLI's | `buildDispatchPreamble`, `src/main/runtime/orchestration/workers/launch/worker-dispatch-preamble.ts:112-176`, 1,024 |
| OpenClaw v2026.12.6 (`d2bdde9`) | built in `src/agents/` (system prompt); sizes published in `docs/concepts/context.md:100-114` | 31,988 chars of schemas in that sample | workspace files (AGENTS.md, SOUL.md, IDENTITY.md, USER.md) |
| Hermes v1.0.0 (`2e0157d`) | `agent/system_prompt.py:774-838` assembles `agent/prompt_builder.py` constants (identity `:163`, 207 tokens) | tool registry; not measured | context files, skills index, memory; `hermes prompt-size` (`hermes_cli/main.py:1632`) prints the breakdown |

## The starting-cost query

Run on zm with `python3 - <<'EOF' … EOF`, read-only:

```python
# starting-cost query (issue #2497). Read-only on the control plane's database.
# A worker's first request: the first gateway_usage row of a Dispatch's key, in start order
# (created_at - duration_ms), on the Dispatch's own model, outcome ok, source gateway, that carries the prompt
# (prompt_tokens >= 1000: omp first sends four ~44-token side calls). Fresh Dispatches only: no follow-up, no
# handoff, no recovery, the Task continues no other. A Bot's first request: the first such row of a chat created in
# the window (a later key of an older chat resumes its history).
# prompt_tokens already includes cached_tokens and cache_write_tokens (modelgateway/usage.go:43-46).
import sqlite3, statistics as st, collections, sys
DB = sys.argv[1] if len(sys.argv) > 1 else "/home/dat/hypomnema-cp/data/hypomnema.db"
DAYS = int(sys.argv[2]) if len(sys.argv) > 2 else 14
c = sqlite3.connect(f"file:{DB}?mode=ro", uri=True)
now = c.execute("select max(created_at) from gateway_usage").fetchone()[0]
since = now - DAYS * 86400 * 1000
RT = {"claude-subscription": "claude", "codex-subscription": "codex", "antigravity-subscription": "agy",
      "opencode-go": "omp", "opencode-free": "omp"}
def first_rows(sql, args):
    per = collections.OrderedDict()
    for row in c.execute(sql, args):
        key, group, want, prov, up, p, ca, cw, src, start = row
        if key in per or src != "gateway" or p < 1000: continue
        if want and up not in want: continue
        per[key] = (group, prov, up, p, ca, cw)
    return per
def report(title, per):
    g = collections.defaultdict(list)
    for group, prov, up, p, ca, cw in per.values(): g[(group, RT.get(prov, prov), up)].append((p, ca, cw))
    print(f"## {title}")
    print("group\truntime\tmodel\tn\tmedian_prompt\tp25\tp75\tmedian_cached\tmedian_cache_write")
    for k, v in sorted(g.items()):
        p = sorted(x[0] for x in v); q = st.quantiles(p, n=4) if len(p) > 1 else [p[0]] * 3
        print("\t".join(map(str, [*k, len(v), int(st.median(p)), int(q[0]), int(q[2]),
              int(st.median(x[1] for x in v)), int(st.median(x[2] for x in v))])))
workers = first_rows("""
select d.id, t.profile, d.model, u.provider, u.upstream_model, u.prompt_tokens, u.cached_tokens,
       u.cache_write_tokens, u.source, u.created_at - u.duration_ms
from dispatches d join tasks t on t.id = d.task_id join gateway_keys k on k.dispatch_id = d.id
join gateway_usage u on u.key_id = k.id
where d.created_at > ? and u.outcome = 'ok' and d.follow_up_id is null and d.handoff = 0 and d.recovery = 0
  and t.continues is null
order by d.id, u.created_at - u.duration_ms""", (since,))
report(f"Workers, last {DAYS} days", workers)
bots = first_rows("""
select ch.id, coalesce(b.name, ch.bot_id), '', u.provider, u.upstream_model, u.prompt_tokens, u.cached_tokens,
       u.cache_write_tokens, u.source, u.created_at - u.duration_ms
from chats ch join gateway_keys k on k.chat_id = ch.id join gateway_usage u on u.key_id = k.id
left join bots b on b.id = ch.bot_id
where ch.created_at > ? and k.bot_id is not null and u.outcome = 'ok'
order by ch.id, u.created_at - u.duration_ms""", (since,))
report(f"Bots, first request of each new chat, last {DAYS} days", bots)
```

For a Bot the "runtime" column names the provider's runtime map; Bots always run pi, so `omp` there means pi on
opencode-go.

## Observations of fact (no proposals)

- On every captured Claude worker, Hypomnema's first message is the largest single piece (9.1k–11.2k of 32k–36k), and
  within it the memory block is the largest part (4,395), mostly the list of 72 note names (2,366).
- The repository's own `AGENTS.md` adds 5,994 (Claude), 4,003 o200k (Codex) and 7,432 o200k (omp) to every worker on
  this repository.
- Codex's cache is reported as 0 at the gateway for every request; Claude workers read about 10.4k from cache on
  their first request (the part shared with other Dispatches) and write the rest.
- The summary of `hypomnema pi-mcp` (`internal/controlplane/clientcli/mcp.go:139`) says "every tool declared to the
  model", but the server is left at pi's codemode default (`mcp.go:114-118`), and the captured pi request declares
  only `codemode` for it.
