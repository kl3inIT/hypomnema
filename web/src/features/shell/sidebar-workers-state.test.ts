import { describe, expect, test } from "vitest"

import { boardCards } from "@/features/work/work-state"
import { board, question, run, task } from "@/features/work/fixtures"

import { workerCounts, workerPage, workersByBot, workerState } from "./sidebar-workers-state"

const at = (minute: number) => `2026-12-12T10:${String(minute).padStart(2, "0")}:00Z`

describe("a Bot's workers in the sidebar", () => {
  const mine = run("run_a", { bot: "coder", chat_id: "cht_a" })
  const other = run("run_b", { bot: "writer", chat_id: "cht_b" })
  const closed = run("run_c", { bot: "coder", chat_id: "cht_a", status: "finished" })
  const asks = task("t_ask", mine.id, { status: "running", updated_at: at(1) })
  const tasks = [
    task("t_done", closed.id, { status: "succeeded", updated_at: at(9) }),
    task("t_queued", mine.id, { status: "ready", updated_at: at(8) }),
    task("t_run", mine.id, { status: "running", updated_at: at(2) }),
    task("t_failed", mine.id, { status: "failed", updated_at: at(3) }),
    asks,
    task("t_other", other.id, { status: "running" }),
    task("t_nobot", "run_d"),
  ]
  const cards = boardCards(board(tasks, [mine, other, closed, run("run_d")]), [
    question("q_1", asks),
  ])

  // Scenario (issue #2674): the owner unfolds a Bot in the sidebar. Its workers list as the Work board orders its
  // columns: the one asking him first, then the failed one, then the running one before the queued one, then what
  // is done; another Bot's workers and a Run with no Bot are not listed under it.
  test("lists what waits on the owner first and what is done last", () => {
    const byBot = workersByBot(cards)
    expect(byBot.get("coder")?.map((c) => c.task.id)).toEqual([
      "t_ask",
      "t_failed",
      "t_run",
      "t_queued",
      "t_done",
    ])
    expect(byBot.get("writer")?.map((c) => c.task.id)).toEqual(["t_other"])
    expect([...byBot.keys()]).toEqual(["coder", "writer"])
  })

  // Scenario (issue #2674): the Bot's row, folded, counts what waits on the owner, what failed and what runs; a
  // queued or finished worker is not counted.
  test("counts what needs the owner, what failed and what runs", () => {
    expect(workerCounts(workersByBot(cards).get("coder") ?? [])).toEqual({
      needsYou: 1,
      failed: 1,
      running: 1,
    })
  })

  // Scenario (issue #2674): a busy Bot has many workers. The list shows five active ones and the two newest finished
  // ones, then eight more a press of "Show more", as Orca's Bot sidebar caps a chat's workers.
  test("shows five active and two finished workers, then eight more a step", () => {
    const busy = run("run_busy", { bot: "coder", chat_id: "cht_a" })
    const many = [
      ...Array.from({ length: 12 }, (_, i) =>
        task(`r${i}`, busy.id, { status: "running", updated_at: at(30 - i) }),
      ),
      ...Array.from({ length: 4 }, (_, i) =>
        task(`d${i}`, busy.id, { status: "succeeded", updated_at: at(10 - i) }),
      ),
    ]
    const workers = workersByBot(boardCards(board(many, [busy]))).get("coder") ?? []

    const first = workerPage(workers, 0)
    expect(first.shown.map((c) => c.task.id)).toEqual(["r0", "r1", "r2", "r3", "r4", "d0", "d1"])
    expect(first.more).toBe(9)

    const second = workerPage(workers, 1)
    expect(second.shown).toHaveLength(15)
    expect(second.more).toBe(1)
    expect(second.shown.map((c) => c.task.id)).toEqual(expect.arrayContaining(["d0", "d1"]))

    expect(workerPage(workers, 2)).toMatchObject({ more: 0 })
    expect(workerPage(workers, 2).shown).toHaveLength(16)
  })

  // Scenario (issue #2674, review of #2677): fifteen workers run and two are done. "Show more" adds eight rows and
  // the two finished ones stay: no row shown goes away.
  test("Show more keeps every row it showed", () => {
    const busy = run("run_busy", { bot: "coder", chat_id: "cht_a" })
    const many = [
      ...Array.from({ length: 15 }, (_, i) =>
        task(`r${i}`, busy.id, { status: "running", updated_at: at(40 - i) }),
      ),
      ...Array.from({ length: 2 }, (_, i) =>
        task(`d${i}`, busy.id, { status: "succeeded", updated_at: at(10 - i) }),
      ),
    ]
    const workers = workersByBot(boardCards(board(many, [busy]))).get("coder") ?? []

    const first = workerPage(workers, 0).shown.map((c) => c.task.id)
    const second = workerPage(workers, 1)
    expect(second.shown.map((c) => c.task.id)).toEqual([
      ...Array.from({ length: 13 }, (_, i) => `r${i}`),
      "d0",
      "d1",
    ])
    expect(second.shown.map((c) => c.task.id)).toEqual(expect.arrayContaining(first))
    expect(second.more).toBe(2)
  })

  // Scenario (issue #2674, review of #2677): a worker waits on the owner in ways other than a question. A review
  // held for him says "Waiting for you", as the Task panel does; a Task waiting on a usage limit, which the fold
  // counts as needing him, says so instead of "Queued".
  test("a worker the board puts before the owner says it waits for him", () => {
    const held = run("run_held", {
      bot: "coder",
      chat_id: "cht_a",
      review_stall: {
        task_id: "t_review",
        pull_request: "https://github.com/acme/app/pull/7",
        verdict: "correct",
        merge_state: "CLEAN",
        mergeable: "MERGEABLE",
        checks: "PASSING",
        waiting_for_owner: true,
      },
    })
    const review = task("t_review", held.id, { status: "succeeded" })
    const limited = task("t_limit", held.id, { status: "ready", waiting_reason: "usage_limit" })
    const workers = workersByBot(boardCards(board([review, limited], [held]))).get("coder") ?? []
    const states = new Map(workers.map((c) => [c.task.id, workerState(c)]))

    expect(states.get("t_review")).toMatchObject({ word: "Waiting for you", tone: "needs-you" })
    expect(states.get("t_limit")).toMatchObject({
      word: "Needs you",
      tone: "needs-you",
      icon: "queued",
    })
    expect(workerCounts(workers).needsYou).toBe(2)
  })

  // Scenario (issue #2674, review of #2677): the owner stops a worker that asked him. Until the stop is done its
  // question stays open, and the row says Stopping, not that it needs him.
  test("a worker being stopped says Stopping while its question is open", () => {
    const asking = run("run_ask", { bot: "coder", chat_id: "cht_a" })
    const stopped = task("t_stop", asking.id, { status: "running", cancel_requested_at: at(5) })
    const [card] =
      workersByBot(boardCards(board([stopped], [asking]), [question("q_stop", stopped)])).get(
        "coder",
      ) ?? []

    expect(card?.column).toBe("you")
    expect(workerState(card!)).toMatchObject({ word: "Stopping", icon: "stopping" })
    expect(workerCounts([card!]).needsYou).toBe(0)
  })
})
