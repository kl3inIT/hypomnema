# A Bot asks another Bot and gets its answer

On 2026-12-06 the owner approved issue #2250: a Bot asks a Bot on its list one question with `ask_bot`, the asked Bot
answers in a work chat with tools that only read, and the answer wakes the asking chat. This note keeps what the
references do, for each decision, and where Hypomnema departs. It was written from the design review of the issue,
whose citations come from shallow clones in `.tmp/` at OpenMausBot c095070, OpenClaw e0d51c2db, Orca 419b7ded and
Hermes cb6f2f5c; the Orca and Hermes cells were re-read at Orca 419b7ded and Hermes cb6f2f5c when this note was corrected, the other references' cells are as that review cited them, and the Hypomnema paths are on main 2fa011dcc. A line
marked *inference* has no reference.

## What each does

| Decision | OpenMausBot | OpenClaw | Orca | Hermes |
|---|---|---|---|---|
| The tool and its return | `coordinate_bots` consult, `server/drivers/agents-catalog.ts:184-205`; the message is capped at `MESSAGE_MAX` (:118); it returns at once and says to end the turn (:186) | `src/agents/tool-description-presets.ts:118`: the preset tells the model what a send does and not to poll | not cited in the review | — |
| Where the answer is made | a work thread per pair, `workThreadFor`, `server/host/work-thread.ts:16` | not cited in the review | a send lands in the target Bot's Home Chat unless a chat is named (comment on `botRequestSendKey`, `src/main/runtime/rpc/methods/orchestration/messaging/bot-request-chain.ts:39-41`) | a child session the owner process creates for a worker's delegation (docstring, `gateway/session_worker_child.py:1-9`) |
| Who may ask | open by default, `shared/department-reach.ts:79`; `only`/`never` lists (:45, :57-61) | `agentToAgent.send` list, `src/config/zod-schema.agent-runtime.ts:577-581`; `sessions_send` open by default, `src/plugin-sdk/session-visibility.ts:213-217`; its audit warns about that, `src/security/audit-extra.summary.ts:241-253`; `allowAgents` unset reaches only the agent itself, `subagent-target-policy.ts:36-41` | open, `src/main/bots/bot-request-policy.ts:3` | — |
| Depth | `coordinate_bots` allows 4, `server/runtime/types.ts:392` | — | each request records a `depth`: 1 from a person's turn, one past the deepest request that woke the turn (`bot-request-chain.ts:9-37`) | `max_spawn_depth` defaults to 1, `hermes_cli/config_defaults.py:1328`, `gateway/session_worker_child.py:15` |
| Read-only answer | in the prompt only, `server/runtime/envelope.ts:129-132` | — | — | — |
| Same question twice | returns the open one, `server/runtime/runtime.ts:243-246` | — | a send key of the turn, the target, the kind and a digest of the text, so the same send is spotted again (`botRequestSendKey`, `bot-request-chain.ts:39-56`) | — |
| What the owner sees | ask cards, `server/host/ask-cards.ts:137-153` | — | an owner card, `src/main/runtime/rpc/methods/orchestration/messaging/bot-request-owner-card.ts:1-3` | — |

## What Hypomnema takes, and where it departs

- **Learned from the references:** the tool returns at once and the answer is a wake-up (OpenMausBot, OpenClaw); one
  work chat per pair (OpenMausBot); the same question returns the open ask (OpenMausBot, Orca); one hop (Hermes's
  default of 1, against OpenMausBot's 4); ids of deleted Bots are pruned from the list (OpenClaw); the owner sees the
  request as a card in the chat (Orca, OpenMausBot).
- **Departures, decided by the owner on 2026-12-06:** the list is empty by default where all three references are open
  (OpenClaw's own audit warns about that); the asked Bot only reads, enforced by the tool set at listing, at call and
  in pi's flags, where OpenMausBot asks for it in a prompt.
- **Inference:** showing names and departments only; the exact read set; view-only memory; the caps of 4 open asks and
  24 per chain; keeping work chats out of search (reversed in part on 2026-12-09, issue #2454: the main chat's `chat_search` of the asked Bot reads its work chats; no other chat does, and the recall never); the mark on the chat rather than on the ask.

## What the owner sees (part 3)

The ask is a row in both chats that follows the ask's state, as Orca keeps a request as an owner card and OpenMausBot
keeps its ask as a card. Hypomnema writes the asking chat's row when the ask is made (a line pi is never given) and
joins both the row and the work chat's question line to `bot_asks` when messages are listed, so the web needs no
second request and the row changes when the ask settles. Where the references show a card above the composer, the
row sits in the timeline, as Hypomnema's Approval row does (`web/src/features/chat/approval-row.tsx`). That choice is
inference: no reference keeps the ask in the timeline.
