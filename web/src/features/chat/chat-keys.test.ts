import { describe, expect, test } from "vitest"

import type { ChatMessage, ChatWake } from "@/api/generated/types.gen"

import {
  chatItems,
  chatReducer,
  emptyChat,
  keepKeys,
  membersOf,
  noKeys,
  unread,
  type ChatAction,
  type ChatItem,
  type Keys,
  type Setup,
  type Step,
} from "./chat-state"
import { chooseFor, choiceOf } from "./group-choice"

// The rule of a quiet line's and a work group's identity (issue #2675): what was drawn keeps its key and stays open
// through every order in which older pages, live turns, wake-ups read again and cards change it. Every order of three
// steps is tried over a few small chats and first pages; a failure names the chat, the page and the steps.

const at = (n: number) => new Date(Date.UTC(2026, 10, 9, 10, 0, n)).toISOString()

type Row = Omit<ChatMessage, "seq" | "chat_id" | "created_at" | "text">
const wake = (later = 0, w: Partial<ChatWake> = {}): Row => ({
  role: "system",
  kind: "wake",
  wake: { event: "task.status", task_id: "tsk_1", status: "succeeded", ...w },
  // How many rows later pi got it, made a time once the row has its place.
  delivered_at: String(later),
})
const failed: Row = wake(0, { status: "failed" })
const quiet: Row = { role: "coordinator", parts: [{ type: "text" }] }
const thoughtQuiet: Row = {
  role: "coordinator",
  parts: [{ type: "thinking", text: "Nothing here." }, { type: "text" }],
}
const spoke: Row = { role: "coordinator", parts: [{ type: "text", text: "Done." }] }
const owner: Row = { role: "owner" }
const tool: Row = { role: "tool", parts: [{ type: "tool_result", name: "bash" }] }

const stored = (seq: number, r: Row): ChatMessage => ({
  ...r,
  seq,
  chat_id: "cht_1",
  text: "",
  created_at: at(seq),
  ...(r.delivered_at && { delivered_at: at(seq + Number(r.delivered_at)) }),
  ...(r.role === "tool" && { parts: [{ ...r.parts![0]!, id: `call-${seq}` }] }),
})

const chats: Record<string, Row[]> = {
  "quiet turns": [owner, wake(), tool, quiet, wake(), tool, quiet, wake(), thoughtQuiet],
  "cards among quiet turns": [
    wake(),
    tool,
    quiet,
    failed,
    tool,
    quiet,
    wake(),
    thoughtQuiet,
    quiet,
  ],
  "wake-ups that wait": [wake(), wake(4), quiet, owner, tool, spoke, tool, quiet, wake(2), quiet],
  "a turn of tools": [owner, tool, tool, tool, spoke, tool, tool, tool, tool],
}

type State = {
  // What the server has, and how many of its rows are before the page's.
  server: ChatMessage[]
  unreadRows: number
  view: typeof emptyChat
  setups: Setup[]
  keys: Keys
  items: ChatItem[]
  choices: Record<string, boolean>
  opened: ReadonlySet<string>
}
type Folded = Extract<ChatItem, { kind: "quiet" | "activity" }>

const isFolded = (i: ChatItem): i is Folded => i.kind === "quiet" || i.kind === "activity"
const flat = (items: ChatItem[]) =>
  items.flatMap((i) => (i.kind === "quiet" ? [i, ...i.items] : [i]))

// The rows and calls an item draws, read from what it holds.
const parts = (item: ChatItem): string[] => {
  if (item.kind === "quiet") return [...item.replies.map(String), ...item.items.flatMap(parts)]
  if (item.kind === "activity") {
    return item.steps.flatMap((s) => {
      if (s.kind === "tool" && s.call) return [s.call]

      return s.key.startsWith("live-") ? [] : [s.key]
    })
  }

  return [item.key]
}

// The seq of the row that ended the turn pi got a wake-up in.
const endOfTurn = (server: ChatMessage[], m: ChatMessage) =>
  server.find((e) => e.role === "coordinator" && e.seq > m.seq && e.created_at >= m.delivered_at!)
    ?.seq

function check(was: State, now: State) {
  for (const kind of ["quiet", "activity"] as const) {
    const of = (items: ChatItem[]) => flat(items).filter((i) => i.kind === kind)
    const oldKeys = new Set(of(was.items).map((i) => i.key))
    for (const old of of(was.items)) {
      const held = new Set(parts(old))
      const heirs = of(now.items).filter((i) => parts(i).some((p) => held.has(p)))
      // Joined to another, it may leave its key for that one's.
      const kept = heirs.some((h) => h.key === old.key) || heirs.every((h) => oldKeys.has(h.key))
      expect(kept, `${old.key} [${[...held]}] became ${heirs.map((h) => h.key)}`).toBe(true)
    }
  }

  const all = flat(now.items)
  expect(new Set(all.map((i) => i.key)).size, "keys are unique").toBe(all.length)

  const outside = now.items.flatMap((i) => (i.kind === "quiet" ? [] : parts(i)))
  const drawn = [...outside, ...now.items.flatMap((i) => (i.kind === "quiet" ? parts(i) : []))]
  const shown = new Set(drawn)
  const missing: string[] = []
  expect(shown.size, "no row is drawn twice").toBe(drawn.length)
  for (const m of now.view.messages) {
    const names =
      m.role === "tool"
        ? [m.parts![0]!.id!]
        : m.role === "coordinator"
          ? m.parts!.flatMap((p, i) => (p.text ? [`${m.seq}-${i}`] : []))
          : [String(m.seq)]
    missing.push(...names.filter((name) => !shown.has(name)))
  }

  expect(missing, "every row is drawn").toEqual([])

  for (const i of all.filter(isFolded)) {
    if (parts(i).some((p) => now.opened.has(`${i.kind} ${p}`))) {
      expect(choiceOf(now.choices, membersOf(i)), `${i.key} [${parts(i)}] is open`).toBe(true)
    }
  }

  // With every line opened. Rows the server has not kept, and set-up cards, have no seq.
  const seqs = now.items
    .flatMap((i) => (i.kind === "quiet" ? i.items : [i]))
    .flatMap<ChatItem | Step>((i) => (i.kind === "activity" ? i.steps : [i]))
    .map((i) => Number.parseInt(i.key, 10))
    .filter(Number.isFinite)
  expect(seqs, "drawn in the order the rows were kept").toEqual(seqs.toSorted((a, b) => a - b))

  const bySeq = new Map(now.server.map((m) => [String(m.seq), m]))
  for (const line of now.items) {
    if (line.kind !== "quiet") continue
    for (const i of line.items) {
      expect(["wake", "activity"]).toContain(i.kind)
      if (i.kind !== "wake") continue
      expect(i.wake.status).toBe("succeeded")
      expect(line.replies, "a wake-up's own turn is in its line").toContain(
        endOfTurn(now.server, bySeq.get(i.key)!),
      )
    }
    const rows = parts(line).map((p) => Number.parseInt(p.replace("call-", ""), 10))
    const inside = now.server.filter((m) => m.seq > Math.min(...rows) && m.seq < Math.max(...rows))
    expect(
      inside.filter((m) => m.role === "owner" || m.parts?.some((p) => p.type === "text" && p.text)),
    ).toEqual([])
  }
}

const draw = (s: State): State => {
  const { items, keys } = keepKeys(chatItems(s.view, {}, s.setups), s.keys)
  // Drawn again under the keys it left, as Conversation does, nothing moves.
  const again = keepKeys(items, keys)
  expect(again.keys).toBe(keys)
  expect(flat(again.items).map((i) => i.key)).toEqual(flat(items).map((i) => i.key))

  return { ...s, items, keys }
}

const act = (s: State, action: ChatAction) => {
  const now = draw({ ...s, view: chatReducer(s.view, action) })
  check(s, now)

  return now
}

// A turn as the stream sends it: a wake-up comes without the time pi got it, and a tool runs before it is kept.
const live = (s: State, rows: Row[]) => {
  let now = act(s, { type: "state", working: true })
  for (const r of rows) {
    const m = stored(now.server.length + 1, r)
    now = { ...now, server: [...now.server, m] }
    if (m.role === "tool") {
      const id = m.parts![0]!.id!
      now = act(now, { type: "tool", activity: { phase: "start", id, name: "bash" } })
    }
    now = act(now, { type: "message", message: { ...m, delivered_at: undefined } })
  }

  return act(now, { type: "state", working: false })
}

const open = (s: State): State => {
  const closed = flat(s.items)
    .filter(isFolded)
    .find((i) => !choiceOf(s.choices, membersOf(i)) && parts(i).length > 0)
  if (!closed) return s

  return {
    ...s,
    choices: chooseFor(s.choices, membersOf(closed), true),
    opened: new Set([...s.opened, ...parts(closed).map((p) => `${closed.kind} ${p}`)]),
  }
}

const older = (size: number) => (s: State) => {
  if (s.unreadRows === 0) return s
  const from = Math.max(0, s.unreadRows - size)

  return act(
    { ...s, unreadRows: from },
    { type: "history", messages: s.server.slice(from, s.unreadRows), earlier: from > 0 },
  )
}

const steps: Record<string, (s: State) => State> = {
  "older page of 1": older(1),
  "older page of 2": older(2),
  "older page of 3": older(3),
  "live quiet turn": (s) => live(s, [wake(), tool, quiet]),
  "live quiet turn of its own": (s) => live(s, [tool, thoughtQuiet]),
  "live turn with words": (s) => live(s, [tool, wake(1), spoke]),
  "failed Task's card": (s) => live(s, [failed, quiet]),
  "wake-ups read again": (s) => {
    const upto = unread(s.view)

    return upto === undefined
      ? s
      : act(s, { type: "delivered", messages: s.server.filter((m) => m.seq <= upto), upto })
  },
  "set-up card": (s) => {
    const { messages } = s.view
    const created = messages[Math.floor(messages.length / 2)]!.created_at
    const now = draw({ ...s, setups: [...s.setups, { id: `rtn_${s.setups.length}`, at: created }] })
    check(s, now)

    return now
  },
  "open the first closed": open,
}

describe.each(Object.entries(chats))("%s", (_, rows) => {
  test.each([1, 2, 3, 5])("keep their keys, opened on the newest %i rows", (size) => {
    const server = rows.map((r, i) => stored(i + 1, r))
    const unreadRows = server.length - size
    const first = draw({
      server,
      unreadRows,
      view: chatReducer(emptyChat, {
        type: "history",
        messages: server.slice(unreadRows),
        earlier: true,
      }),
      setups: [],
      keys: noKeys,
      items: [],
      choices: {},
      opened: new Set(),
    })

    let walked = 0
    const walk = (s: State, path: string[]) => {
      if (path.length === 3) return
      for (const [name, step] of Object.entries(steps)) {
        const taken = [...path, name]
        let now: State
        try {
          now = step(s)
        } catch (err) {
          throw new Error(`after: ${taken.join(", ")}\n${(err as Error).message}`, { cause: err })
        }
        walked++
        walk(now, taken)
      }
    }
    walk(open(first), [])
    const n = Object.keys(steps).length
    expect(walked, "every order was tried").toBe(n + n ** 2 + n ** 3)
  })
})

// Frames that come together are drawn once: a thought is kept, the reply's words end its group, and the next message's
// thought, which has the live key of the one before, is drawn in a new group.
test("a new live thought does not take the key of the group before it", () => {
  const run = (view: typeof emptyChat, actions: ChatAction[]) => actions.reduce(chatReducer, view)
  const thought = (delta: string): ChatAction => ({
    type: "delta",
    delta: { kind: "thinking", index: 0, delta },
  })
  const message = (seq: number, r: Row): ChatAction => ({
    type: "message",
    message: stored(seq, r),
  })
  const before = run(emptyChat, [message(1, tool), thought("Is it done?")])
  const first = keepKeys(chatItems(before), noKeys)

  const said: Row = {
    role: "coordinator",
    parts: [
      { type: "thinking", text: "Is it done?" },
      { type: "text", text: "Done." },
    ],
  }
  const after = run(before, [message(2, said), thought("What next?")])
  const { items } = keepKeys(chatItems(after), first.keys)

  expect(items.map((i) => i.kind)).toEqual(["activity", "reply", "activity"])
  expect(items[0]!.key).toBe(first.items[0]!.key)
  expect(items[2]!.key).not.toBe(first.items[0]!.key)
})
