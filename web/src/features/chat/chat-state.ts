import type {
  ArtifactCard,
  ChatBotAsk,
  ChatApproval,
  ChatDelta,
  ChatMessage,
  ChatPart,
  ChatToolActivity,
  ChatWake,
  McpAppCard,
  QueuedChatMessage,
  SetupChange,
} from "@/api/generated/types.gen"
import { browserOpen } from "@/features/browser/browser-state"
import { isMuseAsk } from "@/features/muse/muse-state"
import { startsATake, takeOfCall } from "@/features/takes/take-state"

import { mediaOf } from "./media"
import { isHiddenSystemNotice } from "./notice"

// What a chat shows, from its stream (GET /chats/{id}/stream): the kept messages, and what pi is doing that is not
// kept yet. As Omnara's delta previews (.tmp/omnara/frontend/packages/react/src/domains/agent-chat-messages.ts),
// the live text is shown until the kept reply that ends it arrives, and a tool shows as running until its kept
// result arrives.

type LiveBlock = { kind: "text" | "thinking"; text: string }

type RunningTool = { id: string; name: string; args?: Record<string, unknown> }

export type ChatView = {
  messages: ChatMessage[]
  // live holds the reply being written, by content block.
  live: Record<number, LiveBlock>
  running: RunningTool[]
  working: boolean
  // compacting says pi compacts the conversation as part of its turn (ChatState.compacting, issue #2779).
  compacting: boolean
  // workingSince is when the turn pi works on started, by the server's clock (ChatState.started_at), so that
  // "Working for" counts from it after a reload too (issue #2452); absent from a server that does not send it.
  workingSince?: string
  // reconnecting is true while the stream is down and being opened again (Omnigent's ConnectionIndicator).
  reconnecting: boolean
  // queue is what the owner wrote while pi worked, which waits for the turn to settle (issue #497).
  queue: QueuedChatMessage[]
  // earlier says that older history is left on the server, read when the reader scrolls up (issue #502).
  earlier: boolean
  // loaded says the chat's newest page was read: until then the chat is loading, not empty (issue #1129), as
  // assistant-ui's thread is empty only once it is not loading (thread-runtime-client.ts isEmpty).
  loaded: boolean
  // streamed says the stream brought a message or pi's live text since the page was read: what the reader watches
  // arrive, which the view follows with a smooth scroll, where the history it opened on lands at once (issue #1129).
  streamed: boolean
  // checked is the newest seq whose wake-ups were read after it was kept (see unread).
  checked: number
  // askLines are Bot questions the stream sent again for lines older than the page, kept for the history that brings
  // those lines, which would show the state they had when it was read (issue #2250).
  askLines: Record<number, ChatMessage>
}

export type ChatAction =
  | { type: "message"; message: ChatMessage }
  | { type: "reset" }
  | { type: "delta"; delta: ChatDelta }
  | { type: "tool"; activity: ChatToolActivity }
  | { type: "state"; working: boolean; since?: string; compacting?: boolean }
  | { type: "connection"; reconnecting: boolean }
  | { type: "queue"; items: QueuedChatMessage[] }
  // A page of history read from the end (issue #502): the newest when the chat opens, then each older one.
  | { type: "history"; messages: ChatMessage[]; earlier: boolean }
  // The rows up to upto, read again for when pi got each wake-up.
  | { type: "delivered"; messages: ChatMessage[]; upto: number }

export const emptyChat: ChatView = {
  messages: [],
  live: {},
  running: [],
  working: false,
  compacting: false,
  reconnecting: false,
  queue: [],
  earlier: false,
  loaded: false,
  streamed: false,
  checked: 0,
  askLines: {},
}

export function chatReducer(view: ChatView, action: ChatAction): ChatView {
  switch (action.type) {
    case "message": {
      const m = action.message
      if (view.messages.some((kept) => kept.seq === m.seq)) {
        // An artifact's message is updated in place when the Bot revises it (issue #402), and a Bot's question
        // when it settles (issue #2250): the stream sends it again, and it takes the place of the one kept.
        if (m.kind !== "artifact" && !m.bot_ask) return view

        return {
          ...view,
          messages: view.messages.map((kept) => (kept.seq === m.seq ? m : kept)),
          streamed: true,
        }
      }

      // A Bot's question sent again when its ask changed is older than the page when its chat has older history
      // unread: it is not put at the top (issue #2250); the history brings it.
      const top = view.messages[0]
      if (m.bot_ask && view.earlier && top && m.seq < top.seq) {
        return { ...view, askLines: { ...view.askLines, [m.seq]: m } }
      }

      const messages = [...view.messages, m].sort((a, b) => a.seq - b.seq)

      if (m.role === "coordinator") return { ...view, messages, live: {}, streamed: true }

      if (m.role === "tool") {
        const ended = new Set(m.parts?.map((p) => p.id))

        return {
          ...view,
          messages,
          running: view.running.filter((t) => !ended.has(t.id)),
          streamed: true,
        }
      }

      return { ...view, messages, streamed: true }
    }
    case "reset":
      return { ...view, live: {} }
    case "delta": {
      const { kind, index, delta } = action.delta
      const block = view.live[index]

      return {
        ...view,
        live: {
          ...view.live,
          [index]: { kind, text: (block?.kind === kind ? block.text : "") + delta },
        },
        streamed: true,
      }
    }
    case "tool": {
      const a = action.activity
      if (a.phase === "end") return view
      if (view.running.some((t) => t.id === a.id)) return view

      return {
        ...view,
        running: [...view.running, { id: a.id, name: a.name ?? "tool", args: a.args }],
        streamed: true,
      }
    }
    case "state":
      return action.working
        ? {
            ...view,
            working: true,
            workingSince: action.since ?? view.workingSince,
            compacting: action.compacting === true,
          }
        : {
            ...view,
            working: false,
            compacting: false,
            workingSince: undefined,
            live: {},
            running: [],
          }
    case "connection":
      return view.reconnecting === action.reconnecting
        ? view
        : { ...view, reconnecting: action.reconnecting }
    case "queue":
      // The server sends the whole queue each time it changes, as pi's queue_update does (json.md).
      return { ...view, queue: action.items }
    case "history": {
      // A message the stream already sent stays as the stream sent it, being the newer copy.
      const kept = new Set(view.messages.map((m) => m.seq))
      const page = action.messages.map((m) => view.askLines[m.seq] ?? m)
      const messages = [...page.filter((m) => !kept.has(m.seq)), ...view.messages].sort(
        (a, b) => a.seq - b.seq,
      )

      // A quiet reply that was sure stays sure: a wake-up of this page that still waits was not in its turn.
      const sure = view.messages.find(undelivered)?.seq ?? view.messages.at(-1)?.seq ?? 0
      const checked = Math.max(view.checked, sure, ...action.messages.map((m) => m.seq))

      return { ...view, messages, earlier: action.earlier, loaded: true, checked }
    }
    case "delivered": {
      const at = new Map(action.messages.map((m) => [m.seq, m.delivered_at]))
      const messages = view.messages.map((m) =>
        m.delivered_at || !at.get(m.seq) ? m : { ...m, delivered_at: at.get(m.seq) },
      )

      return { ...view, messages, checked: Math.max(view.checked, action.upto) }
    }
  }
}

// What the conversation draws, in order. A group of work and a quiet line have no key of their own until keepKeys.
export type ChatItem =
  | { kind: "owner"; key: string; message: ChatMessage }
  | { kind: "notice"; key: string; message: ChatMessage }
  | { kind: "stopped"; key: string; message: ChatMessage }
  // A wake-up with the event it reports, drawn as a card (issue #303), and when it came (issue #687).
  | { kind: "wake"; key: string; wake: ChatWake; at: string }
  // An artifact the Bot showed, as it is now (issue #402).
  | { kind: "artifact"; key: string; artifact: ArtifactCard }
  // An Approval the owner answered, where he answered it (issue #465).
  | { kind: "approval"; key: string; approval: ChatApproval }
  // A Bot's question to another Bot, where it was asked, or the question in the chat that answers it (issue #2250).
  | { kind: "bot-ask"; key: string; ask: ChatBotAsk; chat: string }
  // chat is the reply's chat, whose Bot's folder holds the files its MEDIA: lines name (issue #699); the reply
  // being written has none yet.
  | {
      kind: "reply"
      key: string
      text: string
      streaming: boolean
      createdAt?: string
      chat?: string
      // fence is the code fence an earlier text part of the same message left open, in which a MEDIA: line is text.
      fence?: string
    }
  | { kind: "activity"; key: string; steps: Step[]; open: boolean }
  // A Routine the Bot set up from this chat, where it was set up (issue #211).
  | { kind: "routine-setup"; key: string; routineId: string }
  // A Bot or profile the Bot coordinator made, changed or removed from this chat (issue #169).
  | { kind: "setup-change"; key: string; change: SetupChange }
  // A Routine's run told its result here.
  | {
      kind: "routine-run"
      key: string
      runId: string
      routineId: string
      text: string
      createdAt: string
      // chat is the chat the card is in, whose Bot's folder holds the files the report's MEDIA: lines name.
      chat: string
    }
  // A stretch of wake-ups and turns the Bot stayed quiet on (issue #2675): updates counts its wake-up cards, and
  // replies are the seqs of the quiet replies that ended its turns.
  | { kind: "quiet"; key: string; updates: number; replies: number[]; items: ChatItem[] }

// Setup is a Routine the Bot set up from the chat, or a change of a Bot or profile it made there, and when: its
// card goes among the messages at that moment, as OpenMausBot's TriggerCard and its team setup receipt stand in
// the conversation where the Bot made them.
export type Setup = { id: string; at: string; change?: SetupChange }

// One step of pi's work: a thought, a tool with its result (absent while it runs), or the app of an MCP server's
// tool it called, shown under its work (issue #1772). A tool's call is its call id, the same while it runs and once
// kept, by which its group keeps the owner's choice to open or close it (issue #2453).
export type Step =
  | { kind: "thinking"; key: string; text: string }
  | {
      kind: "tool"
      key: string
      name: string
      args?: Record<string, unknown>
      result?: ChatPart
      call?: string
    }
  | { kind: "app"; key: string; chat: string; app: McpAppCard }

// What the owner did in this page that the stream does not carry: the messages sent and not kept yet, shown at once
// as t3code's optimisticUserMessages.ts.
export type Local = { sending?: ChatMessage[] }

// failed is a notice that the model's call failed.
export function failed(m: ChatMessage) {
  return m.role === "system" && m.kind === "failed"
}

// A turn that had nothing to say is kept as an empty text part where its words would be (coordinator QuietReply).
function isQuiet(m: ChatMessage) {
  return (
    m.role === "coordinator" && !m.text && (m.parts ?? []).some((p) => p.type === "text" && !p.text)
  )
}

// endOf says how a row ends a turn of pi's: quiet, or with something said, a failure or a stop.
function endOf(m: ChatMessage): "quiet" | "spoke" | undefined {
  if (isQuiet(m)) return "quiet"
  if (m.role === "system") {
    return m.kind === "stopped" || m.kind === "failed" || m.kind === "cut" ? "spoke" : undefined
  }
  if (m.role !== "coordinator") return undefined
  const parts = m.parts ?? [{ type: "text", text: m.text }]

  return parts.some((p) => p.type === "text" && p.text) ? "spoke" : undefined
}

function undelivered(m: ChatMessage) {
  return m.kind === "wake" && !!m.wake && !m.delivered_at
}

// unread is the newest quiet reply that follows a wake-up the view does not know pi got: the stream sends a wake-up
// before that, and never again. Its turn folds nothing until the rows are read again (use-chat-stream.ts).
export function unread(view: ChatView): number | undefined {
  const first = view.messages.find(undelivered)?.seq
  if (first === undefined) return undefined

  return view.messages.findLast((m) => m.seq > Math.max(first, view.checked) && isQuiet(m))?.seq
}

// quietRows are the rows whose turn ended quiet, each with the seq of the reply that ended it. A row belongs to the turn that ends next; a wake-up, which may be
// kept while an earlier turn runs, to the first that ends after pi got it (delivered_at).
function quietRows(view: ChatView, messages: ChatMessage[]): Map<number, number> {
  const waits = view.messages.find(undelivered)?.seq
  const ends = messages.flatMap((m) => {
    const end = endOf(m)
    // Until a newer quiet reply's wake-ups are read again, it ends nothing.
    const unsure = end === "quiet" && waits !== undefined && m.seq > Math.max(waits, view.checked)

    return end && !unsure
      ? [{ seq: m.seq, at: Date.parse(m.created_at), quiet: end === "quiet" }]
      : []
  })
  const quiet = new Map<number, number>()
  let next = 0

  for (const m of messages) {
    while (ends[next] && ends[next]!.seq < m.seq) next++
    let end = ends[next]
    if (m.kind === "wake" && m.wake) {
      const got = m.delivered_at ? Date.parse(m.delivered_at) : undefined
      end = got === undefined ? undefined : ends.slice(next).find((e) => e.at >= got)
    }
    if (end?.quiet) quiet.set(m.seq, end.seq)
  }

  return quiet
}

// cardOf is the card a tool's step shows under its work, seen while the work is folded: a page the Bot opened (issue
// #703), Muse's answer (issue #782), or a take it filmed (issues #817, #1189).
export function cardOf(s: Step) {
  if (s.kind !== "tool" || !s.result) return undefined
  if (s.name === browserOpen) return s.result.error ? undefined : ({ kind: "page" } as const)
  if (isMuseAsk(s.name)) return { kind: "muse", result: s.result } as const
  const take = startsATake(s.name) && !s.result.error && takeOfCall(s.args, s.result.output)

  return take ? ({ kind: "take", take } as const) : undefined
}

// What a quiet turn's line may hold: the card of a wake-up, a group of work, or a wake-up that stays in sight
// though its turn ended quiet or has not ended.
type Fold = "card" | "work" | "sight"

// foldOf says what an item is to a stretch of quiet turns; undefined ends the stretch, as all the owner may need
// does.
function foldOf(item: ChatItem, quiet: boolean): Fold | undefined {
  if (item.kind === "activity") {
    return quiet && !item.steps.some((s) => s.kind === "app" || cardOf(s)) ? "work" : undefined
  }
  if (item.kind !== "wake") return undefined
  const { event, status } = item.wake
  const ended = event === "run.finished" || event === "run.canceled"
  const done = event === "task.status" && status !== "failed" && status !== "blocked"

  return quiet && (ended || done) ? "card" : "sight"
}

// foldQuiet folds each stretch of wake-ups and quiet turns into one item, up to its last quiet reply (issue #2675),
// as Orca's turn fold hides a turn's work and leaves what outlives it in sight (native-chat-turn-fold.ts). With every
// line opened, what is drawn is in the order it was kept: a line does not reach across a wake-up that stays in sight,
// so it holds the first unbroken run of the rest, and such a wake-up ends the stretch at the next quiet reply.
// ends gives the quiet reply that ended an item's turn, and marks the places in items where a quiet turn ended.
//
// A wake-up may be kept long before its own turn: one whose turn did not end in the stretch it stands in is apart,
// a card in sight. As that ends the stretch earlier, the stretches are then worked out again.
function foldQuiet(
  items: ChatItem[],
  ends: Map<ChatItem, number>,
  marks: Map<number, number[]>,
  earlier: boolean,
  apart = new Set<ChatItem>(),
): ChatItem[] {
  const out: ChatItem[] = []
  const strays: ChatItem[] = []
  let run: { item: ChatItem; fold: Fold }[] = []
  let marked = -1
  let replies: number[] = []
  let sight = false

  const flush = () => {
    const ended = run.slice(0, Math.max(marked, 0))
    if (marked >= 0) {
      let from = 0
      while (ended[from]?.fold === "sight") from++
      let to = from
      while (to < ended.length && ended[to]!.fold !== "sight") to++
      const folded = ended.slice(from, to).map((e) => e.item)
      strays.push(...folded.filter((i) => !replies.includes(ends.get(i)!)))
      const updates = folded.filter((i) => i.kind === "wake").length
      // A turn that left a card says nothing more (Orca bot-quiet-result.ts quietBotSaysNothingToReport).
      // At the top of what is read, the wake-up of this turn may be on the page before.
      const acted =
        ended.some((e) => e.fold === "sight") ||
        (earlier && out.length === 0) ||
        ["activity", "artifact", "routine-setup", "setup-change"].includes(out.at(-1)?.kind ?? "")
      out.push(...ended.slice(0, from).map((e) => e.item))
      if (folded.length > 0 || !acted) {
        out.push({ kind: "quiet", key: "", updates, replies, items: folded })
      }
      out.push(...ended.slice(to).map((e) => e.item))
    }
    out.push(...run.slice(ended.length).map((e) => e.item))
    run = []
    marked = -1
    replies = []
    sight = false
  }

  for (let i = 0; i <= items.length; i++) {
    const quiet = marks.get(i)
    if (quiet) {
      replies.push(...quiet)
      marked = run.length
      if (sight) flush()
    }
    const item = items[i]
    if (!item) break
    const fold = foldOf(item, ends.has(item) && !apart.has(item))
    if (fold) {
      run.push({ item, fold })
      sight ||= fold === "sight"
    } else {
      flush()
      out.push(item)
    }
  }
  flush()

  return strays.length > 0
    ? foldQuiet(items, ends, marks, earlier, new Set([...apart, ...strays]))
    : out
}

// Keys are the React keys the groups of work and the quiet lines were last drawn under, by member: the quiet replies
// of a line, the steps of a group and their calls, which stay the same as a running tool is kept.
export type Keys = { next: number; of: ReadonlyMap<string, string> }

export const noKeys: Keys = { next: 1, of: new Map() }

export function membersOf(item: Extract<ChatItem, { kind: "quiet" | "activity" }>): string[] {
  if (item.kind === "quiet") return item.replies.map((seq) => `quiet:${seq}`)

  return item.steps.flatMap((s) => (s.kind === "tool" && s.call ? [s.call, s.key] : [s.key]))
}

// keepKeys gives each group of work and quiet line the key its members were last drawn under, and a new one only when
// none of them was drawn: no rule over the present members keeps a key as older pages and live turns grow, split and
// join what is drawn. The newest goes first, by its newest member: the newest part of a split keeps the key, and two
// that join keep the newer one's. The keys come back as they were given when nothing in them changed.
export function keepKeys(items: ChatItem[], was: Keys): { items: ChatItem[]; keys: Keys } {
  const of = new Map<string, string>()
  const taken = new Set<string>()
  let next = was.next

  const keyed = (item: ChatItem): ChatItem => {
    if (item.kind !== "quiet" && item.kind !== "activity") return item
    const members = membersOf(item).toReversed()
    const kept = members.map((m) => was.of.get(m)).find((k) => k !== undefined && !taken.has(k))
    const key = kept ?? `${item.kind}-${next++}`
    taken.add(key)
    // A call id two groups share is the newer one's. The next message's thoughts take a live thought's key, so it
    // counts only while the group has nothing else.
    const lasting = members.filter((m) => !m.startsWith("live-"))
    for (const m of lasting.length > 0 ? lasting : members) if (!of.has(m)) of.set(m, key)

    return item.kind === "quiet" ? { ...item, key, items: all(item.items) } : { ...item, key }
  }
  const all = (list: ChatItem[]) => list.toReversed().map(keyed).toReversed()

  const drawn = all(items)
  const same = of.size === was.of.size && [...of].every(([m, k]) => was.of.get(m) === k)

  return { items: drawn, keys: same ? was : { next, of } }
}

// chatItems turns the view into what is drawn. As Omnara's groupToolRuns
// (.tmp/omnara/frontend/apps/web/src/components/agents/AgentChatMessage.tsx), consecutive thoughts and tool calls
// become one group, so a burst of work reads as one line that opens; a reply's text ends the group.
//
// A turn the owner stopped ends in a row the server keeps as stopped, which reads as one (t3code's "You stopped
// this response", MessagesTimeline.logic.ts; assistant-ui's StoppedRun).
export function chatItems(view: ChatView, local: Local = {}, setups: Setup[] = []): ChatItem[] {
  const items: ChatItem[] = []
  // While older history is left unread, a card from before the oldest message read waits for its page (issue #502).
  const from = view.earlier ? view.messages[0]?.created_at : undefined
  const waiting = setups
    .filter((s) => from === undefined || s.at >= from)
    .sort((a, b) => a.at.localeCompare(b.at))
  let group: Step[] | null = null
  const kept = new Set(view.messages.map((m) => m.seq))
  const messages = [...view.messages, ...(local.sending ?? []).filter((m) => !kept.has(m.seq))]
  const ended = quietRows(view, messages)
  // The wake-up cards and work groups of turns that ended quiet, and where each such turn ended.
  const ends = new Map<ChatItem, number>()
  const marks = new Map<number, number[]>()
  let row = 0

  // folds notes the last item as one of a turn that ended quiet, if its row was.
  const folds = () => {
    const end = ended.get(row)
    if (end !== undefined) ends.set(items.at(-1)!, end)
  }
  const step = (s: Step) => {
    if (!group) {
      group = []
      items.push({ kind: "activity", key: "", steps: group, open: false })
      folds()
    }

    group.push(s)
  }
  const close = () => {
    group = null
  }

  // place puts the cards of the Routines set up before a moment; all that are left when no moment is given.
  const place = (before?: string) => {
    for (let s = waiting[0]; s && (before === undefined || s.at < before); s = waiting[0]) {
      waiting.shift()
      close()
      items.push(
        s.change
          ? { kind: "setup-change", key: `change-${s.id}`, change: s.change }
          : { kind: "routine-setup", key: `setup-${s.id}`, routineId: s.id },
      )
    }
  }

  for (const m of messages) {
    const key = String(m.seq)
    place(m.created_at)
    row = m.seq

    switch (m.role) {
      case "owner":
        close()
        items.push({ kind: "owner", key, message: m })
        break
      case "system":
        // An MCP server's app is part of pi's work: kept while its tool ran, it joins the work's group, as a page
        // the Bot opened does (issue #1772).
        if (m.kind === "mcp_app" && m.mcp_app) {
          step({ kind: "app", key, chat: m.chat_id, app: m.mcp_app })
          break
        }
        close()
        if (m.kind === "stopped") {
          items.push({ kind: "stopped", key, message: m })
        } else if (m.kind === "wake" && m.bot_ask) {
          items.push({ kind: "bot-ask", key, ask: m.bot_ask, chat: m.chat_id })
        } else if (m.kind === "wake" && m.wake) {
          items.push({ kind: "wake", key, wake: m.wake, at: m.created_at })
          folds()
        } else if (m.kind === "artifact" && m.artifact) {
          items.push({ kind: "artifact", key, artifact: m.artifact })
        } else if (m.kind === "approval" && m.approval) {
          items.push({ kind: "approval", key, approval: m.approval })
        } else if (!isHiddenSystemNotice(m)) {
          items.push({ kind: "notice", key, message: m })
        }
        break
      case "tool":
        for (const p of m.parts ?? []) {
          step({
            kind: "tool",
            key: `${key}-${p.id ?? ""}`,
            name: p.name ?? "tool",
            args: p.args,
            result: p,
            call: p.id,
          })
        }
        break
      case "coordinator": {
        const parts = m.parts ?? [{ type: "text", text: m.text }]
        // The fence open at the end of each text part, as the parts are one text joined (issue #699).
        let fence = ""
        parts.forEach((p, i) => {
          if (p.type === "thinking" && p.text) {
            step({ kind: "thinking", key: `${key}-${i}`, text: p.text })
          } else if (p.type === "routine_run" && p.id && p.routine_id) {
            close()
            items.push({
              kind: "routine-run",
              key: `${key}-${i}`,
              runId: p.id,
              routineId: p.routine_id,
              text: m.text,
              createdAt: m.created_at,
              chat: m.chat_id,
            })
          } else if (p.type === "text" && p.text) {
            close()
            const from = fence
            fence = mediaOf(p.text, from).fence
            items.push({
              kind: "reply",
              key: `${key}-${i}`,
              text: p.text,
              streaming: false,
              createdAt: m.created_at,
              chat: m.chat_id,
              ...(from && { fence: from }),
            })
          }
        })
        if (isQuiet(m) && ended.has(m.seq)) {
          close()
          marks.set(items.length, [...(marks.get(items.length) ?? []), m.seq])
        }
        break
      }
    }
  }

  place()
  row = 0

  // What is live comes last: thinking and running tools join the open group, text is the reply being written.
  const blocks = Object.entries(view.live).sort(([a], [b]) => Number(a) - Number(b))

  for (const [index, b] of blocks) {
    if (b.kind === "thinking") step({ kind: "thinking", key: `live-${index}`, text: b.text })
  }

  for (const t of view.running) {
    step({ kind: "tool", key: `running-${t.id}`, name: t.name, args: t.args, call: t.id })
  }

  const text = blocks
    .filter(([, b]) => b.kind === "text")
    .map(([, b]) => b.text)
    .join("")

  if (text) {
    close()
    items.push({ kind: "reply", key: "live-reply", text, streaming: true })
  }

  // The group pi is still working in stays open.
  const last = items.at(-1)
  if (view.working && last?.kind === "activity") last.open = true

  return foldQuiet(items, ends, marks, view.earlier)
}
