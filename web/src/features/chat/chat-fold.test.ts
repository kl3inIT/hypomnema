import { describe, expect, test } from "vitest"

import type { ChatMessage, ChatWake } from "@/api/generated/types.gen"
import { browserOpen } from "@/features/browser/browser-state"

import {
  chatItems,
  chatReducer,
  emptyChat,
  keepKeys,
  noKeys,
  unread,
  type ChatItem,
  type ChatView,
} from "./chat-state"

let seq = 0
// Each row is written a second after the one before.
const at = (n: number) => new Date(Date.UTC(2026, 10, 9, 10, 0, n)).toISOString()
const row = (m: Partial<ChatMessage> & Pick<ChatMessage, "role">): ChatMessage => {
  seq += 1

  return { seq, chat_id: "cht_1", text: "", created_at: at(seq), ...m }
}
// A wake-up that pi got after `later` more rows were written: 0 is at once.
const wake = (w: Partial<ChatWake> = {}, later = 0) => {
  const m = row({
    role: "system",
    kind: "wake",
    text: "Task tsk_1 of run run_1 is succeeded",
    wake: { event: "task.status", task_id: "tsk_1", status: "succeeded", ...w },
  })
  m.delivered_at = at(m.seq + later)

  return m
}
const pending = () => ({ ...wake(), delivered_at: undefined })
const quiet = () => row({ role: "coordinator", parts: [{ type: "text" }] })
const spoke = (text = "The deploy is done.") =>
  row({ role: "coordinator", text, parts: [{ type: "text", text }] })
const tool = (id?: string) =>
  row({
    role: "tool",
    text: "ran",
    parts: [{ type: "tool_result", id: id ?? `call-${seq}`, name: "bash" }],
  })

const history = (messages: ChatMessage[], earlier = false): ChatView =>
  chatReducer(emptyChat, { type: "history", messages, earlier })

// The drawn items as a short outline: a fold names what it holds.
const outline = (items: ChatItem[]): unknown[] =>
  items.map((i) => (i.kind === "quiet" ? { [i.updates]: i.items.map((c) => c.kind) } : i.kind))
const drawn = (view: ChatView) => outline(chatItems(view))

describe("wake-ups and quiet turns", () => {
  test("two quiet wake-ups fold into one item, in their order", () => {
    const view = history([wake(), tool(), quiet(), wake(), tool(), quiet()])

    expect(drawn(view)).toEqual([{ 2: ["wake", "activity", "wake", "activity"] }])
  })

  test("a wake-up answered with words does not fold", () => {
    expect(drawn(history([wake(), tool(), spoke()]))).toEqual(["wake", "activity", "reply"])
  })

  test("a stretch folds up to its last quiet reply", () => {
    const view = history([wake(), tool(), quiet(), wake(), tool(), spoke()])

    expect(drawn(view)).toEqual([{ 1: ["wake", "activity"] }, "wake", "activity", "reply"])
  })

  test("a wake-up that came during a quiet turn and was answered later stays in sight", () => {
    // Written before the quiet reply, given to pi after it.
    const view = history([wake(), wake({}, 2), quiet(), spoke()])

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "wake", "reply"])
  })

  // A Task ends while the Bot works on the turn before (review of #2952): nothing is drawn above an older row.
  test("a wake-up kept between a quiet turn's work stands where it was kept", () => {
    const rows = [wake(), tool(), wake({}, 3), tool(), quiet()]

    expect(drawn(history(rows))).toEqual([{ 1: ["wake", "activity"] }, "wake", "activity"])
    expect(drawn(history([...rows, quiet()]))).toEqual([
      { 2: ["wake", "activity", "wake", "activity"] },
    ])
  })

  test("a wake-up that came during a quiet turn and waits for its own stays in sight", () => {
    expect(drawn(history([wake(), pending(), quiet()]))).toEqual([{ 1: ["wake"] }, "wake"])
  })

  test.each([
    { event: "task.status", status: "failed" },
    { event: "task.status", status: "blocked" },
    { event: "question.opened" },
    { event: "escalation" },
  ] as const)("a $event $status card stays in sight", (event) => {
    const view = history([wake(), wake(event), tool(), quiet()])

    // The work was kept after the card, so it is not in the line above it.
    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "wake", "activity"])
  })

  test("a turn's work after its failed Task's card folds below the card", () => {
    const view = history([wake({ status: "failed" }), tool(), quiet()])

    expect(drawn(view)).toEqual(["wake", { 0: ["activity"] }])
  })

  test.each<[string, () => ChatMessage, string]>([
    ["the owner's message", () => row({ role: "owner", text: "how is it going?" }), "owner"],
    ["a reply with words", () => spoke(), "reply"],
    [
      "an approval",
      () =>
        row({
          role: "system",
          kind: "approval",
          approval: { title: "Deploy", action_name: "deploy", status: "approved" },
        }),
      "approval",
    ],
    [
      "an artifact",
      () =>
        row({
          role: "system",
          kind: "artifact",
          artifact: { id: "art_1", title: "Report" } as ChatMessage["artifact"],
        }),
      "artifact",
    ],
    [
      "another Bot's question",
      () => row({ role: "system", kind: "wake", bot_ask: { id: "ask_1" } as never }),
      "bot-ask",
    ],
    [
      "a Routine's card",
      () =>
        row({
          role: "coordinator",
          text: "Nightly check passed.",
          parts: [{ type: "routine_run", id: "rrn_1", routine_id: "rtn_1" }],
        }),
      "routine-run",
    ],
    [
      "a failed notice",
      () => row({ role: "system", kind: "failed", text: "Model call failed: 529" }),
      "notice",
    ],
    ["a stopped notice", () => row({ role: "system", kind: "stopped" }), "stopped"],
  ])("%s breaks the stretch", (_, between, kind) => {
    const view = history([wake(), quiet(), between(), wake(), quiet()])

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, kind, { 1: ["wake"] }])
  })

  test("a set-up card breaks the stretch", () => {
    const view = history([wake(), quiet(), wake(), quiet()])
    const between = [{ id: "rtn_1", at: view.messages[1]!.created_at }]

    expect(outline(chatItems(view, {}, between))).toEqual([
      { 1: ["wake"] },
      "routine-setup",
      { 1: ["wake"] },
    ])
  })

  test("a failed Task's card alone says nothing more", () => {
    const view = history([wake({ status: "failed" }), quiet()])

    expect(drawn(view)).toEqual(["wake"])
  })

  test("work that shows a card of its own is not folded away", () => {
    const update = wake()
    const page = row({
      role: "tool",
      parts: [{ type: "tool_result", id: "p1", name: browserOpen }],
    })

    expect(drawn(history([update, page, quiet()]))).toEqual(["wake", "activity"])
  })

  test("a quiet turn after a background command folds its work", () => {
    const end = row({
      role: "system",
      kind: "wake",
      text: "Background command bg_0123456789ab exited with code 0 after 12s:\ndone",
    })

    expect(drawn(history([end, tool(), quiet()]))).toEqual([{ 0: ["activity"] }])
  })

  test("a turn that works is drawn, and folds when its quiet row arrives", () => {
    let view = history([wake(), quiet(), wake()])
    view = chatReducer(view, { type: "state", working: true })
    view = chatReducer(view, {
      type: "tool",
      activity: { phase: "start", id: "live", name: "bash" },
    })

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "wake", "activity"])

    view = chatReducer(view, { type: "message", message: tool("live") })
    view = chatReducer(view, { type: "message", message: quiet() })

    expect(drawn(view)).toEqual([{ 2: ["wake", "wake", "activity"] }])
  })

  // The stream sends a wake-up before pi has it, without delivered_at, and never again.
  test("a wake-up the stream sent folds once the page read when pi got it", () => {
    const first = pending()
    const reply = quiet()
    let view = history([])
    view = chatReducer(view, { type: "message", message: first })
    view = chatReducer(view, { type: "message", message: reply })

    expect(unread(view)).toBe(reply.seq)
    expect(drawn(view)).toEqual(["wake"])

    view = chatReducer(view, {
      type: "delivered",
      upto: reply.seq,
      messages: [{ ...first, delivered_at: first.created_at }, reply],
    })

    expect(unread(view)).toBeUndefined()
    expect(drawn(view)).toEqual([{ 1: ["wake"] }])
  })

  // The keys of the lines as one page draws them, each time after what it drew before.
  const page = () => {
    let was = noKeys

    return (view: ChatView) => {
      const { items, keys } = keepKeys(chatItems(view), was)
      was = keys

      return items.flatMap((i) => (i.kind === "quiet" ? [i.key] : []))
    }
  }

  test("a stretch cut by the page of history joins once the older page is read", () => {
    const oldest = [wake(), tool()]
    // The older page ends with the tool call of the newer page's first turn, so the two work groups join too.
    const older = [quiet(), wake(), tool()]
    const newer = [tool(), quiet(), wake(), quiet()]
    const keys = page()
    let view = history(newer, true)
    const [key] = keys(view)

    expect(drawn(view)).toEqual([{ 1: ["activity", "wake"] }])

    view = chatReducer(view, { type: "history", messages: older, earlier: true })

    expect(drawn(view)).toEqual([{ 2: ["wake", "activity", "wake"] }])
    expect(keys(view)).toEqual([key])

    view = chatReducer(view, { type: "history", messages: oldest, earlier: false })
    view = chatReducer(view, { type: "message", message: wake() })
    view = chatReducer(view, { type: "message", message: quiet() })

    expect(drawn(view)).toEqual([{ 4: ["wake", "activity", "wake", "activity", "wake", "wake"] }])
    expect(keys(view)).toEqual([key])
  })

  test("a stretch keeps its key when a page older than the one that showed it joins", () => {
    const oldest = [wake(), quiet()]
    const older = [wake(), quiet(), row({ role: "owner", text: "thanks" })]
    const keys = page()
    let view = history([row({ role: "owner", text: "bye" })], true)
    view = chatReducer(view, { type: "history", messages: older, earlier: true })
    const [key] = keys(view)

    view = chatReducer(view, { type: "history", messages: oldest, earlier: false })

    expect(drawn(view)).toEqual([{ 2: ["wake", "wake"] }, "owner", "owner"])
    expect(keys(view)).toEqual([key])
  })

  test.each([{ event: "escalation" }, { event: "task.status", status: "failed" }] as const)(
    "a stretch keeps its key when an older $event card splits off what was before it",
    (event) => {
      const older = [wake(event)]
      const keys = page()
      let view = history([quiet(), wake(), quiet()], true)
      const [key] = keys(view)

      view = chatReducer(view, { type: "history", messages: older, earlier: false })

      expect(drawn(view)).toEqual(["wake", { 1: ["wake"] }])
      expect(keys(view)).toEqual([key])
    },
  )

  test("a line a live turn filled keeps its key when an older card splits off what was before it", () => {
    const older = [wake({ event: "escalation" })]
    const keys = page()
    let view = history([quiet()], true)
    view = chatReducer(view, { type: "message", message: wake() })
    view = chatReducer(view, { type: "message", message: quiet() })
    const [key] = keys(view)

    view = chatReducer(view, { type: "history", messages: older, earlier: false })

    expect(drawn(view)).toEqual(["wake", { 1: ["wake"] }])
    expect(keys(view)).toEqual([key])
  })

  test("a line first drawn when its wake-up was read keeps its key when a live turn joins it", () => {
    const older = [wake()]
    const keys = page()
    let view = history([quiet()], true)
    view = chatReducer(view, { type: "history", messages: older, earlier: false })
    const [key] = keys(view)

    view = chatReducer(view, { type: "message", message: wake() })
    view = chatReducer(view, { type: "message", message: quiet() })

    expect(drawn(view)).toEqual([{ 2: ["wake", "wake"] }])
    expect(keys(view)).toEqual([key])
  })

  test("a quiet reply whose wake-up is on an unread page draws nothing yet", () => {
    const older = [wake()]
    let view = history([quiet(), row({ role: "owner", text: "thanks" })], true)

    expect(drawn(view)).toEqual(["owner"])

    view = chatReducer(view, { type: "history", messages: older, earlier: false })

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "owner"])
  })

  test("a quiet turn with nothing to count or show is an empty fold", () => {
    const view = history([row({ role: "owner", text: "thanks" }), quiet()])

    expect(drawn(view)).toEqual(["owner", { 0: [] }])
  })

  // Kept while the Bot answers the owner, the second wake-up is given to it after that answer (review of #2952).
  test("a wake-up whose turn ended past the owner's message is a card where it stands", () => {
    const first = wake()
    const second = wake({}, 4)
    const view = history([
      first,
      second,
      quiet(),
      row({ role: "owner", text: "how is it going?" }),
      spoke(),
      quiet(),
    ])

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "wake", "owner", "reply", { 0: [] }])
  })

  test("a wake-up whose turn ended in the next stretch is not counted in this one", () => {
    const escalated = [wake(), wake({}, 5), quiet(), wake({ event: "escalation" }), quiet()]
    const view = history([...escalated, tool(), quiet()])

    expect(drawn(view)).toEqual([{ 1: ["wake"] }, "wake", "wake", { 0: ["activity"] }])
  })

  test("a quiet reply that was drawn stays when an older page brings a wake-up that waits", () => {
    const older = [pending()]
    const newest = [row({ role: "owner", text: "thanks" })]
    let view = history(newest, true)
    view = chatReducer(view, { type: "message", message: tool() })
    view = chatReducer(view, { type: "message", message: quiet() })
    const before = drawn(view)

    view = chatReducer(view, { type: "history", messages: older, earlier: false })

    expect(drawn(view)).toEqual(["wake", ...before])
  })
})
