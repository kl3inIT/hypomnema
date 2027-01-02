# Orchestration

`internal/controlplane/orchestration` is the sole writer of orchestration state: Runs, Tasks, Dispatches,
Conversations, questions/Gates, events, nodes, accounts, machine providers, skills, and the scheduler. It runs no
worker itself.

## Single writer and store split

- **One SQLite writer (`_txlock=immediate`).** The control plane is one process with one SQLite connection opened
  through `internal/shared/sqlite`. Every write transaction takes the write lock at `BEGIN IMMEDIATE`, so concurrent
  claimers cannot both win without row locks. Read-only queries may use the read pool (`read_pool_test.go`), never
  mutating state.
- **Look before taking the writer.** A pass that usually finds nothing to write (`Reap`, `Schedule`, the sweep that
  finishes settled Runs) looks on the read pool first and judges again inside its transaction. A long read inside a
  write transaction makes the pins and limit readings, which wait one second for the writer, fail (issue #2892).
- **A reader of the placement loads only the parts it uses** (issue #2921). `loadPlacement` reads every fact, for
  `Schedule` and `CreateDispatch`, in their one write transaction, so that a Dispatch is placed on one view.
  The VPA samples alone are read on the read pool before it; the transaction reads `resource_sample_version` and reads
  them again when it moved. Triggers move it for every column `ListRecentDispatchResourceSamples` reads, so a column
  added to that query needs one, and a migration that rebuilds one of its tables makes the triggers again
  (`vpa_samples_test.go`).
  `ListAccounts`, which the gateway asks on every pick, `ListNodes`, profile availability and a refused login name
  their parts to `loadParts`. A part not named reads as empty, not as an error: a reader that starts to use another
  part names it, and `placement_parts_test.go` pins the statements of each.
- **The retention clean-up is not the reaper's (`Service.HousekeepLoop`, issue #2921).** `Reap` runs on every wake, so it
  looks only for what is urgent, ended cooldowns included: its delete is what makes ending a rest by hand answer
  `ErrCooldownChanged`. Old and surplus receipts, the transcript items of Dispatches settled 30 days ago and unused mask
  versions go in a loop of their own, a minute after the start and ten minutes after each pass, in short transactions
  with a random pause between two (`limits.go`, `Housekeep*`). Between passes the receipts may exceed `ReceiptKeep`.
- **`dispatches.items_dropped_at` marks a cleaned Dispatch.** The clean-up sets it in the transaction that finds no item
  left, and reads only the Dispatches without it (partial index `dispatches_items_kept`), so a pass does not grow with
  the history. The trigger `dispatch_items_undo_dropped` clears it for any item written later. A migration that rebuilds
  `dispatches` or `dispatch_items` makes the index and the trigger again.
- **Facade over domain stores.** A domain whose writes do not span other tables lives in its own `*store` package under
  `internal/controlplane/orchestration/` (`alertingstore`, `channelstore`, `githubstore`, `inboxstore`, `meetingstore`,
  `memorystore`, `profilestore`, `routinestore`, `userstore`) and is reached through accessors on
  `orchestration.Service`.
- **Store import invariant.** Store packages import generated sqlc queries, `internal/storeutil`, and `storeerr`, never
  the `orchestration` root (the compiler rejects the cycle). Any write that spans domains stays in the root, opens one
  transaction, and calls each store's `*Tx` methods; `*Tx` methods never start a transaction themselves.
- **Memory entry dates are the store's, not the text's.** Each `MEMORY.md`/`USER.md` line's last write is kept beside
  the text (`memorystore.Stamp`/`Dated`); a write dates only the lines it adds or changes, and a line from before dates
  were kept stays undated rather than taking the memory's `updated_at`, which would make a stale fact look fresh
  (#2176; Claude Code's memory-file timestamps, `CHANGELOG.md:10696`). Prompts show the day; `view` and `old_str` never.
- **Generated SQL stays inside its owner.** `.golangci.yml` `depguard` restricts sqlc packages to their owning store and
  `database/sql` to packages that own tables.

## Determinism and state transitions

- **No wall clock or `math/rand` in `orchestration`.** A clock is injected so lease, timeout, and cooldown tests are
  exact (`forbidigo` / `depguard` enforce this).
- **Guarded transitions from one table.** Allowed status changes for Runs, Tasks, and Dispatches live in
  `transitions.go`. Every status write is a guarded `UPDATE ... WHERE id = ? AND state IN (...)` that must affect
  exactly one row or return a conflict.
- **Unknown is a state.** `unknown` and `stop_unknown` exist wherever an outcome cannot be proven; silence or a timeout
  never proves a worker exited.
- **A silent node's Dispatch may end without proof** (issue #2929; owner, 2026-12-25). An `unknown` Dispatch ends
  `failed`, class `lost`, after `UnknownTimeout` (1 h). With the switch `silent_handover` on
  ([control plane](controlplane.md)) it ends that way after 17 min of its node's silence (`SilentHandoverAfter`,
  `silenthandover.go`), and its Task goes to another node: the **hand-over**. It takes all of this:
  - The node's last lease beat stated that it may release the worker, and the control plane still permits it: gateway
    model work, a Task that names no node, no request to a service pending or approved, and another node in contact that
    could run it (`whyStays`). What the node does with the permission is in [node and disk](node-and-disk.md).
  - No cancel is pending, and fewer than two nodes with unsettled work are silent. Two are a **hold**: nothing is handed
    over early, and each node still silent when it ends waits a fresh 17 min. A node counts for the hold for an hour
    after its last contact.
  - A Task's second such ending fails the Task (`tasks.node_silences`, `NodeSilences`); only the owner's reopen resets
    the count.

  Silence is what this process observed on its monotonic clock, since the node's last contact or its own start, so a
  restart starts the 17 min again. The Task's next Dispatch never goes to a node it was handed over from until it has
  started on another (`nodesHandedOverFrom`). A hand-over and a hold are each told in one durable wake-up a chat. No
  ending here says that the worker stopped. From its commit the worker's gateway key and agent key no longer
  authenticate, and push evidence that comes after an ending for silence is refused; its Git credential, and what it
  holds for other services, work as long as their hosts let them. Learned from Nomad's `stop_on_client_after`,
  client-go's leader election and Kubernetes' node lifecycle controller, as the issue cites them.
- **A lost worker is shown, never ended.** A Dispatch whose shim is gone while live processes of its cgroup scope remain
  and whose stop is not proven keeps its lifecycle status (`running`, `stopping` or `stop_unknown`) and gains
  `worker_lost` with `worker_lost_processes`, the live count the node's lease heartbeat refreshes
  (`nodeproto.DispatchHeartbeat`); the board, CLI and API say "worker lost, stop not proven", never running or failed.
  The owner is told once per Dispatch, latched in `worker_lost_alerted_at` so a later beat or a control-plane restart
  does not resend; it is sent off the heartbeat that found it, queued per node as a node's marks are (#2621), and the
  notice names the verified-scope kill of #1705, the only thing that ends such a worker by hand. Nothing ends, fails
  or retries on it: the reaper's no-progress sweeps leave it out, and the state ends only with the Dispatch's settle
  (a proven stop, a confirmed end, or one of the unconfirmed endings: a hello of its node that leaves it out, which ends
  a `stopping` one only under a pending cancel, a cancel on a silent node, below, or the owner's `tasks end-stop` of a
  `stop_unknown` one) or its outcome becoming `unknown` (issue #2576, owner 2026-12-11; Kubernetes
  marks the node and keeps the pod's phase, Buildkite names the agent `lost`:
  [research](../research/2026-12-11-lost-worker-state.md)).
- **A worker without progress is stopped before the next one starts** (issue #2956; Nomad's `alloc_watcher.go` holds a
  replacement until the one before it terminated). The reaper ends no Dispatch that a node still holds for its lack of
  progress: it records why and asks for the stop, as the loop guard does, and the Task gets no other worker until the
  stop is confirmed. A stop that is not confirmed is `stop_unknown`, as any other. `stop_reason` keeps which limit it was,
  and the Dispatch then ends by it:
  - `first_prompt_timeout`, a Dispatch down a chain with no progress in its first 5 min (`WorkerErrorFirstProgress`):
    `worker_error`. The Task goes to the next entry of its chain and no failure is counted, unless the worker had called
    a tool.
  - `no_progress_timeout`, none for 4 h (`ZombieNoProgressAfter`): `lost`, a failure counted.

  Both close the Conversation, so the next worker starts a new session with the recovery text, never the hand-off's, which
  says that an account met its limit. A report that comes while the stop is pending only confirms it; one that comes
  after `stop_unknown` is kept. A cancel asked meanwhile takes the place of `stop_reason`: the Task then ends
  `canceled`, with no next worker.
- **No message waits on a stopped Dispatch** (issue #3001). A message to a `stopping` Dispatch is refused unless the
  stop is a steered restart, whose next worker gets it. When a Dispatch ends under a cancel, or fails by the control
  plane's own stop (a loop, no progress), the messages still waiting on it are `superseded`.
- **Failure propagates.** Failing or canceling a Task marks its dependents `blocked` with a reason. Retry chains track
  failure counts, and loop/circuit guards (`loopguard.go`, `rate_limit_chain.go`) stop runaway retries.
- **A cancel says who and why.** A Task's `task.status` event to `canceled` carries `canceled_by` (`owner`,
  `coordinator`, or `control_plane`) and `reason` (`task_canceled`, `run_canceled`, `review_superseded`, …;
  `cancelcause.go`). A cancel that waits for a running worker to stop keeps its cause in the Dispatch's `stop_reason`
  until the stop settles, without moving the unknown-recovery deadline; the first cause asked wins, and a stop no cancel
  asked for that the owner ends (`tasks end-stop`) is the owner's `stop_ended` (issue #2782).
- **A cancel on a silent node ends by itself** (`silentcancel.go`, issue #2929; owner, 2026-12-25). A cancel pending on
  an `unknown` or `stop_unknown` Dispatch ends it `canceled` after 17 min of the node's silence, on the same clock as
  above, with the switch off too and whatever other nodes do; the reaper settles it before the hour and the hand-over.
  A hello that leaves out a `stopping` Dispatch under a cancel ends it the same way. The result says "stop not
  confirmed", and no replacement starts. A `stop_unknown` that no cancel asked for waits for the node, or for the
  owner's `tasks end-stop`.

## Fencing, leases, and idempotency

- **Epoch compare-and-swap.** Every Dispatch carries an `epoch`. Node writes are compare-and-swap on
  `(dispatch_id, epoch, state)` so a stale node or reconnected old lease cannot overwrite newer state.
- **Transcript exception.** Transcript items are accepted from the Dispatch's node at any epoch and in any state because
  trailing journal lines arrive after settlement. Items are keyed by journal line number and mutate no orchestration
  state; duplicate line numbers are ignored. One that comes after the clean-up is kept until the next pass.
- **Leases and reaping.** Claiming a Dispatch takes a lease renewed by heartbeats. A reaper expires stale leases and
  transitions lost Dispatches to unknown states rather than assuming exit.
- **Idempotency receipts.** Mutations from clients, channels, or nodes carry a request key stored with a payload hash.
  Reusing a key with a different payload is rejected; repeating the same payload returns the stored outcome instead of
  re-running the mutation.
- **Replay policy for external effects.** Side effects outside the control plane (push, PR creation, external messages)
  are classified `safe` or `never`. Intent is committed before the effect and outcome after; an interrupted `never`
  effect is never auto-replayed — the coordinator gets a recovery note and reconciles against the external system.

## Events, wake-ups, and scheduling

- **Transactional event log.** Domain events (`events.go`) carry identifiers only and are written in the same
  transaction as the state change (`storeutil` signals readers only after commit). Listeners run post-commit, must be
  idempotent, and must not depend on delivery order. Never request a reply through an event.
- **SSE resumability.** Client streams read the event log and resume from `Last-Event-ID`.
- **Chat wake-ups.** Run/Task/Inbox/Alerting events enqueue wake-ups (`chatqueue.go`, `alertingwake.go`, `inboxwake.go`)
  that trigger the Bot's coordinator turn without blocking the originating transaction.
- **Run custody and moved-Runs notices.** When Set as main chat changes a Bot's `main_chat` (`chats.go`,
  `run_custody.go`, #1169, #2156), open Runs bound to the former main chat move to the new main chat and emit wake
  notices in both chats. Stored `text` keeps Run/chat IDs and CLI instructions for `pi`, while `display_text` holds
  plain copy with no internal IDs; `clientapi/chat_notice.go` prefers `display_text` when set and falls back to
  `humanizeSystemWakeNotice` for pre-migration rows whose `display_text` is `NULL`.
- **Placement and role routing.** `scheduler.go`, `placement.go`, `load.go`, `vpa.go`, and `role_routing.go` match
  ready Tasks to eligible, non-drained nodes with fresh disk/resource samples, respecting profile fallbacks, account
  cooldowns, concurrency limits, and VPA `Initial` auto-sized requests (`p60 × 1.15` over 8-day/24h-half-life decayed
  finished-Dispatch history per `(profile, git host, repo)` -> `profile` -> `25m / 250 MiB` floor, with OOM bump `×1.2`
  / min `+100 MiB` and explicit YAML `requests` as override; issue #2287, p60 since #2700). A worker is placed by that
  typical use and capped at its series' high mark, `p95 × 1.15` (`dispatches.memory_max_bytes`, sent as the offer's
  `MemoryLimit`), only where it is above the node's default scope ceiling and never above its workers' slice; a profile's
  `limits.memory` wins (issue #2700, as Nomad's `memory` / `memory_max`). An OOM kill holds the series' ceiling, for
  the window, at least at VPA's bump of the ceiling it was killed at, as one sample among many moves no percentile. A worker goes
  only to a node whose slice holds its series' high mark, `p95 × 1.15`, not that floor, which only raises its ceiling up
  to the slice of the node it lands on (issue #3098; owner, 2027-01-02): one kill keeps no series off a smaller node,
  while kills that move the p95 do. While none of the nodes that hold the high mark can take the Task, at least
  one of them being full (another may have room but be under heavy load), and a smaller one would take it but for that
  mark, the Task waits `large_nodes_full`, which resolves by itself. The slice asked for is at most
  the largest of the nodes placement may choose for the Task, busy or not (not a drained, offline or named-only node, nor one the Task does not name, nor one without its tools, Task branch support or a worktree root). When a Dispatch is bound to one node (an open Conversation or a same-worktree hand-off), its CPU, memory and slice asks are capped to that node's allocatable capacity (`placement.capTo`) so VPA growth on larger nodes cannot strand it in `no_node_fits` (issue #2714; owner, 2026-12-13). Each role chain entry runs with its own effort,
  else its role's default, checked against what its runtime and model take when the routing is applied and lowered to
  the nearest level they take when it runs (`profilestore/role_effort.go`, issue #2155; [role routing](../role-routing.md)).
- **A chain entry may name a gateway combo** (issue #2868): `{runtime: omp, provider: model-gateway, model: <combo>}`,
  where the combo is a model of the gateway's table (`gateway_models`), read there with no `models:` line under the
  gateway's provider (`CheckModelTx`, `profilestore/combo.go`). Its vendor (`EntryVendorTx`, which every vendor check
  of the scheduler uses) and its effort (`EntryEffortTx`) are its first target's, where every request starts. A combo
  whose targets are of more than one vendor is refused in a reviewer's chain, where one vendor stands for the entry,
  when the routing is applied and when the combo is written (`CheckReviewerComboTx`, issue #2872). A Dispatch records
  its entry's vendor in `role_chain`, so a refusal stays that vendor's after the combo is edited (`dispatchVendor`).
  Where no chain records it, the vendor of a combo is never read from its name (issue #2917). `review_of` takes the
  vendors of the targets that answered the author's last Dispatch (its usage rows, read even after the combo is
  deleted), else of the combo's targets, and `mixed` for
  several (`authorVendor`). No chain entry is `mixed`, so such a review may still go to a vendor that wrote part of the
  work. A reviewer Task that names a combo of several vendors is refused (`ReviewerEntryVendorTx`).
  An alias the provider still declares under `models:` keeps what its name says, as before. The gateway moves between
  the combo's targets inside one request ([model gateway](model-gateway.md)); the Dispatch fails `rate_limited`, and
  the Task goes down its chain, only on the gateway's 429 once every target is exhausted. A combo's wait
  (`gateway_model_cooling`, a rate-limited Task's `not_before`, an exhausted entry) ends early when an account of any
  target's runtime is freed and can serve that target's quota group (`resolved.comboTargets`, `freedSince`).
  Placing the combo needs none of those accounts (`gatewayHasAccount`), as a target such as OpenCode Free has no account.
- **A banned account is off, and its Task moves on at once** (issue #2401). A Dispatch that ends `rate_limited` with
  cooling code `auth` (agy's ban, a disabled or unverified account) cools its account for `auth` and takes that one
  account off (`account_refused`, `takeRefusedAccountOff`), both with the worker's words, not `rate_limited`, without
  adding an Inbox item (the Models page shows it as refused for good; issue #2806). It sets no rate-limit hold on the Task and counts toward no entry's rate-limit retries
  (`limited`). An account off or resting for `auth` or `billing` (`accountGoneForGood`) binds its Task's open
  Conversation no more: the Task hands off in its worktree with `handoffSpec` to another account of the same entry
  (`placeHandoff`), and with none free waits or goes down its chain as an unbound Task does: on busy accounts for
  `EntryFullWait`, on cooling ones as they cool, and with no other account at once (`noAccountFor`). An account resting
  on `usage_limit` (`accountOnUsageLimit`) also hands its Task off in its worktree with `handoffSpec` to another free
  account of the same entry (`placeHandoff`, when no service write was approved for the Task) or down its chain
  (`placeRoleBackup`) when the entry has none, while keeping its own-account `usage_limit` wait reason when nothing can
  take it (issue #2859). This holds for a Task that names its model, or is on its chain's last entry: settle
  holds no `not_before` for it. A usage_limit account does not keep its Task
  on a full entry: it goes down its chain after `EntryFullWait`. A short `rate_limit` still waits on its account unless every account of its entry rests, which sends it down its chain as before.
- **A hand-off tells the next worker what every earlier worker of the Task did** (issue #689). `handoffSpec`
  (`handoff.go`) reads each earlier Dispatch, newest first, and keeps, within 36,000 characters and no count of items,
  the newest worker message, tool result and file change, then the workers' messages, then the other items, newest
  first (t3code's `selectHistory`); a tool result keeps its last 2,000 characters, where a test run's verdict is. Each
  block names its Dispatch, and a note counts what each left out, which the worker reads with `task_transcript`: by
  its Dispatch key, a worker reads only its own Task's Dispatches. `handoff.go` is on `prompt-eval-check`'s surface,
  and the worker eval's hand-off cases build their spec with `HandoffSpec`.
- **A recovery Dispatch gets the same text with its own intro and rules** (issue #2955). `recovery` is set when the
  Task's last Conversation closed `interrupted` (a lost node, a worker that never started or exited without a report, a
  failed resume). The next Dispatch also inherits it when the last one had it and its worker never started (no
  `started_at`), so an offer that expired or was withdrawn, a failed start or a low-disk decline does not lose it
  (issue #2970). `recoverySpec` (`handoff.go`) replaces the usage-limit intro, on any node and with or without
  `handoff`, and states only what holds for every such ending:
  nothing says the earlier worker stopped. For a Task that pushes (`taskPushes`, the opposite of the node's
  `preservesReadOnlyWorktree`) it adds that the push branch may hold that worker's commits, to fetch and merge first,
  since a node may start the worktree from the base and the push is never forced.
- **A login the vendor refused rests its account until the owner signs in again** (issue #2724). The vault's
  login-required mark on an account's secret (`ListLoginRequiredAccounts`) makes placement treat the account as
  cooling with code `auth` and `checkAccount` refuse it; a new sign-in writes a new secret version and clears the mark.
  When every worker account is marked, profile availability and the waiting Task report `login_required` (with no
  cooling-until time). An agy offer whose account gives no token
  pair is taken back (`WithdrawOffer`, nodeapi `push`): the Dispatch expires with no failure counted, the account rests
  `NoCredentialsCooldown`, and placement chooses another account or the next chain entry.
- **Placement by measured load (`load.go`, issue #2287 part 5).** Beside the declared-request fit and the 1 GiB
  memory floor, a new Conversation goes to a node only while its measured load stays under 65% CPU and 95% memory of
  its allocatable (Koordinator's LoadAware defaults): the average of its heartbeats of the last 60 s
  (`nodes.recent_stats`), plus each unsettled Dispatch made within 60 s before its last stats at request × 0.85 CPU /
  0.70 memory, plus the new one's estimate. Stats 180 s old refuse the node; a node that never measured is placed by
  requests alone. A Conversation that continues keeps its node, as with the memory floor. The wait reason is
  `nodes_busy`, which resolves by itself.
- **A failed start moves the retry; proven ones mark the node** (issue #2261). A first Dispatch that ended
  `start_failed` with nothing in its Conversation closes it `never_started`, and for an hour the Task's retry skips
  that node while another node could run it, waiting `nodes_full` for one that is full (`pickNode`). The failure counts
  toward the breaker at once and is taken back when the Task starts on another node; only then does it count against
  the node. `StartFailuresBeforeUnavailable` (3) such Tasks in a row, with no worker starting there in between, mark
  the node unavailable with reason `start_failed` (`ReportStarted`, `startProves`); a hello, `nodes resume` or a
  worker starting there clears it, and the owner is told of the mark and its clearing in the main chat
  (`controlplane/nodemark.go`). A Task that starts nowhere fails at the breaker and marks no node; a lone node is
  never marked.
- **A start refused for the model or provider cools and moves on** (issue #2866). When an `agy` worker fails before
  `session/prompt` because the account does not offer the model (`session/set_model` `-32602 "Unknown model ID"`,
  mapped via `agy.SelectModelFailure` / `nodeproto.AgyErrNoModel` to `rate_limited` with `rate_limit` and a summary
  naming the account and model), has no quota (`rate_limited` with `rate_limit` or `usage_limit`), or fails auth
  with a 401 (`rate_limited` with `rate_limit`, a bounded rest as the gateway rests a refused key; only a ban or
  verification demand carries `auth`), it settles `rate_limited` from `DispatchStarting` instead of `start_failed` (without
  sending a synthetic `ReportStarted` on adoption). Antigravity model/quota limits cool per quota group (`gemini` vs
  `3p` in `account_group_cooldowns`, via `agyquota.ForModel`, matching `modelgateway/antigravity_quota_group.go`),
  resting `AntigravityRateLimitCooldown` (30s) for `rate_limit` and `UsageLimitCooldown` (30m) for `usage_limit` when
  no reset is named (`RateLimitCooldown`, 1m, for other runtimes); `auth` (a ban) cools account-wide in `account_cooldowns` for
  `SuspendedCooldown` (24h) and takes the refused account off. A group rest stays on `Account.GroupCooling`, not
  `CoolingUntil`, so the gateway rests only the model's group (`subscription.groupRestOf`) and a Gemini refusal
  does not refuse Claude. A retry after a refusal picks a free account not yet tried in the streak before one that was. A never-started first Conversation closes
  `never_started`, while a follow-up refused at startup on a live Conversation hands off in the same worktree to
  preserve prior work; `not_before` is skipped for non-gateway accounts, untried free accounts on the same entry are
  preferred before advancing down the chain, and `failure_count` does not rise. Ordinary
  startup failures (including non-`agy` startup RPC errors) keep `start_failed`.
- **A refused login moves the Task on; it blocks only when nothing is left** (issue #2895, `login_fallback.go`). A
  Dispatch that ends `needs_auth` under an account of its own (`agy`) rests that account for `auth`
  (`NeedsAuthCooldown`, 1h, still in use), and the Task goes to another account of the same entry,
  else down its chain. An account that may serve again from a moment after the Dispatch started (`freed_at`: signed in
  again) is not rested for that old refusal (issue #2924). Through the gateway the notice names the account of the
  newest request refused with 401 or 403, or with Anthropic's 400 for a disabled organization. Through the gateway,
  which had already tried every account of the entry, the entry is
  skipped by placement (`refusedLogins`, "skipped, its login was refused") until an account of it is signed in, added
  or turned on (`freedSince`) or the owner reopens the Task, which starts its attempts again. Any other entry counts as
  left, an earlier or a resting one too. The Task blocks with `needs_auth`, its event naming the message, the model and
  the account, when no account or entry is left (`leftAfterLogin`), at `MaxTaskAttempts`, or once a request to a
  service was approved for it. When it moves on, the escalation `needs_login` still tells the owner which account needs
  a login; it is never a `repeated_failure`.
- **A waiting Task says the cause in words** (issue #2895). `gateway_model_cooling.reason` keeps the provider's words
  (or `egress node unreachable`, `model circuit breaker open`); the waiting reason puts them on the line after its
  first (`waitCause`), and for a Task that names only its runtime a line saying that nothing else runs it.
- **A Task that names its model goes down its role's chain too** (issue #2895; owner, 2026-12-23). The model is the
  chain's first entry, once, and the role's entries follow it in their order, on their own runtimes
  (`chosenRoleChain`, `pinFirst`); a profile with fallbacks is the same (`profileChain`), and one without has nothing
  to go to, so its Task waits. Every rule of the chain holds: a limit, a refused login, a worker error, a policy
  refusal and an approved write do what they do for a Task that names none, and a review still never runs on its
  author's vendor. Creating the Task refuses a model that is not served; one served no more later is passed over
  (`taskRoleChain`, `resolveRoleStart`). A Dispatch on another entry records the model the Task names and why it could
  not be used, in the provider's words (`dispatches.left_model`, `left_reason`, `left_model.go`), and the Task panel
  shows both with the model it runs on. A Task that names only its runtime stays on it (`strictRuntime`).
- **A Task's attempts in a row are bounded** (issue #2766). Beside the breaker (`BreakerFailures`), the worker_error
  fallbacks (`WorkerErrorFallbacks`) and a chain entry's rate-limit retries (`RateLimitEntryRetries`), every Dispatch
  that ends failed or abandoned counts in `tasks.attempts`; at `MaxTaskAttempts` (30) the Task fails, after its account rests as
  usual, so a long role chain does not multiply its calls (`attemptsUsed`, OmniRoute's `maxGlobalAttempts`). A policy
  refusal or a login at the cap still blocks the Task, so a refusal stays the owner's to reopen. `ResetTaskFailures` clears it with `failure_count`.
- **Unanswered worker questions reach the Inbox** (issue #2557). A question to the coordinator open
  `QuestionInboxAfter` (10 min) gets one open Inbox item given to the owner (`inboxstore/questions.go`, keyed
  `hypomnema:question:<id>`); the coordinator may still answer. The item closes done on the answer and dropped when
  the question ends unanswered; the reminder and forward of issue #2091 go on beside it.
- **Named-only nodes and Tasks that name a node.** A Task may name a node (`tasks.node_id`, `tasks create --node`, by
  id or name, checked at create); a node may be `named_only` (`hypomnema nodes set <node> --named-only on|off`, the
  API's `named_only`, the Machines page menu). `nodeLoad.chooses` (`placement.go`) filters every new Conversation:
  a Task that names a node goes only there, one that names none never goes to a `named_only` node, and the waiting
  reasons (`anyReaches`, `anyHas`, `anyAtLimit`, ...) count only those nodes. Retries and recovery after a lost node
  start new Conversations through `pickNode`; a hand-off to another chain entry or after a failed resume
  (`placeHandoff`) stays in its worktree only on a node the Task may choose, else starts through `placeNew`; and a
  direct `CreateDispatch` of a new Conversation is refused elsewhere (`conversationFor`). A Conversation that goes on
  stays on its node, as a Kubernetes cordon leaves running pods. While the named node is offline or its machine is
  off, the Task waits with `named_node_offline:<name>`, which is not escalated and which a busy account does not
  hide (issue #2297).
- **A review's pull request is the one its Task was given** (`specReviewTarget`, issue #2932): the spec's
  `Review pull request:` line, else another stated `Review the PR <url>` line, the heading's URL, or the only URL in the
  spec. A spec that names several without saying which, or none, records no verdict and no finding. The head comes from
  the result; what the result or its evidence names as the pull request is not read.
- **Per-repository review commit status.** `repos.review_status` (`reviewstatus.go`, `reviewgate.go`, issue #2265)
  controls whether the control plane queues and posts commit statuses (`hypomnema/review` on GitHub, `review` on
  GitLab) for a repository. It defaults to on on GitHub and off on GitLab. When off, reviews still run and record
  their verdicts in `review_verdicts` for the Run and coordinator Bot, while no pending/success/failed status is posted.
  When a `correct` verdict queues a status, its coordinator wake waits until `PostReviewStatuses` posts `success` at
  that head or records why it could not (`review_statuses.woken_at`, `EscalationReviewStatus`), and an ended author's
  `ready_to_merge` wake waits until that queued status finishes (issue #2837).
- **A review's note and threads on a GitLab merge request.** `repos.gitlab_review_comments` (issue #2930), off by default and
  apart from `review_status`; on GitHub it does nothing. While it is on, each verdict on a full head SHA queues a row
  in `gitlab_review_notes` (`gitlabnotes.go`), so a verdict from before it was on is never posted, and turning it off
  ends the waiting rows. The note leaves out the findings of reviews given another merge request (`assignedRequest`),
  which verdicts recorded before issue #2932 may be on. Last before each write others can see, after the notes, drafts or thread it depends on
  are read, the merge request is read again: it must still be open at that head, and then the row must still wait as it
  was read (`ReviewNote.Due`). Only a change made during that check or the write itself can come too late; so can a
  person's answer in a thread that is being closed.
  `PostGitLabNotes` tries each row every minute for up to a day and records how it ended:
  `posted`, `closed`, `moved`, `switched_off`, `unfollowed`, `refused` or `expired`. The note is built from
  `review_findings` as that verdict left them; the findings that name no line are kept in the row only, and nothing
  tracks whether they were fixed. The review's `## Evidence reminder` is a section of its own there, read from the
  result that gave the verdict (`ReviewResultAt`), not from a later follow-up's. `githost.KeepNote` finds our note by the token's own user and the
  `<!-- hypomnema-review -->` marker, which makes a retry after a lost answer safe. Every text a model wrote goes
  through `noteText` or `noteLine` (`gitlabnotetext.go`): masked, cut, then neutralized, in that order.
  The threads (`githost/reviewthreads.go`) keep no state of ours: each pass lists GitLab's threads and drafts and does
  what is missing, first the threads, then the note that links them, then the replies and resolving. A thread is ours
  by the token's own user and the finding's `<!-- hypomnema-finding <id> -->` marker at its start. One a person
  resolved is neither reopened nor opened again; one a person deleted leaves no trace and is opened again by the next
  review. A finding is placed on the diff version of the head it was found at; what has no place, or is refused, stays
  in the note with its text. New threads are draft notes published in one batch where that cannot take a draft that is
  not ours: GitLab 19.7 and later takes the ids to publish, and before it the account must be a bot's (`bot` of
  `GET /user`) that holds no other draft. Otherwise they are published one by one, each with its own mail. A thread is
  closed only while it holds nothing but our opener, our marked reply and system notes: the account may be a person's,
  who answers with it too. Drafts of ours that a stop left are deleted by the next pass, also when it
  finds the merge request moved or closed; when the row ended meanwhile (the switch went off, or a day passed), by the
  next review.
- **The automatic review of a GitLab merge request no worker made** (`outsidereviews.go`, `outsidereview.go`, issue
  #2930, [ADR](../decisions/2026-12-24-review-outside-merge-requests-on-gitlab.md)). The same switch, on a ticker of its
  own (`pullrequests.FollowOutside`, every 2 minutes). `outside_review_repos` has a row per time the switch is on, made
  and deleted in the switch's transaction (`syncOutsideReviews`); a pass applies what it read only to the row that
  started it. `outside_requests` holds each merge request as last seen. A new head, leaving draft or entering the base
  branch starts 10 minutes of quiet, then a review; a pass that sees no change writes nothing, so next-try times are in
  memory. Only a read of the merge request alone ends a row, never its absence from a list. The first complete listing
  makes what was opened before the switch, on GitLab's clock, a baseline: only its next change is reviewed.
    A pass in which a call to GitLab fails keeps what it read but starts nothing on that repository. Another base branch
    releases the rows into the old one in the settings transaction (`dropOutsideReviewsOffBase`); those into the new one
    are a baseline.
  - *Limits*: 5 reviews a merge request, 5 starts an hour a repository, 2 at once; 200 KiB of diff (`EnoughDiff`).
  - *Ownership* (`outsideOwnerOf`): a worker's by its branch or its lookup row, whatever became of the Run; a Task of an
    open Run that pushes to its branch takes it over, which cancels a live review; the author only makes it wait.
  - *The Run* has `created_by` `gitlab`, a name `CreateRun` refuses to anyone else, and is what every reader asks to
    leave these reviews out. `ListReviewVerdicts` does not give their verdicts: fix rounds, statuses, auto-merge, stalls,
    the Inbox and a worker's own review of the same head never see one. Only the findings ledger reads them
    (`ListAllReviewVerdicts`). A new reader of verdicts uses the first, unless it writes nothing but the note.
  - *The result* goes to the merge request and head its row assigned (`recordOutsideReview`), whatever its text names;
    one no row waits for stays on the Run. `ask` is refused. A gate at `finish` and a policy or login refusal fail the
    Task, so that it does not hold one of the two places.
- **The body a verdict judged.** Each read of the host keeps the pull request body's SHA-256 in `review_heads`; the first
  Dispatch of a reviewer Task since its last verdict copies it to `review_body_snapshots` as it starts, and the verdict
  takes it (`snapshotReviewBody`, issue #2848). It is never filled in later, from the read that delivers the status or
  makes the fix round: an edit made after the reviewer read would then pass for the body it judged. Unknown means a fix
  round without a push is reviewed again. `fixRoundBodyChanged` compares it with the newer of the last
  `publish_pr_body` record and the body the host holds.
- **Auto-merge of an outside pull request.** `repos.merge_outside_on_correct` (`reviewautomerge.go`, issue #2510)
  is read when a queued review status of a pull request no worker made is posted: a `correct` one at the current head
  turns the host's auto-merge on before the status (never a direct merge), any other turns it off, and once on the
  reviewer's Dispatch notes the pull request (`pull_request_lookups`), which holds its Run open until it merges or
  closes ([CI runbook](../ci.md)).
- **Who owns a followed pull request's next step.** After a Task succeeds, its pull request is followed each minute
  (`pullrequests.go`). With auto-merge on, `settling` sends the author a follow-up on a conflict or a failed required
  check. With auto-merge off, a green head without a conflict gets its review (`reviewstart.go`), a verdict gets its
  fix round or auto-merge follow-up (`reviewrounds.go`), and a conflicting or red head with no incorrect verdict gets
  one Task continuing the author's (`ci_fix`, issue #2370), on the pull request's real head branch and fork. Its spec
  uses `settling`'s wording, and a canceled check (`RequestState.Canceled`) is run again once before it counts as
  failed. Each step is taken once per head and action (`review_rounds`) and wakes the coordinator with a
  `review_round` escalation. At the review round limit, `ci_fix` makes no Task and tells the coordinator that the owner
  decides. No step turns auto-merge on. A fix round that succeeds with the head unchanged gets one same-head
  follow-up on its review Task (`rereview`, counted as a review round, issue #2804). An author Task that ended failed or
  canceled is never run again for itself: after a correct verdict, a green head gets a `ready_to_merge` wake and a
  conflicting or red one gets `ci_fix` (`settleEndedTaskPullRequests`).
  A correct review's `## Evidence reminder` (`evidencereminder.go`, issue #2976) goes with the message or Task the
  author gets anyway: the auto-merge follow-up, `ci_fix`, and `settling`'s follow-up. It makes no step of its own and
  holds none, and no reader of a summary's findings sees it. An incorrect review goes to its fix round whole;
  `settling`'s follow-up, which comes first when auto-merge is on, carries its reminder too and says that the verdict
  holds.
- **Migrations.** Add migrations with `make migration-create NAME=...` (timestamped while writing) and run
  `make migration-fix` after merging `main` before pushing (and again if `main` took the number while the PR was open;
  #2770). Never edit a numbered migration already on `main`; CI enforces both rules.

## Testing trap

- Tests that need a migrated SQLite DB should use `internal/shared/sqlite/sqlitetest` (`sqlitetest.Open` clones a
  once-migrated DB with `synchronous=OFF`; `Chain` caches intermediate versions for migration tests). Keep `sqlite.Open`
  (`synchronous=FULL`) for durability, crash-recovery, rollback, and multi-process tests.
