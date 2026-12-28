# Messaging, Channels, Bots, and Routines

This layer connects the owner and external messaging platforms to Bots (`pi` running on the control plane host),
Routines, Inbox workflows, and media/meeting pipelines.

## Coordinator and Bots (`internal/controlplane/coordinator`)

- **One `pi --mode rpc` per active chat.** The coordinator supervisor starts `pi` on demand when a chat has queued
  input (`orchestration/chatqueue.go`) and stops it after idle timeout. Restarting reuses the same session ID so `pi`
  keeps its own session file while `orchestration` remains the durable record of chat messages.
- **Bubblewrap isolation under OS user `coordinator`.** `deploy/coordinator/hypomnema-pi` runs each chat's `pi` as OS
  user `coordinator` inside a bubblewrap box with a clean environment. Prompt/instructions/memory/config/skills are
  mounted read-only; only the Bot's folder and the chat's session directory are read-write.
- **RPC protocol invariants.** `pi` speaks LF-delimited JSONL on stdin/stdout (`message_end` authoritative, turn ends
  at `agent_settled`). `pi`'s own auto-retries are disabled so the supervisor owns restart and delivery concurrency
  (`maxDeliveries` bounds concurrent launches on the host, not total running `pi` processes).
- **Compaction summaries are Hypomnema's, reference-only.** `deploy/coordinator/pi-compaction.mts` answers `pi`'s
  `session_before_compact` for every chat: a rule goes under Rules only when the owner stated it as standing; a limit
  given for one list, task or day stays with that item (owner, 2026-12-06, #2176). The summary is stored after a prefix
  saying the latest message and the Bot's memory win over it (Hermes `context_compressor.py:281-320`). `pi` still keeps
  the recent turns verbatim (`keepRecentTokens`), and writes its own summary if the hook throws or its request passes
  its 120-second deadline (OpenClaw's `compactWithSafetyTimeout`, Hermes's compression timeout), from the previous
  summary without the prefix.
- **Cache-TTL tool-result pruning (no-LLM).** `deploy/coordinator/pi-tool-pruning.mts` (issue #2328) trims oversized old
  `toolResult` text blocks on `pi`'s `context` event after the 1h prompt-cache TTL expires (OpenClaw `session-pruning`,
  Hermes `context_compressor_prune.py`: 30% soft-trim / 50% hard-clear, 16k-token reclaim gate, last 3 assistant turns,
  bootstrap reads, running turn and image blocks protected). Full originals are written fail-safely to
  `<sessionDir>/pruned/` before stubbing, and active projections are persisted via `pi.appendEntry` so follow-up turns
  and `pi` restarts replay identical prefixes.
- **Pre-execution command guard.** `deploy/coordinator/pi-command-guard.mts` (issue #2338, refs #2212) hooks `pi`'s
  `tool_call` for `bash`/`powershell` only and blocks catastrophic/out-of-cwd deletes (`rm -rf` on `/`, `~`, unguarded
  `$VAR/*`, outside `cwd`, `find -delete`, `xargs rm -rf`, `rsync --delete`, `dd`/`mkfs`) and destructive git
  (`push --force`/`--delete`/`--mirror`, `reset --hard`, `clean -f`, `-c alias.*`). Claude Code workers enforce the
  same rules in-process via `internal/node/cmdguard` inside `permission` (`internal/node/claude/runner.go`).
- **Scoped host launchers.** File browsing (`HYPOMNEMA_BOT_FILES_COMMAND`), deleted chat cleanup
  (`HYPOMNEMA_CHAT_RM_COMMAND`), background commands (`HYPOMNEMA_BACKGROUND_COMMAND`), and script Routines
  (`HYPOMNEMA_ROUTINE_COMMAND`) all cross the OS-user boundary via narrow `sudo -n -u coordinator` launchers. Never
  give the `coordinator` user access to the control plane's DB, `env`, or vault keys.
- **A Bot's GitHub reach.** A Bot's `repos` say which Runs are its own (issue #1334); its scope of a `github.com`
  Connection says which repositories its `gh` reaches (issue #2237, [controlplane](controlplane.md)). Its prompt names
  them, in a chat and in a group.
- **A turn may end quiet.** A reply that is `NO_REPLY` alone says nothing (issue #2675; Orca
  `bot-quiet-result.ts`, Hermes `response_filters.py`). `coordinator/quiet.go` holds the marker back where pi's text
  is published and kept, so no reader strips it itself: the kept row has no words and one empty text part
  (`QuietReply`), which tells a Channel's relay the turn ended. The relay then takes the working mark off only the
  messages pi was given before the turn's row was kept, which each row's `channel_message_id` names; one queued
  behind it waits on (issue #2951). In a turn only the control plane's lines began, a
  tool's status opens no message in a Channel. When a Bot stays quiet is its rules' (`deploy/coordinator/AGENTS.md`).
  The web client folds wake-ups and quiet turns into one line (`chat-state.ts` `foldQuiet`). A wake-up belongs to
  the first turn that ends after its `delivered_at`, not to the next reply in the chat, as it may arrive while an
  earlier turn runs; the stream never sends it again, so the client reads the page again (`unread`).
  A wake-up is counted only in the line where that turn ended, else it is a card where it stands. With every line
  opened, the chat is drawn in the order its rows were kept: a line does not reach across a card that stays in sight,
  and what its turn kept after that card is drawn unfolded. The React key of a
  line, and of a group of work, is remembered by member, not computed (`keepKeys`): older pages and live turns grow,
  split and join them, and what was drawn keeps its key; of a split, the newest part.
- **Live masking.** `secretmask.Masker` redacts agent-read vault values in live streaming frames as well as persisted
  chat messages.
- **Main chat and Bot-scoped new chats.** Each Bot has one `main_chat` (`bots.main_chat`) opened by a click on the Bot
  (except when a secondary chat waits on the owner and the main chat does not, in which case the Bot row opens the
  newest waiting secondary chat) and written to by `POST /chats/main` and `hypomnema chat` (creating one when the Bot
  has none). `POST /chats` (a Bot's New chat, `hypomnema chat --new`, `/new` in web or CLI) creates a separate chat and
  never changes `bots.main_chat` or moves open Runs (issue #2156; replacing OpenClaw `/new` per owner 2026-12-05, after
  OpenMausBot `server/main-thread.ts:24-26` `mainThreadChoice`). Only Set as main chat (`PATCH /bots/{id}` `main_chat`,
  Bot row menu, `hypomnema chats main <chat>`) changes a Bot's main chat; deleting the main chat clears the pointer.

## Channels (`internal/controlplane/channels`)

- **Shared runtime, pluggable transport.** `channels` owns allowlists, deduplication, group/mention rules, `/new` and
  `/stop` commands, reply streaming relays, and interactive question cards. Vendor transports live in subpackages behind
  the `Channel` registry (`channels/lark`, `channels/whatsapp` and `channels/zalo`; `.golangci.yml` `depguard` keeps Lark's SDK inside
  `channels/lark`). What a service cannot do is said by its `Capabilities`, not by checks of its kind: WhatsApp has no
  organization, so only Lark's direct messages are checked against one; only WhatsApp keeps a group's context
  (`GroupContext`) and sends a card's choices as a numbered list (`TextChoices`). Zalo's Bot API lists no groups, so
  the roster is not run (`Unlisted`); it has no quoting, so no question is sent through it (`Unquoted`); and a refused
  direct message is told the sender's id (`SenderIDs`), which is how the owner learns his own.
- **Closed by default.** A Channel refuses callers not on its allowlist. A public or untrusted channel never assigns
  work directly — it must pass through a Gate answered by the owner.
- **Several Channels may bind to one Bot.** Each Channel maintains its own persistent connection and maps external DMs
  or enabled groups to chats with its target Bot via `orchestration/channelstore`. Changing a Channel's Bot starts a
  new chat with the new Bot on the next DM or group message, replaces the mapping and relay, and leaves the old chat
  as history of the old Bot (issue #2423).
- **Settings are scoped by kind.** Every kind shares `channels.Service`, and each kind's API takes `Service.Of(kind)`:
  the Lark API never lists, changes or removes a WhatsApp Channel, and the reverse. A name is one Channel's across kinds.
- **Groups: off, then mention or reply, else context.** A group is off until the owner switches it on. In one that is
  on, the bot answers a mention of it. A Lark group drops messages with no mentions before they are kept
  (`channels/ingress.go`); messages with other mentions (`@all` included) have their id kept in the de-duplication
  record and never reach the Bot's context (`channels/groups.go`). A
  WhatsApp group (`GroupContext`) also answers a reply to the bot's own message (`Message.ReplyToSender`), or every
  message when the owner set the group so; its other messages from senders the mode allows are kept in memory, the
  last 50 a group, and open the next answered message between OpenClaw's markers (`channels/history.go`); a restart
  forgets them. Imitations of the markers and labels in what people wrote are defused (`channels/labels.go`).
- **A group's chat has no Bot memory.** It is marked `chats.channel_group`, so `pi` starts with `--group` and the
  memory tool is not offered, for every kind.
- **The bot's own WhatsApp number is a Channel, never the owner's number.** `channels/whatsapp` links it as a device by
  QR, with its session in `whatsapp-channels.db`, which `messaging/whatsapp.Sessions` opens and which refuses
  `whatsapp.db`, under its name or a hard link: a Channel never opens, changes or logs out the owner's session. A
  WhatsApp reply is sent once when it ends (no edits), a question is a plain message whose choices are numbered,
  answered by quoting it with a choice's number or label, or with words when it has none, and a linked-again device
  is used from the next start. WhatsApp Channels also support mode `groups` (issue #2283): the owner is always
  admitted; in a switched-on group, any current participant of that group is admitted, and by DM, any current
  participant of any switched-on group of that Channel is admitted, checked at message time via `GetGroupInfo`
  (matching number or LID via `messaging/whatsapp.GroupMembers`, stopping at the first match for DMs, refusing and
  logging on read failure); Lark and Zalo keep refusing `groups`. A WhatsApp reply carries the image or file of the
  message it quotes as a `channels.File` with `Quoted` set (issue #2882): the quoted id is looked up among the
  kept messages (Hermes), else the media in the reply's own `QuotedMessage` is kept under that id and downloaded
  (OpenClaw), under the same size limits; a file that cannot be read is named in the message as unread, and the
  quoted text or a `<media:image>` placeholder stays.
- **A WhatsApp Channel the service ended is dropped and told once (issue #2880).** `events.LoggedOut`,
  `TemporaryBan` and `StreamReplaced` (and `ErrNotLinked` at start, whose keys whatsmeow deleted on a logout) end the
  connection through `Events.Lost`: `State` is not connected, `LastError` says why, and the Channel is not retried
  until the owner links another device or switches it off and on, or a ban's time is up. The loss is stored in
  `channel_losses` (the Channel, its device, kind, reason, action, ban expiry and a loss id) so the hold survives a
  restart; on start and on each look the Channel does not connect while that loss is held. Linking another device,
  switching the Channel off and on, or a timed ban's expiry clears it; a settings edit leaves it. The owner is told
  through `inboxstore.TellAccount`, keyed by the Channel, its device and the loss id, so a settings edit, a retry or a
  restart is the same notice and a second loss is a new one; a failed notice write is tried again on the next look.
  `State` also asks the device `IsLoggedIn()`.
- **A Zalo Channel is a bot of the Zalo Bot Platform (issue #2267), never the owner's Zalo.** `channels/zalo` calls
  the Bot API with the bot's token, kept in the vault as `zalo-channel-<name>` and checked with `getMe` when set; the
  token is in the API's address, so an error is cut to its cause and never carries it. With a public address
  (`PublicURL`) updates come by webhook at `POST /api/v1/channels/zalo/events/<channel>`, which takes a delivery only
  when its `X-Bot-Api-Secret-Token` equals, in constant time, the secret set with `setWebhook` at connect (401
  otherwise, 404 for a Channel not listening); without one, `getUpdates` polls. A new Channel is on: with no owner
  named it answers nobody and tells whoever writes their Zalo user id. Zalo posts a group's message only when it names
  the bot or quotes one of its messages, and the update does not say which: a group shows, off, the first time one
  comes; on, each is answered, the bot's name (`@` its display or account name) taken out of the question. Replies go
  in 2,000-character blocks (`channels.Split`: paragraph, line, sentence) once when they end, and typing is shown with
  `sendChatAction`. A JPEG, PNG or WebP image up to 10 MB is uploaded with `sendPhoto`; another file goes as text with
  a link `GET /api/v1/channels/zalo/files/<token>`, held in memory for 24 hours (at most 64 files, 256 MiB), so it
  needs the public address and a restart drops the links. Removing a Channel takes its webhook off at Zalo and closes
  its connection (`channels.Closer`), so it can be set up again under its name.

## A Bot asks another Bot (`orchestration/botasks.go`, `controlplane/botasks`, issue #2250)

- **The tool.** `ask_bot(bot, question)` (`agentapi/botasks.go`) returns at once; the answer comes back to the asking
  chat as a wake-up and the asking Bot ends its turn. It is listed only to a Bot's pi in its chat with the owner (no
  Channel, Routine run, read run or work chat) and only with the Bots on its list (`bots.peers`: empty by default,
  NULL for every Bot; only the owner changes it).
- **The work chat.** One per (asking chat × asked Bot), marked `chats.consult = 1` for good, never the asked Bot's main
  chat, hidden from the sidebar (`Chat.work`) and from `chat_search`, except that the asked Bot's main chat searches
  and scrolls its own work chats (issue #2454; `ListConsultChatsOfBot`, `scopeOf` in `orchestration/chatsearch.go`):
  not its other chats, not another Bot's main chat, and never the recall. A hit there is the asked Bot's own answer
  (`where` says so); the asking Bot's question line is system text, never indexed (migration 00177), and shows only
  when a hit is scrolled, its speaker the asking Bot by name (`askerOf`). The asked Bot only reads there
  (`agenttool.ConsultAllows`, checked at listing, at call and in pi's `--consult` flags). While the ask is open the
  owner's input is refused (`SendOwnerMessage`); Stop and compaction still work.
- **The ask's end.** `botasks.Follower` settles a pending ask on events and once a minute, from the store: question
  delivered, no undelivered input, no open turn, a `failed`/`stopped`/`cut` line or `last_turn_at` after the question's
  delivery; at 60 minutes it aborts and fails the ask. `SettleBotAsk` is one guarded update of a pending row, then the
  answer line (`<bot_answer>`, `wake_by 'bot'`) in the asking chat.
- **What the owner sees (part 3).** Two lines are shown as the ask, joined to `bot_asks` when messages are listed
  (`queries/chats.sql` `ListChatMessages`) and sent as `ChatMessage.bot_ask`: the **row** in the asking chat
  (`bot_asks.row_seq`, written with the ask, `to_coordinator = 0` so pi is never given it) and the **question line**
  in the work chat (`asked_seq`). The web draws both as `chat/bot-ask-row.tsx`: in the asking chat "Asked B: … ·
  waiting / answered / failed" with a link that opens the work chat; in the work chat "A asks: …" with a link back.
  The answer follows as a notice from its `display_text`. Both rows show the ask's state as it is now: the chat's
  stream sends the line again, without an id, when the ask settles (`clientapi` `sendAskLines`, as `sendRevised` does
  for an artifact) and the web replaces the one kept. Migration `00275_bot_ask_rows` rebuilt `bot_asks` without the
  foreign key on `work_chat` (`from_chat` still cascades): every chat deletion path goes through `deleteChatTx`
  (`orchestration/chats.go`, `orchestration/bots.go`), which calls `failAskOfDeletedChat` (`orchestration/botasks.go`)
  to fail any open ask and detach `bot_asks` by setting `work_chat` to `''`, so the asking chat's row stays (as settled
  or as failed) and its open stream is sent it without a link. `hypomnema chat` prints them as `· Asked B: … [state;
  answered in chat <work chat>]` (in the work chat, `asked in chat <asking chat>`), and prints `display_text` for any
  system line that has one.
- **The asked Bot's main chat (issue #2454).** A new ask also writes one line, "A asked B: <question clipped>", in the
  asked Bot's main chat (`bot_asks.notice_seq`, same insert as the row: `to_coordinator = 0`, so pi is never given it and
  the Bot is not woken, the consult chat stays read-only and there is still one hop). It is joined and re-sent like the
  row (`ListChatBotAskLines` and `ListChatMessages` reach it through the index `bot_asks (to_bot, notice_seq)`).
  `chat_search`'s scroll (`ChatMessagesBefore`/`ChatMessagesFrom`) leaves out the control-plane wake-ups pi is never given
  (`role = 'system' AND kind = 'wake' AND event_seq IS NULL AND to_coordinator = 0`): the ask's row and notice, and
  the run-transfer notice of `run_custody.go` in the source chat (the one in the target chat, `InsertRunAdoptionNotice`, has `to_coordinator = 1` and still shows). The shape is the filter, not a join on `bot_asks`, so a notice whose ask
  was deleted stays hidden and another Bot's words never reach a chat with every tool. No line when the Bot has no main chat (it is not
  made for the ask); the same pending question returns the open ask before any write, so there is no second line. The
  web draws it as `bot-ask-row.tsx` with a link to the work chat and "Forward to the main chat", which puts the
  question and, once answered, the answer in the composer through `ComposerPutContext`; sending it is the owner's
  approval. `ChatBotAsk.answer` carries the answer or the reason of a failed ask.
- **Limits.** One turn per ask; one open ask per (asking chat × asked Bot), the same question returns it; 4 open asks
  per chat; 24 per chain (the asks since the chat's last input that is not an answer).

## Linked messaging accounts and Inbox

- **Owner's linked accounts (`internal/controlplane/messaging`).** `messaging` manages sessions where the owner links
  their own messaging account (`messaging/whatsapp` via `whatsmeow` + `whatsapp.db`, `messaging/zalo`,
  `messaging/telegram`), mirroring chats and sending replies as the owner. A number of the bot's own is a Channel
  (above), with a sessions file of its own.
- **Inbox (`internal/controlplane/inbox` + `orchestration/inboxstore`).** Separates store from logic: `inboxstore` owns
  to-do items, state transitions, and history; `inbox` reads owner chats as evidence and sends replies from Inbox items.

## Notifications (`orchestration/push.go`, `orchestration/pushblocks.go`, `controlplane/webpush`)

- **Outbox.** What waits on the owner queues a row of `push_outbox` in its own transaction; the sender reads one
  row at a time, its words as it sends it, and drops an item that no longer waits or whose kind was switched off.
- **Blocked work (issue #3023)** has no item of its own. `TellBlocked` runs every minute: it works out what is blocked
  now from stored times, compares it with `push_blocks` (what was told of) and queues a push of kind `blocked` once a
  block has lasted its wait (`limits.go`). It reads on the read pool and writes only on a change, and every read goes
  by an index (`TestTheWatcherReadsByIndexes`): no scan of `events` or `chat_messages`.
- **Only the scheduler knows why a Task waits**, so it keeps the `wait` rows (`waitBlocks.note`). A Task told of keeps
  its notice when its reason changes. Once it waits only for room or has started, the next block is new, with its own
  wait; only accounts that rest again within `UnplaceableAfter`, as when the vendor refuses the first try after a rest,
  go on with the old one (`restsAgain`). A wait that ends by itself is not a block, except `nodes_low_disk` and a rest
  of every account with no other chain entry waiting for room.
- **A pull request's state may be stale.** Only the newest Dispatch of a Run is read again, and none of a finished Run:
  a state is told of only from an open Run and a read younger than `heldRequestFresh`. `green_at` and `head_at` of
  `pull_request_lookups` say since when. A pull request only an outside review knows has no row and is not told of.
- **`told_at = 0`** marks what is never told: over its wait before the watcher first ran (`push_settings.blocked_from`)
  or while the switch was off. A notice dropped unsent puts back the marks from before it (`told_before`,
  `PushDropped`), so a block that returns is told.
- **Finished pull requests** share one notice a Bot. `told_at` of all it still holds is the last notice's time, which
  `TellFinishedAgain` runs from. A notice is sent only while a pull request new to it is still held past its wait.

- **A Bot's wait for the owner's word** is a to-do (`todos.wait`, `inbox_add waits`; `inboxstore/wait.go`), so it
  is pushed as a `todo`, not as `blocked`: the blocked-work switch does not silence it. A later add with the same key
  updates the open one, adds to its pull requests (dropping those last read as merged or closed) and queues nothing;
  another key is another wait, though it holds the same pull request. The Bot closes it with `inbox_drop`, which needs no
  message of the owner's for its own wait; `Supervisor.withOpenWaits` puts the open ones of a chat before his turn
  there so that closing does not rest on its memory. The watcher leaves out only the pull requests an open wait lists,
  and their hour starts again when it closes.

## Routines (`internal/controlplane/routines`)

- **Two execution modes.** A Routine runs either as a prompt turn delivered into its Bot's chat or as a script launched
  under `coordinator` via `HYPOMNEMA_ROUTINE_COMMAND`.
- **Connections of a run (issues #2752, #2773).** A full Routine's script, a script Routine's run or a prompt
  Routine's check, runs no model, so no message it reads is an instruction: its token is offered every Connection its
  Bot may use, the owner's own accounts included, and the messaging tools, for reads and writes, under the same action
  policies and approval cards as the Bot's pi. Its sends (`zalo_send`, `whatsapp_send`, …) keep their own approvals,
  asked in the run its token is bound to (`NewApproval.RoutineRunID`), as its calls through the proxy are by its run's
  key: the card is the Routine's, the run waits for it, and an approval of one Routine's send is never another's. The
  pi a check wakes has its own chat's token (`AddBotToken`), not the script's (`AddRoutineToken`), and keeps what it
  had: a model drives it, so a Routine's run is never the owner's turn. A read Routine's check only reads. The access
  is the run's own snapshot (`RoutineScriptRunsFull`), not the Routine's current row. Learned from Hermes
  (`cron/scheduler.py:2232-2250`, a job's script runs before its agent) and OpenClaw's standing grants
  (`orchestration/approvals.go:45`); the owner chose the rest.
- **Claiming and grants.** `orchestration/routinestore` owns schedules, due-run claiming, pruning, and owner grants.
  Failing Routines notify the owner through the main Bot's chat and Lark Channels.
- **External delivery.** A script Routine's owner-set destinations (`routinestore.Destination`) are the owner's
  Connections (`whatsapp:<label>:<chat id>`, `zalo:<label>:<group id>`), each judged by the service proxy, or a Zalo
  Channel of the Routine's own Bot (`zalo-channel:<channel>:<chat>`, issue #2267), posted by `channels.Channels.Post`
  without the proxy: the bot is the Bot's account, not the owner's, and his list is the approval. Each delivers output
  (and at most one `MEDIA:` file) without retrying. A `not_delivered` or `unknown` run is reported in the Routine's
  chat (or Lark Channels when it has none) and recorded atomically with the run's settlement (`FinishRoutineRun` →
  `inboxstore.TellRoutineDeliveryTx`) as one idempotent owner Inbox item linked to the Routine's chat, without
  emitting `inbox.item_created`.
- **Granted secrets (issue #2422).** Only the owner's token sets a script Routine's vault secrets
  (`routines set <name> --secret NAME`, repeatable or comma-joined, `none` clears); `routines show` and the API list
  the names, never values. A change of the script by anyone but the owner (a Bot's `routines set`, an undo) clears
  them and tells the owner in the Routine's chat. At each run the runner reads each one through the control plane's
  vault adapter (recorded in `secret_reads` as the Bot's, with `routine_id` and `routine_run_id`, and masked from then
  on), fails the run before the script on a secret it cannot read, and writes them to the launcher's stdin after the
  run's token: a line `HYPOMNEMA_SECRET_<NAME>[_<KEY>] <base64 value>` each, then an empty line. The launcher exports
  them in the clean environment from a pipe, never on a command line. The run's kept output, and everything told or
  delivered from it, has the values masked.

## Meetings, speech, videos, and Muse

- **Meetings (`internal/controlplane/meetings` + `orchestration/meetingstore`).** Manages disk recordings, live
  multi-track audio mixing, transcription (`internal/controlplane/speech`), speaker suggestions, and note generation.
  A meeting recorded live may be translated as it is heard (`meetings.translate_to`): Soniox does it in the same
  stream, ElevenLabs does not, which the track's socket says (`heard`). A translated token names no word it is of, so
  `speech/live_translate.go` finds its line, also after the line was kept or the stream reopened. The translation is a
  column of its own (`meeting_lines.translation`) that only the live page shows; the notes and every other reader use
  `text`. A provider that refuses to translate is asked again without it, and the recording goes on.
  Beside it is a thread (`answers.go`, `answer_prompt.go`, after Project Raven): Assist, "What should I say?",
  Follow-up questions, Recap, Tell me more under a whole answer, and a typed question. Each asks a model from the
  original words of the last 300 lines, the unfinished ones and the prep note (`meetings.prep_note`). The note is in
  the instructions, with the owner's name when it is set (`meeting_settings.user_name`); what was said, what was typed
  and what the screen shows are only in the message, as data. An answer follows the conversation's language, a typed
  question's its own, and a recap is in Vietnamese. One answer is written at a time in a meeting, whoever pressed what;
  it belongs to the meeting, not to the page or the request, so closing the page or ending the meeting does not stop
  it, and deleting the meeting does. A row of `meeting_answers` has its number `n` in the meeting, the thread's order,
  and is `writing` until it is `done`, `cut_short` (some words, not all) or `failed` (none); one still `writing` that
  this process does not write is shown as cut short. Only a `done` one is sent again with a later request. The page
  reads them from `GET /meetings/{id}/answers/stream`, each frame the whole text so far.
  An answer also reads what was kept before the call (`meetings/answer_sources.go`): the memory about the owner with
  every request, and at most five passages of 500 words of the main Bot's notes and of past meetings, found by the
  words of the typed question or of the last 500 characters said (`orchestration/wordsearch`, shared with the chats'
  recall). They are in the message inside `<reference_documents>`, as data, for that request only. `answer_passages`
  and its FTS5 index hold the passages: a change of a source marks them stale by trigger, and
  `meetingstore.IndexPassages` writes them again at a start of the control plane and before a search. No trigger is on
  what a recording writes. The words are matched as written, so an English question rarely finds a Vietnamese passage.
  What the owner leaves out of a meeting (`meetings.left_out`: a kind, or notes and meetings by name) is not read; a
  source made later is read unless its kind is out. The page sends the choice it changed (`was`), and one kept meanwhile
  by another page is a conflict; a press waits until the choice shown is kept, and asks nothing when it is not. Reading all this is bounded at one second, and a failure costs the
  passages, not the answer.
  Online, Assist and a typed question send one frame of the shared tab, taken at the press
  (`web/src/features/meetings/meeting-picture.ts`); no other button does. The tab's video track therefore stays live
  in the sound's own stream, drawn nowhere, and stops with it. The picture goes to the model and is kept nowhere: the
  row has only `picture`, the preview is the page's that pressed, and of a request with a picture the gateway records,
  logs and returns no word of the provider (`CompleteStream`), as a refusal can quote what it was sent. Refused with
  the picture (400, 404, 413, 415, 422), it is asked once more without it, and `picture` becomes 0.
- **Videos (`internal/controlplane/videos`).** Composes narrated/captioned demo videos (`compose`, `captions`) using a
  pinned `ffmpeg`/`ffprobe` binary (`videos/ffmpeg`) and voice cache.
- **Generated videos (`internal/controlplane/videogen`).** Asks a video provider (Seedance on Volcengine Ark) for a
  video from a prompt, keeps each request as a `video_generations` row, and polls the provider every 10 s from the
  control plane; 20 failed polls in a row, Ark's `execution_expires_after` deadline, or an unknown status fail it. A
  video that succeeds is downloaded at once (Ark's link lasts 24 h) to `generated-videos/<id>/video.mp4` beside the
  database. Keys are vault secrets `video-seedance`, `video-seedance-<n>`; the switch, order and model (a name or an
  `ep-…` endpoint id) are the gateway's `gateway_video_providers`; each request ends in an unpriced `video/<model>`
  usage row on the asking chat's key, kept out of the text models' speed. A Bot's pi asks with `generate_video`,
  which returns the job at once; the same request from the same chat while its job is open gets that job
  (`request_hash`). When a job ends, `OnDone` wakes the asking chat with one line (`orchestration.WakeChat`); a done
  video's line carries `MEDIA:generated-videos/<id>/video.mp4`, which the Channels send for the Bot that asked
  (`channels.Videos`), within the same 30 MB envelope as a folder's file. The web chat does not resolve that
  reference. A request has one mode (`text`, `first_frame`, `first_last_frame`, `references`), whose input roles
  are the only ones it takes. A capability table per model family (`capabilities.go`) refuses, before Ark is
  asked and with a `SEEDANCE_*` reason, a mode, resolution, ratio, duration, sound, seed, draft or reference count
  the model does not take, and every request Ark answers 400 (a frame mixed with references, a fixed ratio with a
  frame on 2.5, a duration under 4); an `ep-…` endpoint takes the row of the model Ark names on its tasks
  (`ark_model`), and before that everything, without a price. Frames go to Ark inline as `data:` URLs; reference
  files go as `<public URL>/api/v1/video/media/<token>`, a read-only route with no sign-in whose random token is
  kept only as a SHA-256 in `video_generation_media` and expires when the job ends (no public URL: references are
  refused); the poller deletes a row 15 days after it expired, past any final of its draft. A references request may
  name its `task` (`reference`, `edit`, `extend`), sent as Ark's `omni_reference_task_type` on Seedance 2.5 only: an
  edit goes with ratio `adaptive` and duration `-1`, an extend with ratio `adaptive`, and other values are refused.
  Every input is kept at `generated-videos/<id>/inputs/<n>`, so "Make again" restores the files. A 2.5
  draft (480p, `draft: true`) is made final within 14 days by `POST …/{id}/final`, which sends Ark the draft's
  task id (`draft_task`) on the draft's key; `POST …/{id}/cancel` deletes a task while Ark still queues it. The
  seed asked is kept in `params`, beside the `seed` column Ark answers. The Studio's "Make a video" form reads the
  table from `GET /gateway/video` and estimates tokens as width × height × 24 × seconds / 1024.
- **Muse (`internal/controlplane/muse`).** Drives `muse.ai` accounts inside control-plane-owned browser contexts
  (`browser`) with its own `muse.db` and media directory, isolated from agent browser sessions.
