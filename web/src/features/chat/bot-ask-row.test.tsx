import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { useState } from "react"
import { afterEach, describe, expect, test, vi } from "vitest"

import type { ChatBotAsk, ChatMessage } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import { ComposerPutContext, ForwardedAsksContext } from "./composer-put-context"
import { chatItems, chatReducer, emptyChat } from "./chat-state"

const mainChat = vi.hoisted(() => ({ current: "cht_main" }))
const names = vi.hoisted(() => ({
  current: { bot_a: "Ann", bot_b: "Bao" } as Record<string, string>,
}))

vi.mock("@/features/bots/use-bots", () => ({
  useBotNames: () => (id: string) => names.current[id] ?? id,
  useBots: () => ({ data: [{ id: "bot_b", main_chat: mainChat.current }] }),
}))
vi.mock("@tanstack/react-router", () => ({
  Link: ({
    to,
    params,
    children,
    ...rest
  }: Record<string, unknown> & { params: { chatId: string } }) => (
    <a href={`${String(to).replace("$chatId", params.chatId)}`} {...(rest as object)}>
      {children as never}
    </a>
  ),
}))

const ask = (state: ChatBotAsk["state"]): ChatBotAsk => ({
  id: "ask_1",
  from_bot: "bot_a",
  from_chat: "cht_a",
  to_bot: "bot_b",
  work_chat: "cht_w",
  state,
  question: "How many orders shipped?",
})

const line = (chat: string, state: ChatBotAsk["state"]): ChatMessage => ({
  seq: 3,
  chat_id: chat,
  role: "system",
  kind: "wake",
  text: "Asked Bao: How many orders shipped?",
  bot_ask: ask(state),
  created_at: "2026-12-06T09:30:00Z",
})

const drawn = (m: ChatMessage) => {
  const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
  const item = items[0]
  if (!item) throw new Error("nothing drawn")
  render(<ChatItemView item={item} working={false} botName="Ann" />)

  return items
}

// A Bot's question is a row in the asking chat and in the chat that answers it (issue #2250).
describe("a Bot's question row", () => {
  test.each([
    ["pending", "waiting"],
    ["answered", "answered"],
    ["failed", "failed"],
  ] as const)("in the asking chat says %s and opens the work chat", (state, words) => {
    expect(drawn(line("cht_a", state)).map((i) => i.kind)).toEqual(["bot-ask"])
    const row = screen.getByRole("note", { name: `Asked Bao: ${words}` })
    expect(row).toHaveTextContent("How many orders shipped?")
    expect(screen.getByRole("link", { name: "Open the chat Bao answers in" })).toHaveAttribute(
      "href",
      "/chats/cht_w",
    )
  })

  test("in the work chat shows the question with a link back", () => {
    drawn(line("cht_w", "pending"))
    expect(screen.getByRole("note", { name: "Ann asks: waiting" })).toHaveTextContent(
      "How many orders shipped?",
    )
    expect(screen.getByRole("link", { name: "Back to Ann's chat" })).toHaveAttribute(
      "href",
      "/chats/cht_a",
    )
  })

  test("clamps a long question to two lines and keeps the full text in title", () => {
    const longQuestion =
      "Can you break down November revenue by region, compare it against the revised Q4 forecast, list every overdue enterprise invoice above 50 million VND, and flag any credit memos still waiting on finance sign-off?"
    const base = line("cht_a", "pending")
    drawn({
      ...base,
      text: `Asked Bao: ${longQuestion}`,
      bot_ask: { ...base.bot_ask!, question: longQuestion },
    })

    const clamped = screen.getByTitle(longQuestion)
    expect(clamped).toHaveClass("line-clamp-2", "break-words")
    expect(clamped).toHaveTextContent(longQuestion)
  })
})

// jsdom lays nothing out: the measures a browser gives are set by hand.
const measured = (scrollHeight: number, clientHeight: number) => {
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(scrollHeight)
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(clientHeight)
}

describe("expanding what is cut", () => {
  afterEach(() => vi.restoreAllMocks())

  test("a question that overflows its two lines opens in full on click and closes again", async () => {
    measured(80, 40)
    drawn(line("cht_a", "pending"))
    const question = screen.getByTitle("How many orders shipped?")
    expect(question).toHaveClass("line-clamp-2")
    expect(question.closest("button")).toBeNull()

    await userEvent.click(screen.getByRole("button", { name: "Show more", expanded: false }))
    expect(question).not.toHaveClass("line-clamp-2")

    await userEvent.click(screen.getByRole("button", { name: "Show less", expanded: true }))
    expect(question).toHaveClass("line-clamp-2")
  })

  test("a question that fits has no toggle", () => {
    measured(40, 40)
    drawn(line("cht_a", "pending"))
    expect(screen.queryByRole("button")).not.toBeInTheDocument()
  })

  const failedLine = (detail: string): ChatMessage => ({
    seq: 4,
    chat_id: "cht_a",
    role: "system",
    kind: "failed",
    text: `Model call failed: ${detail}`,
    created_at: "2026-12-06T09:30:00Z",
  })

  test("a long notice line, such as a failed model call, opens in full on click", async () => {
    vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(900)
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(320)
    const detail = "x".repeat(300)
    drawn(failedLine(detail))
    const text = screen.getByText(new RegExp(detail))
    expect(text).toHaveClass("truncate")
    expect(text.closest("button")).toBeNull()

    await userEvent.click(screen.getByRole("button", { name: "Show the whole notice" }))
    expect(text).not.toHaveClass("truncate")
    await userEvent.click(screen.getByRole("button", { name: "Show less of the notice" }))
    expect(text).toHaveClass("truncate")
  })

  test("a question that grows past two lines when the Bot names arrive gets the toggle", async () => {
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return (this.textContent ?? "").length > 60 ? 80 : 40
    })
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(40)
    names.current = {}
    const m = line("cht_a", "pending")
    const view = () => (
      <ChatItemView
        item={chatItems(chatReducer(emptyChat, { type: "message", message: m }))[0]!}
        working={false}
        botName="Ann"
      />
    )
    const { rerender } = render(view())
    expect(screen.queryByRole("button", { name: "Show more" })).not.toBeInTheDocument()

    try {
      names.current = { bot_b: "Bao, who keeps the books of the whole company" }
      rerender(view())
      expect(await screen.findByRole("button", { name: "Show more" })).toBeInTheDocument()
    } finally {
      names.current = { bot_a: "Ann", bot_b: "Bao" }
    }
  })

  test("a short notice line has no toggle", () => {
    drawn(failedLine("timeout"))
    expect(screen.queryByRole("button")).not.toBeInTheDocument()
  })
})

// The asked Bot's main chat shows the ask as a notice, with a button that puts the question and the answer in its
// composer (issue #2454).
describe("a Bot's question notice in the asked Bot's main chat", () => {
  const notice = (state: ChatBotAsk["state"], answer?: string) => {
    const base = line("cht_main", state)
    return {
      ...base,
      text: "Ann asked Bao: How many orders shipped?",
      bot_ask: { ...ask(state), answer },
    }
  }

  test("says who asked whom, links the work chat, and forwards the question", async () => {
    const put = vi.fn<(text: string) => void>()
    const items = chatItems(chatReducer(emptyChat, { type: "message", message: notice("pending") }))
    render(
      <ComposerPutContext value={put}>
        <ChatItemView item={items[0]!} working={false} botName="Bao" />
      </ComposerPutContext>,
    )

    expect(screen.getByRole("note", { name: "Ann asked Bao: waiting" })).toHaveTextContent(
      "How many orders shipped?",
    )
    expect(screen.getByRole("link", { name: "Open the chat Bao answers in" })).toHaveAttribute(
      "href",
      "/chats/cht_w",
    )
    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    expect(put).toHaveBeenCalledWith("Ann asked Bao: How many orders shipped?", undefined)
  })

  test("forwards the answer too once answered", async () => {
    const put = vi.fn<(text: string) => void>()
    const items = chatItems(
      chatReducer(emptyChat, { type: "message", message: notice("answered", "1,204 orders") }),
    )
    render(
      <ComposerPutContext value={put}>
        <ChatItemView item={items[0]!} working={false} botName="Bao" />
      </ComposerPutContext>,
    )

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    expect(put).toHaveBeenCalledWith(
      "Ann asked Bao: How many orders shipped?\n\nBao's answer: 1,204 orders",
      undefined,
    )
  })

  test("forwards once: the button is spent after a click", async () => {
    const put = vi.fn<(text: string) => void>()
    const items = chatItems(chatReducer(emptyChat, { type: "message", message: notice("pending") }))
    render(
      <ComposerPutContext value={put}>
        <ChatItemView item={items[0]!} working={false} botName="Bao" />
      </ComposerPutContext>,
    )

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    const spent = screen.getByRole("button", { name: "Forwarded" })
    expect(spent).toBeDisabled()
    await userEvent.click(spent)
    expect(put).toHaveBeenCalledTimes(1)
  })

  test("pending forwarded, then answered, forwards only the answer", async () => {
    const put = vi.fn<(text: string) => void>()
    const view = (m: ChatMessage) => {
      const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
      return (
        <ComposerPutContext value={put}>
          <ChatItemView item={items[0]!} working={false} botName="Bao" />
        </ComposerPutContext>
      )
    }
    const { rerender } = render(view(notice("pending")))

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    expect(screen.getByRole("button", { name: "Forwarded" })).toBeDisabled()

    rerender(view(notice("answered", "1,204 orders")))
    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    expect(put).toHaveBeenLastCalledWith(
      "Ann asked Bao: How many orders shipped?\n\nBao's answer: 1,204 orders",
      { has: "Ann asked Bao: How many orders shipped?", use: "Bao's answer: 1,204 orders" },
    )
  })

  test("pending forwarded, then failed, does not offer the same text again", async () => {
    const put = vi.fn<(text: string) => void>()
    const view = (m: ChatMessage) => {
      const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
      return (
        <ComposerPutContext value={put}>
          <ChatItemView item={items[0]!} working={false} botName="Bao" />
        </ComposerPutContext>
      )
    }
    const { rerender } = render(view(notice("pending")))

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    rerender(view(notice("failed")))
    expect(screen.getByRole("button", { name: "Forwarded" })).toBeDisabled()
  })

  test("a Bot's new name does not offer the same forward again", async () => {
    const put = vi.fn<(text: string) => void>()
    const view = (m: ChatMessage) => {
      const items = chatItems(chatReducer(emptyChat, { type: "message", message: m }))
      return (
        <ComposerPutContext value={put}>
          <ChatItemView item={items[0]!} working={false} botName="Bao" />
        </ComposerPutContext>
      )
    }
    const { rerender } = render(view(notice("pending")))

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    names.current = { bot_a: "Ann", bot_b: "Binh" }
    try {
      rerender(view(notice("pending")))
      expect(screen.getByRole("button", { name: "Forwarded" })).toBeDisabled()
    } finally {
      names.current = { bot_a: "Ann", bot_b: "Bao" }
    }
  })

  test("the chat remembers a forward when the row is drawn again", async () => {
    const put = vi.fn<(text: string) => void>()
    const Chat = ({ show }: { show: boolean }) => {
      const [forwarded, setForwarded] = useState<Record<string, string>>({})
      const items = chatItems(
        chatReducer(emptyChat, { type: "message", message: notice("pending") }),
      )

      return (
        <ComposerPutContext value={put}>
          <ForwardedAsksContext
            value={{
              forwarded,
              remember: (id, what) => setForwarded((p) => ({ ...p, [id]: what })),
            }}
          >
            {show && <ChatItemView item={items[0]!} working={false} botName="Bao" />}
          </ForwardedAsksContext>
        </ComposerPutContext>
      )
    }
    const { rerender } = render(<Chat show />)

    await userEvent.click(screen.getByRole("button", { name: "Forward to the main chat" }))
    rerender(<Chat show={false} />)
    rerender(<Chat show />)
    expect(screen.getByRole("button", { name: "Forwarded" })).toBeDisabled()
  })

  test("draws no action row when nothing is in it", () => {
    mainChat.current = "cht_other"
    try {
      const put = vi.fn<(text: string) => void>()
      const n = notice("failed")
      const items = chatItems(
        chatReducer(emptyChat, {
          type: "message",
          message: { ...n, bot_ask: { ...n.bot_ask!, work_chat: "" } },
        }),
      )
      const { container } = render(
        <ComposerPutContext value={put}>
          <ChatItemView item={items[0]!} working={false} botName="Bao" />
        </ComposerPutContext>,
      )
      expect(container.querySelector("div.flex-wrap")).toBeNull()
    } finally {
      mainChat.current = "cht_main"
    }
  })

  test("has no button in a chat that is no longer the Bot's main chat", () => {
    mainChat.current = "cht_other"
    try {
      const put = vi.fn<(text: string) => void>()
      const items = chatItems(
        chatReducer(emptyChat, { type: "message", message: notice("pending") }),
      )
      render(
        <ComposerPutContext value={put}>
          <ChatItemView item={items[0]!} working={false} botName="Bao" />
        </ComposerPutContext>,
      )
      expect(screen.queryByRole("button", { name: /Forward/ })).toBeNull()
    } finally {
      mainChat.current = "cht_main"
    }
  })

  test("has no button where the chat has no composer", () => {
    drawn(notice("pending"))
    expect(screen.queryByRole("button", { name: "Forward to the main chat" })).toBeNull()
  })
})
