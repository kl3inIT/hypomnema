import { describe, expect, test } from "vitest"

import type { ChatMessage, Question, RunDetail, TaskDetail } from "@/api/generated/types.gen"

import {
  askingTasks,
  attentionFirst,
  canStop,
  docked,
  dockSummary,
  liveLine,
  newestActivity,
  progress,
  runState,
  startOpen,
  taskState,
  wakeCount,
} from "./dock-state"

const task = (id: string, status: TaskDetail["status"], more: Partial<TaskDetail> = {}) =>
  ({
    id,
    run_id: "run_1",
    position: 1,
    profile: "implementer",
    spec: id,
    status,
    failure_count: 0,
    created_at: "2026-11-13T10:00:00Z",
    updated_at: "2026-11-13T10:00:00Z",
    ...more,
  }) as TaskDetail

const run = (id: string, tasks: TaskDetail[], more: Partial<RunDetail> = {}) =>
  ({
    id,
    objective: id,
    status: "open",
    created_by: "pi",
    chat_id: "cht_1",
    created_at: "2026-11-13T10:00:00Z",
    updated_at: "2026-11-13T10:00:00Z",
    tasks,
    ...more,
  }) as RunDetail

describe("a docked Run", () => {
  // Scenario: the owner glances at the strip. It says how far the Run is in words, and what most needs him wins
  // over work going on: a question first; a failure shows beside work still going on or queued (issue #2782) and
  // alone once nothing works or waits; with every Task ended it can be finished.
  test("says where it stands, what needs the owner first", () => {
    const working = run("r", [task("a", "succeeded"), task("b", "running"), task("c", "pending")])
    expect(progress(working)).toBe("1 of 3 Tasks done")
    expect(runState(working, new Set()).word).toBe("Working")
    expect(runState(working, new Set(["c"])).word).toBe("Needs you")

    const failedWhileWorking = run("r", [
      task("a", "failed"),
      task("b", "running"),
      task("c", "ready"),
    ])
    expect(runState(failedWhileWorking, new Set())).toMatchObject({
      word: "Working · 1 failed",
      tone: "running",
    })
    expect(runState(failedWhileWorking, new Set(["c"])).word).toBe("Needs you")

    const failedWhileQueued = run("r", [
      task("a", "failed"),
      task("b", "failed"),
      task("c", "pending"),
    ])
    expect(runState(failedWhileQueued, new Set()).word).toBe("Queued · 2 failed")

    const failed = run("r", [
      task("a", "failed"),
      task("b", "blocked", { blocked_reason: "dependency_failed" }),
      task("c", "succeeded"),
    ])
    expect(runState(failed, new Set())).toMatchObject({ word: "Failed", tone: "failed" })

    const ended = run("r", [task("a", "succeeded"), task("b", "canceled")])
    expect(runState(ended, new Set())).toMatchObject({ word: "Ready to finish", tone: "done" })
    expect(progress(run("r", [task("a", "succeeded")]))).toBe("1 of 1 Task done")
    expect(runState(run("r", []), new Set()).word).toBe("No Tasks yet")
    expect(runState(run("r", [], { status: "finished" }), new Set()).word).toBe("Finished")
  })

  // Scenario (issue #2576): a Dispatch whose shim died while processes of its scope remain and whose stop is not
  // proven is its own state, with the live count, never Working.
  test("says a lost worker's stop is not proven with the live process count", () => {
    const lost = task("a", "running", {
      latest_dispatch: {
        id: "dsp_1",
        task_id: "a",
        node_id: "nod_1",
        status: "running",
        epoch: 1,
        worker_lost: true,
        worker_lost_processes: 9324,
        created_at: "2026-11-13T10:00:00Z",
        updated_at: "2026-11-13T10:00:00Z",
      },
    })
    expect(taskState(lost)).toMatchObject({ word: "Worker lost", tone: "needs-you", icon: "lost" })
    expect(liveLine(lost)).toBe("Stop not proven · 9324 processes alive")
    expect(runState(run("r", [lost]), new Set()).word).toBe("Needs you")
  })

  // Scenario (issue #2576): the lost worker's stop is proven and its Dispatch ends; a row read before the control
  // plane cleared the state must not keep saying the worker is lost.
  test("says an ended Task's status, not a lost worker", () => {
    const ended = task("a", "canceled", {
      latest_dispatch: {
        id: "dsp_1",
        task_id: "a",
        node_id: "nod_1",
        status: "canceled",
        epoch: 1,
        worker_lost: true,
        worker_lost_processes: 9324,
        created_at: "2026-11-13T10:00:00Z",
        updated_at: "2026-11-13T10:00:00Z",
      },
    })
    expect(taskState(ended).word).toBe("Canceled")
    expect(liveLine(ended)).toBeUndefined()
    expect(runState(run("r", [ended]), new Set()).word).not.toBe("Needs you")
  })

  // Scenario (issue #2929): a cancel ended by itself on a silent node. The dock's and the sidebar's rows say under
  // the title that the stop was not confirmed; a cancel whose stop was confirmed says only Canceled.
  test("says that a canceled Task's stop was not confirmed", () => {
    const canceled = (summary?: string) =>
      task("a", "canceled", {
        latest_dispatch: {
          id: "dsp_1",
          task_id: "a",
          node_id: "nod_1",
          status: "canceled",
          epoch: 1,
          ...(summary && { result: { summary, evidence: [] } }),
          created_at: "2026-12-23T09:00:00Z",
          updated_at: "2026-12-23T09:00:00Z",
        },
      })
    const unconfirmed = canceled("Canceled, stop not confirmed: the node stayed silent.")
    expect(taskState(unconfirmed).word).toBe("Canceled")
    expect(liveLine(unconfirmed)).toBe("Stop not confirmed")
    expect(liveLine(canceled())).toBeUndefined()
  })

  // Scenario: each Task row says its status in words; a block on a failed dependency waits on that Task, any
  // other block waits for the owner, as on the Team page.
  test("says a Task's status in the Team page's words", () => {
    expect(taskState(task("a", "ready")).word).toBe("Queued")
    expect(taskState(task("a", "running"), true).word).toBe("Waiting for you")
    expect(taskState(task("a", "blocked", { blocked_reason: "gate" })).tone).toBe("needs-you")
    expect(taskState(task("a", "blocked", { blocked_reason: "dependency_failed" })).tone).toBe(
      "quiet",
    )
  })
})

describe("a docked Task at work", () => {
  const working = (id: string, position: number, activity: string, progressAt: string) =>
    task(id, "running", {
      position,
      latest_dispatch: {
        id: `dsp_${id}`,
        task_id: id,
        node_id: "n1",
        status: "running",
        epoch: 1,
        created_at: "2026-11-17T10:00:00Z",
        updated_at: progressAt,
        started_at: "2026-11-17T10:00:00Z",
        progress_at: progressAt,
        activity,
      },
    })

  // Scenario: the owner follows a Run from its chat (issue #687). A running Task's row says the newest thing its
  // worker did, folded onto one line, and not how long it runs (issue #2674); the strip's head says the newest
  // activity of its running Tasks, naming the Task when more than one runs.
  test("says what its worker does, not how long it runs", () => {
    const a = working("a", 1, "Bash: go test\n  ./...", "2026-11-17T10:03:00Z")
    expect(liveLine(a)).toBe("Bash: go test ./...")
    expect(liveLine(task("w", "running"))).toBeUndefined()
    expect(liveLine(task("q", "ready"))).toBeUndefined()
    expect(newestActivity(run("r", [a, task("q", "ready")]))).toBe("Bash: go test ./...")

    const b = working("b", 2, "Edit: web/src/app.tsx", "2026-11-17T10:03:10Z")
    expect(newestActivity(run("r", [a, b]))).toBe("Task 2: Edit: web/src/app.tsx")
    expect(newestActivity(run("r", [task("q", "ready")]))).toBeUndefined()
  })

  // Scenario: the owner stops a Task from its row. Stop is offered on a running or queued Task only; once asked,
  // the row's word says "Stopping", with no time under it (issue #2674), until the Task ends, and offers Stop no more.
  test("offers Stop, then says it is stopping until it ends", () => {
    expect(canStop(task("a", "running"))).toBe(true)
    expect(canStop(task("a", "ready"))).toBe(true)
    expect(canStop(task("a", "blocked"))).toBe(false)
    expect(canStop(task("a", "succeeded"))).toBe(false)

    const asked = { cancel_requested_at: "2026-11-17T10:03:08Z" }
    const stopping = working("a", 1, "Bash: go test", "2026-11-17T10:03:00Z")
    Object.assign(stopping, asked)
    expect(canStop(stopping)).toBe(false)
    expect(taskState(stopping)).toMatchObject({ word: "Stopping", icon: "stopping" })
    expect(liveLine(stopping)).toBeUndefined()
    expect(newestActivity(run("r", [stopping]))).toBeUndefined()
    expect(taskState(task("a", "canceled", asked)).word).toBe("Canceled")
    expect(liveLine(task("a", "canceled", asked))).toBeUndefined()
  })
})

describe("which strips start open", () => {
  const small = run("r1", [task("a", "running"), task("b", "pending")])

  // Scenario: one Run with a few Tasks on a tall window opens by itself; on a short window, with several Runs, or
  // with cards that wait above the composer it starts closed, so the conversation keeps the screen.
  test("one Run opens when it fits, otherwise every strip starts closed", () => {
    expect(startOpen([small], {}, { height: 900, waiting: 0 })).toEqual({ r1: true })
    expect(startOpen([small], {}, { height: 400, waiting: 0 })).toEqual({ r1: false })
    expect(startOpen([small], {}, { height: 900, waiting: 1 })).toEqual({ r1: false })
    expect(startOpen([small, run("r2", [])], {}, { height: 1400, waiting: 0 })).toEqual({
      r1: false,
      r2: false,
    })
  })

  // Scenario: the owner closed the strip; the next read of the Runs does not open it again, and a Run that comes
  // later starts closed beside it.
  test("is decided once a Run, then left to the owner", () => {
    expect(startOpen([small], { r1: false }, { height: 900, waiting: 0 })).toEqual({})
    expect(startOpen([small, run("r2", [])], { r1: true }, { height: 900, waiting: 0 })).toEqual({
      r2: false,
    })
  })
})

describe("the Runs a chat docks", () => {
  // Scenario: a wake-up's chip asks to see a Run that has finished; it stays docked. A Run of another chat is
  // never docked, so its chip links to that Run's chat.
  test("are the chat's open Runs and the ended ones a chip asked for", () => {
    const open = run("r1", [])
    const finished = run("r2", [], { status: "finished" })
    const other = run("r3", [], { chat_id: "cht_2" })

    expect(docked([open, finished, other], "cht_1", []).runs.map((r) => r.id)).toEqual(["r1"])

    const shown = docked([open, finished, other], "cht_1", ["r2", "r3"])
    expect(shown.runs.map((r) => r.id)).toEqual(["r1", "r2"])
    expect([...shown.foreign]).toEqual(["r3"])
  })
})

describe("the row that folds the docked Runs", () => {
  const summary = (runs: RunDetail[], asking: string[] = []) =>
    dockSummary(attentionFirst(runs, new Set(asking)).map((r) => r.state))

  // Scenario: the owner glances at the closed list (issue #1408). The row counts the Runs, then those that need
  // him, an open question or a review waiting for him, and those that failed, after Orca's worker dock summary.
  test("counts the Runs that need the owner and those that failed", () => {
    const asking = run("r1", [task("a", "running")])
    const review = run("r2", [task("b", "succeeded")], {
      review_stall: {
        task_id: "b",
        pull_request: "https://github.com/owner/repo/pull/1",
        verdict: "incorrect",
        merge_state: "BLOCKED",
        mergeable: "MERGEABLE",
        checks: "PASSING",
        waiting_for_owner: true,
      },
    })
    const failed = run("r3", [task("c", "failed")])
    const working = run("r4", [task("d", "running")])

    expect(summary([asking, review, working], ["a"])).toEqual(["3 Runs", "2 need you"])
    expect(summary([failed, working])).toEqual(["2 Runs", "1 failed"])
    expect(summary([asking, failed, working], ["a"])).toEqual(["3 Runs", "1 needs you", "1 failed"])
  })

  // Scenario: nothing needs the owner. The row says how many run only when some but not all do.
  test("says how many run only when nothing needs the owner and some do not run", () => {
    const working = run("r1", [task("a", "running")])
    const queued = run("r2", [task("b", "ready")])

    expect(summary([working, queued, run("r3", [])])).toEqual(["3 Runs", "1 running"])
    expect(summary([working, run("r2", [task("b", "running")])])).toEqual(["2 Runs"])
    expect(summary([queued, run("r3", [])])).toEqual(["2 Runs"])
  })

  // Scenario: the list opens. Runs that need the owner or failed come first, after Orca's attention-first rule;
  // the others keep their order.
  test("puts the Runs that need the owner or failed first, the others in their order", () => {
    const runs = [
      run("r1", [task("a", "running")]),
      run("r2", [task("b", "failed")]),
      run("r3", [task("c", "ready")]),
      run("r4", [task("d", "running")]),
      run("r5", [task("e", "succeeded")]),
    ]

    expect(attentionFirst(runs, new Set(["d"])).map((r) => r.run.id)).toEqual([
      "r2",
      "r4",
      "r1",
      "r3",
      "r5",
    ])
    expect(attentionFirst(runs, new Set(["d"]))[0]?.state).toMatchObject({ tone: "failed" })
  })
})

describe("what the dock reads", () => {
  // Scenario: only questions to the owner that are still open mark a Task as waiting for him; only wake-up rows
  // count as news of the Runs.
  test("open questions to the owner and wake-up rows", () => {
    const q = (id: string, more: Partial<Question>) =>
      ({ id, task_id: id, status: "open", addressed_to: "owner", ...more }) as Question
    expect([
      ...askingTasks([
        q("a", {}),
        q("b", { addressed_to: "coordinator" }),
        q("c", { status: "answered" }),
      ]),
    ]).toEqual(["a"])

    const m = (seq: number, more: Partial<ChatMessage>) =>
      ({ seq, chat_id: "c", role: "system", text: "", created_at: "", ...more }) as ChatMessage
    expect(
      wakeCount([m(1, { kind: "wake" }), m(2, { kind: "failed" }), m(3, { role: "owner" })]),
    ).toBe(1)
  })
})
