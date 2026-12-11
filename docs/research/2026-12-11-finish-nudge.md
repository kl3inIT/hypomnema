# A turn that ends without the final tool call (issue #2626)

Date: 2026-12-11. Question: what do mature agent harnesses do when the model ends its turn in prose without the
tool that reports its result, and how do they keep a runtime error apart from that case?

## What was read

Clones in `.tmp/` (git-ignored), shallow, at the revisions named.

| Reference | Rev | What it does | Where |
|---|---|---|---|
| OpenHands benchmarks (SDK v1 harness) | `OpenHands/benchmarks@07f0e16` | When a run ends `FINISHED` and the agent's last event is a message, not a `FinishAction`, it sends a fake user message: "Please continue working on the task … When you think you have solved the question, please use the finish tool …". Bounded by `max_fake_responses` (10). A run that ended in error, stuck or paused is never nudged. | `benchmarks/utils/fake_user_response.py:31-80` (text), `:83-116` (finish vs message), `:119-205` (loop and bound) |
| SWE-agent | `SWE-agent/SWE-agent@3ea751c` | An output with no tool call is a `FormatError`; the model is requeried with "Your last output did not use any tool calls! … If you think you have already resolved the issue, please submit …", at most `max_requeries` (3) times, then the run exits. Content-policy and other errors take their own paths. | `sweagent/tools/parsing.py:374-383`, `sweagent/agent/agents.py:158-160, 1106-1125` |
| Codex CLI | `openai/codex@55616cb` | A `Stop` hook may block the end of a turn with a reason; the reason becomes the next prompt in the same turn and `stop_hook_active` is set, so the hook knows it already continued once. `codex exec` itself takes the last agent message as the output and never asks again. | `codex-rs/hooks/src/events/stop.rs:330-337`, `codex-rs/core/src/session/turn.rs:895-935`, `codex-rs/exec/src/event_processor.rs:49-71` |
| Claude Code | hooks reference, read 2026-12-11 | `Stop` fires "when Claude finishes responding" and can continue the turn; `StopFailure` fires "when the turn ends due to an API error", a separate event. Codex's hooks engine is Claude's (`ClaudeHooksEngine`, `stop.rs:16`). | https://code.claude.com/docs/en/hooks (event table) |

Common default: one more user message on the same session that names the final tool, sent only after a clean end
whose last word is the model's; bounded; errors never nudged and reported as what they are.

## Decisions

| Decision | From |
|---|---|
| A worker whose turn ended cleanly in its own words without `finish` gets one follow-up message on the same session, naming `finish`. | OpenHands `fake_user_response.py:146-205`; SWE-agent `parsing.py:374-383` |
| One nudge, no loop; a second miss fails as before (`worker_error`, "stopped without finish"). | Codex/Claude `stop_hook_active` (`turn.rs:935`); OpenHands and SWE-agent bound theirs (10, 3); one because a miss here already holds a paid account and the Task's fallback stays behind it (inference). |
| Only a clean end is nudged: no error result, no recorded failure, no limit or auth text, no pending background work, finish not recorded. | OpenHands nudges only `FINISHED` runs whose last event is an agent message (`fake_user_response.py:153-177`) |
| A runtime error is labelled "runtime error: …", not "stopped without finish"; its class stays `worker_error`, so orchestration's fallback is unchanged. | Claude Code's `Stop` vs `StopFailure`; SWE-agent's separate error paths (`agents.py:1118-1160`) |
| The text: the turn ended without `finish`, the result was not received, call `finish` now, do not redo the work, or say why it cannot. | OpenHands `fake_user_response.py:58-64`; SWE-agent `parsing.py:376-382` |
| Claude Code and ACP (omp, opencode, agy) send it on their open input (a stream-JSON user message; a `session/prompt` on the same session, as agy's deferred-status nudge does). | The runtimes' own follow-up paths (`internal/node/claude` `Steer`; `internal/node/acp` `sendFollowUpPrompt`) |
| Codex is not nudged in this change. `codex exec` reads one prompt and ends; its in-process way is a `Stop` hook, which needs `hooks.json` and `--dangerously-bypass-hook-trust` on every Codex worker and a hook command that runs on each node OS. That is a change to the workers' security posture for 1 of the 44 prose misses counted in the issue. | Codex `turn.rs:919-935`; `internal/node/codex/runner.go` (read-only hooks need the bypass) |
