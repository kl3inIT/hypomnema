import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, test, vi } from "vitest"

import type { ChatBotAsk, ChatMessage } from "@/api/generated/types.gen"

import { ChatItemView } from "./chat-items"
import { chatItems, chatReducer, emptyChat } from "./chat-state"

vi.mock("@/features/bots/use-bots", () => ({
  useBotNames: () => (id: string) => ({ bot_a: "Ann", bot_b: "Bao" })[id] ?? id,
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

  test("a short notice line has no toggle", () => {
    drawn(failedLine("timeout"))
    expect(screen.queryByRole("button")).not.toBeInTheDocument()
  })
})
