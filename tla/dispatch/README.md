# Model check of the Dispatch lifecycle (issue #1464)

A TLA+ model of one Dispatch between one node and the control plane, as the code is on `main` at **cfc3c083**
(after #1444's fix, PR #1467), checked with TLC. It is the owner's one trial of pstack's
`create-formal-verification-skill` and `statechart` (cursor/plugins e58dd04), approved on 2026-11-30. It is not a CI
check, and nothing here is product code.

## The rule

> When the worker has reported finished, its result is saved, or the Task runs again with a clear reason.

(#1444's "Rule", word for word in #1464.) The owner's reading, asked on 2026-11-30: a Task the owner canceled is fine;
a result that waits for someone to abandon the Dispatch breaks the rule. In the model:

| Words | Model (`DispatchReport.tla`) |
|---|---|
| the worker has reported finished | `h.done`: the worker called `finish` (`WFinish`) |
| its result is saved | `Saved`: the Dispatch settled with the worker's result (`succeeded`) |
| the Task runs again with a clear reason | `RunsAgain`: the control plane settled the Dispatch failed with its reason, and the Task was retried (`afterSettle`'s `countFailure`) |
| a cancel is fine | `Canceled`: the Task ended `canceled` |
| waiting for an abandon breaks it | there is no abandon step; a state with no system step left is a break |

The rule is checked twice: `ResultKept == h.done ~> Kept` (a liveness property, under weak fairness of every step
the system takes by itself), and `NotStuck`, an invariant that gives short paths: a finished worker's Dispatch is
never left where only a fault, the owner or an abandon could move it. Both find the same paths. `TrueReason` is a
stricter side check, not the rule: a retried Task's reason is not "start failed" or "not started" for a worker that
finished.

## Run it

```sh
export TLA2TOOLS=/path/to/tla2tools.jar   # v1.7.4, sha256 936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
export JAVA=/path/to/java                 # Java 11 or later; checked with Temurin 25.0.5.1+2
tla/dispatch/runs.sh                      # every run of this report, about 35 s; prints ok or UNEXPECTED for each
tla/dispatch/check.sh NAME KEY=VALUE...   # one run of MC.cfg with constants replaced, output in $TMPDIR/tlc-dispatch/NAME
```

The versions are the ones pstack's `statechart` pins (`scripts/run.ts:68-69`). Each run is capped by `check.sh` at
`TLC_MEM` of heap (3g), `TLC_TIME` seconds (1800) and twice the heap in virtual memory. Every run here took under
5 s and at most 7,810 distinct states. Do not run it on zm (#1464). The chart: pstack's
`statechart DispatchReport.tla --config Chart.cfg --view view.mjs --out DIR`, with `TLA2TOOLS` and `JAVA` set.

| File | What |
|---|---|
| `DispatchReport.tla` | the model |
| `MC.cfg` | the main configuration: the code at cfc3c083, two faults, the owner's cancel and the loop guard |
| `Guards.cfg`, `Guards-write.cfg` | the bounds the guards are broken in |
| `Chart.cfg`, `view.mjs`, `chart.mmd` | the chart, drawn with `/statechart` |
| `breaks/*.patch` | each guard broken in the Go code, as the model's `Broken` constant breaks it |
| `internal/e2e/dispatch_model_test.go` | the replays of the findings on the real control plane and daemon |

## Bounds and what is left out

- One Dispatch, one node, one worker process; at most `MaxFaults` faults (0 to 5) of the kinds in `Faults`:
  `disconnect` (also a control plane restart: what is in flight is lost), `restart` (the daemon; the worker's shim
  runs on), `lapse` (a lease runs out while the node renews it: a slow network, a control plane away), `transient`
  (a report answered transient), `write` (the node's `db.Start` fails; not in #1464's list). Messages on one
  session are delivered in order (one WebSocket, `session.handle` answers in turn); a lost message is a dropped
  session.
- The search bound `Bounds` (four messages each way, nine reports) is never reached in these runs (checked with it as
  an invariant at one, two and five faults), so TLC's warning about constraints during liveness checking does not
  change these results. `NoEndWhileReattaching` and `WriteFailsOnlyAdopted` are action constraints used only for the
  guard runs, to leave out findings 2 and 4; they are stated where used.
- Not modelled: questions, effects, items other than the loop guard's, gates (a Gate's finish is admitted as a
  success is), worker failures other than `finish` and a stop, a second Dispatch of the Task, the scheduler, the
  coordinator, abandoning, and queue expiry. A heartbeat is one message whose answer may carry the stop; the
  `stopped` report is taken as confirmed. The Supervisor's setup and launch are one step with the accept's answer.
  Time is abstract: a lease runs out without a fault only once the node holds the Dispatch no more.
- A pass covers this model under these bounds, not the code.

## The code each part describes (at cfc3c083)

| Model | Code |
|---|---|
| `Apply` "accept" | `AcceptDispatch`, `orchestration/dispatch.go:283`; SQL `AcceptDispatch`, `queries/dispatches.sql:87` |
| `Apply` "reattach" | `ReattachDispatch`, `dispatch.go:679`; SQL `Reattach`, `dispatches.sql:155` |
| `Apply` epoch check | `checkEpoch`, `dispatch.go:1377` |
| `Apply` "started" | `ReportStarted`, `dispatch.go:427`; SQL `MarkStarted`, `dispatches.sql:111` |
| `Apply` "finished", `Reportable`, `SameFinish` | `ReportFinished`, `dispatch.go:570`; `reportable`, `dispatch.go:557` |
| `Apply` "exited", "stopped" | `ReportExited`, `dispatch.go:524`; `ReportStopped`, `dispatch.go:503`; `settleStopped`, `dispatch.go:545` |
| `Settle`, `MarkUnknown` | `settle`, `dispatch.go:728`; `afterSettle`, `dispatch.go:839`; `markUnknown`, `dispatch.go:999`; the table, `transitions.go:34` |
| `CPReport`, `CPTransient` | `session.handle`, `nodeapi/nodeapi.go:950`; `apply`, `nodeapi/reports.go:18`; receipts in `nodeCall`, `dispatch.go:1281` |
| `CPBeat` | `Heartbeat`, `dispatch.go:385`; SQL `RenewLease`, `dispatches.sql:96` |
| `CPPushStop` | `session.push`'s stops, `nodeapi.go:831` |
| `Hello` | `NodeConnect`, `orchestration/connect.go:63` (one transaction): `settleMissing`, `connect.go:105` (SQL `ListLiveDispatchesOfNode`, `queries/connect.sql:15`); `disposition`, `connect.go:136`; SQL `RetainLease`, `dispatches.sql:104` |
| `LeaseRunsOut`, `LeaseLapses`, `ReapLease`, `ReapStop` | `Reap`, `dispatch.go:1039`; `reapLeases`, `dispatch.go:1115` |
| `OwnerCancel` | `cancelTask`, `orchestration/service.go:779`; SQL `RequestStop`, `dispatches.sql:139` |
| `LoopStop` | `judgeProgress`, `orchestration/loopguard.go:28-91` |
| `NOffer` | `offered`, `node/daemon/handle.go:115`; `AddOffer`, `node/statedb/statedb.go:91` |
| `NAckGone`, `NAckTransient`, `NAckAccept`, `NAckFinal`, `NAckStarted` | `acked`, `handle.go:134`; `applied`, `handle.go:194` (accept and reattach `:201`, final `:250`); `release`, `daemon.go:807` |
| `NAckBeat`, `NStopMsg` | `acked`'s heartbeat, `handle.go:140`; `beat`, `handle.go:341`; `stop`, `handle.go:330`; `Supervisor.Stop`, `node/runner/supervisor.go:517` |
| `NBeat` | `renewLeases`, `daemon.go:656` |
| `NRetry` | `time.AfterFunc` in `acked`, `handle.go:165`; `sendDurable`, `daemon.go:800` |
| `NDispose`, `Adopt` | `dispose`, `daemon.go:423`; `adopt`, `daemon.go:460`; `submit`, `daemon.go:879`; `Supervisor.Adopt`, `supervisor.go:472`; `Supervisor.Release`, `supervisor.go:556` |
| `NOpen`, `Replay` | `session` and `openOut`, `daemon.go:494`, `:623` |
| `Send`, `SendDurable`, `Held`, `WaitsForStart` | `send`, `daemon.go:721`; `sendDurable`, `:800`; `held`, `:782`; `waitsForStart`, `:768`; `StartPending`, `statedb.go:286` |
| `NStarted`, `NStartFails` | the journal reader `tail`, `supervisor.go:723`; `Worker.Started`, `supervisor.go:193`, `startFailed`, `:217`; daemon `Worker.Started`, `handle.go:382`; `DB.Start`, `statedb.go:130` |
| `NStartRef`, `NStartReport` | the code before #1444 (ecff2502): `SetProcess`, then the start report |
| `NEndedStarts`, `NEnded`, `FinalOf` | `Supervisor.ended`, `supervisor.go:854` (the start first, `:906`); `Worker.end`, `handle.go:433`; `DB.End`, `statedb.go:148` |
| `WCli`, `WFinish`, `WStops` | the worker's CLI: its first line, `finish`, and its exit on the shim's stop |
| `Disconnect`, `NodeRestart` | faults |

What is one step in the model is one transaction or one message handled in the code: each `Apply` is one
`nodeCall` transaction, `Hello` is `NodeConnect`'s transaction, `NStarted` is `DB.Start`'s, `NEnded` is `DB.End`'s,
and each `NAck*` handles one answer as `handle` does.

## Guards: each broken alone

Each guard of the rule was broken alone in the Go code, in a scratch copy (`breaks/NAME.patch`), and the model
brought in line with the break (`Broken={"NAME"}`). The patch's package tests and `internal/e2e` were run on each.

| Guard (code) | Existing tests | The model |
|---|---|---|
| `atomicStart`: `DB.Start` records the process and queues the start in one transaction (`statedb.go:130`) | **pass** (not caught) | caught, 1 restart |
| `adoptStartQueued`: `Adopt` takes `started` from `StartQueued` (`supervisor.go:481`) | caught (4 runner tests) | caught |
| `hold`: a final report waits behind an unanswered start (`daemon.go:782`) | caught (1 daemon test) | caught |
| `replaySkip`: `openOut` skips what waits for a start replayed before it (`daemon.go:635`) | caught (1 daemon test) | caught, with 2 faults; missed with 1 |
| `releaseOnReject`: a refused start also releases what waited for it (`handle.go:186`) | **pass** (not caught) | caught |
| `unknownTakesResult`: an `unknown` Dispatch takes a success (`dispatch.go:561`) | caught (1 orchestration test) | caught |
| `endedStarts`: `ended` reports an adopted worker's start before its finish (`supervisor.go:906`) | caught (1 runner test) | caught only by `TrueReason`, with the write fault: the Task runs again as "start failed", which the rule's words allow |
| `leaseReaper`: lost leases are reaped (`dispatch.go:1047`) | caught (12 orchestration tests, 3 replays) | **missed** in the guard bound |
| `settleMissing`: a hello settles a live Dispatch the node no longer holds (`connect.go:73`) | caught (4 orchestration tests) | **missed** in the guard bound |

The two the model misses matter only once a node has dropped a live Dispatch, which is what findings 1 to 3 are;
the guard bound leaves those out. The two the tests miss are the model's gain.

## Findings

On the code at cfc3c083 (paths: `runs.sh`; each was replayed on the real code, `internal/e2e/dispatch_model_test.go`):

1. **#1496.** The loop guard's stop, or the owner's cancel, reaches the control plane while the worker's finish is
   in flight. The finish is refused during the stop; the node forgets the Dispatch on the refusal; the lease runs
   out; `stop_unknown`, Task blocked. No fault is needed. Replay
   `TestModelFinding1AFinishDuringALoopStopIsRefusedAndTheTaskWaits`.
2. **#1497.** A lease lapsed and the node is reattaching; the worker finishes before the reattach's answer, so the
   finish carries the old epoch and is refused as stale after the reattach commits. One fault. Replay
   `TestModelFinding2AFinishQueuedBeforeAReattachsAnswerIsRefusedAsStale`.
3. **#1498.** A node restart between a reattach and its answer queues a second reattach; its refusal makes the node
   kill the worker the first one kept. Two faults. Replay `TestModelFinding3ASecondReattachsRefusalReleasesARunningWorker`.
4. Not filed, not replayed: with the write fault, a worker the node launched itself whose `DB.Start` fails sends its
   finish while the Dispatch is `starting`; it is refused and dropped (`supervisor.go:911-922`). The fault is outside
   #1464's list.

The code before #1444's fix (`NodeCode="old"`): one restart between the shim's PID file and the CLI's first line is
enough. The old `Adopt` set `started: true`, the start was never reported, and the finish was refused at `starting`.
That matches #1444's log (`node.memory_scope_adopted`, then question and finished refused at `starting`). The
upgrade from that code to cfc3c083 (`NodeCode="oldThenNew"`) passes.

False alarms on the way, model errors corrected before these results: a lease that ran out in the instant after an
accept (time is abstract; fixed by `LeaseRunsOut`); `TrueReason` on a retry decided before the worker finished.

## Steps that fired

Every action fired in at least one run. In the passing runs (`pass-5faults`, `pass-guards`), the stop's steps
(`CPPushStop`, `NStopMsg`, `WStops`, `ReapStop`, `OwnerCancel`, `LoopStop`), the old code's (`NStartRef`,
`NStartReport`), the write fault (`NStartFails`) and `NEndedStarts` never fire: those runs turn them off, or, for
`NEndedStarts`, no path of the new code without the write fault or an older node's row reaches it. `LeaseRunsOut`
fires in 10 of 18 runs, never in a pass.

## Keeping it in step

Sync commit: **cfc3c083**. Covered: `internal/controlplane/orchestration/{dispatch.go,connect.go,transitions.go,loopguard.go}`,
`cancelTask` in `service.go`, `queries/dispatches.sql`, `queries/connect.sql`, `internal/controlplane/nodeapi/{reports.go,nodeapi.go}`
(report handling and stops), `internal/node/daemon/{daemon.go,handle.go}`, `internal/node/runner/supervisor.go`
(`Adopt`, `Stop`, `Release`, `tail`, `ended`), `internal/node/statedb/statedb.go`. A change to one of them needs
the model read again against it, `runs.sh` run, and the sync commit moved only after that.
